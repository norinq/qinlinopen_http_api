package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// HTTP 200 from POST /member/sms/sendSecurityCode on 2026-12-19.
// Only the observed JSON fields are replayed, without request or session data.
const recordedSMSSuccess = `{"code":0,"success":true,"message":"success","data":null}`

type loginTransport struct{ *fake }

var deviceIDPattern = regexp.MustCompile(`^[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$`)

// loginDevice 核对发往上游的设备标识，避免只改会话文件而登录仍发送旧值。
func loginDevice(t *testing.T, r *http.Request, previous string) string {
	t.Helper()
	ids := r.Header["openid"]
	if len(ids) != 1 || !deviceIDPattern.MatchString(ids[0]) || ids[0] == previous {
		t.Error("login did not send a fresh UUID v4 device ID")
		return ""
	}
	return ids[0]
}

// RoundTrip 回放短信成功响应，检查登录请求字段，并将门禁相关请求交给共享模拟传输层。
func (f loginTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := ""
	switch r.URL.Path {
	case "/member/sms/sendSecurityCode":
		if len(r.Header["appid"]) != 1 || r.Header["appid"][0] == "" || len(r.Header["sign"]) != 1 || len(r.Header["sign"][0]) != 32 {
			f.t.Error("missing SMS headers")
		}
		if ids := r.Header["openid"]; f.deviceID != "" && (len(ids) != 1 || ids[0] != f.deviceID) {
			f.t.Error("SMS should use the current device ID")
		}
		body = recordedSMSSuccess
	case "/api/app/v1/login":
		f.deviceID = loginDevice(f.t, r, f.deviceID)
		var input struct{ Mobile, SMSCode string }
		if json.NewDecoder(r.Body).Decode(&input) != nil || input.SMSCode != "012345" || len(input.Mobile) != 32 || r.URL.RawQuery != "sessionId=" {
			f.t.Error("invalid login")
		}
		// 2026-12-20 实测登录返回数字 code=0，会话内容使用虚构值。
		body = `{"code":0,"data":{"sessionId":"app:test+"}}`
	default:
		return f.fake.RoundTrip(r)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// TestDirectLogin 复现旧会话失效，使用代理前缀直接登录，验证上游拒绝后可以重新提交。
func TestDirectLogin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	const original = `{"deviceId":"00000000000040008000000000000001","sessionId":"expired","webId":"legacy","extra":{"legacy":true}}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	logins := 0
	deviceID := s.DeviceID
	h := NewWeb(path, s, transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/app/user/v2/communityInfo" && r.URL.Query().Get("sessionId") == "expired" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":401,"success":false}`))}, nil
		}
		if r.URL.Path != "/api/app/v1/login" {
			t.Errorf("unexpected upstream path %s", r.URL.Path)
			return nil, failed
		}
		logins++
		deviceID = loginDevice(t, r, deviceID)
		if logins == 1 {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":1,"message":"验证码错误"}`))}, nil
		}
		return response(`{"sessionId":"offline-session"}`)
	}))
	proxy := http.StripPrefix("/home/entry", h)
	const prefix = "/home/entry/api/"
	if w := call(proxy, "GET", prefix+"doors", ""); w.Code != 502 || !strings.Contains(w.Body.String(), "session_expired") {
		t.Fatalf("old session: %d %s", w.Code, w.Body)
	}
	if w := call(proxy, "POST", prefix+"login", loginBody); w.Code != 502 || !strings.Contains(w.Body.String(), "login_failed") || logins != 1 {
		t.Fatalf("upstream rejection: %d %s, logins=%d", w.Code, w.Body, logins)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != original {
		t.Fatal("failed login changed the old session")
	}
	if w := call(proxy, "POST", prefix+"login", loginBody); w.Code != 200 || logins != 2 {
		t.Fatalf("direct login: %d %s, logins=%d", w.Code, w.Body, logins)
	}
	if w := call(proxy, "GET", prefix+"status", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"active":true`) {
		t.Fatal("missing session after direct login")
	}
	if saved, err := ReadSession(path); err != nil || saved != (Session{DeviceID: deviceID, ID: "offline-session"}) {
		t.Fatal("saved session does not match the successful login")
	}
	data, err := os.ReadFile(path)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(data, &fields) != nil || len(fields) != 3 ||
		fields["deviceId"] == nil || fields["sessionId"] == nil || fields["expireTime_ms"] == nil {
		t.Fatal("unexpected fields in saved session")
	}
	if w := call(proxy, "POST", prefix+"logout", "{}"); w.Code != 200 {
		t.Fatal("direct logout failed")
	}
}

// TestWebLifecycle 覆盖可选短信、重启后恢复会话、门禁操作、退出和失效后直接登录。
func TestWebLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	// 登录和退出都应保存两空格缩进的 JSON，并在文件末尾保留一个换行。
	checkFormat := func() {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var formatted bytes.Buffer
		if json.Indent(&formatted, bytes.TrimSpace(data), "", "  ") != nil || string(data) != formatted.String()+"\n" {
			t.Error("unexpected session.json formatting")
		}
	}
	s, err := ReadSession(path)
	if err != nil || s.ID != "" || !deviceIDPattern.MatchString(s.DeviceID) {
		t.Fatal("missing session startup")
	}
	f := &fake{t: t, deviceID: s.DeviceID, response: `{"code":0,"data":{"openDoorState":1}}`}
	// 用当前测试会话重建网页服务，模拟重启后仅从文件恢复登录状态。
	newWeb := func() http.Handler {
		return NewWeb(path, s, loginTransport{f})
	}
	h := newWeb()
	// 用普通浏览器请求检查响应和缓存策略，无需保存登录凭据。
	request := func(method, route, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/"+route, strings.NewReader(body))
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		if method == "POST" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if r.URL.Path != "/api/"+route || r.Header.Get("Authorization") != "" {
			t.Error("web request mutated")
		}
		if w.Header().Get("Set-Cookie") != "" || w.Header().Get("X-Qinlin-View") != "" {
			t.Fatalf("%s issued browser credentials", route)
		}
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %s", route, w.Code, w.Body.String())
		}
		return w
	}
	request("GET", "status", "", 200)
	request("POST", "logout", "{}", 401)
	request("GET", "doors", "", 401)
	for _, phone := range []string{"1300000000", "130000000000", "23000000000", "1300000000x", "13000000１"} {
		request("POST", "sms", strings.Replace(smsBody, "13000000000", phone, 1), 400)
	}
	request("POST", "sms", smsBody, 200)
	request("POST", "login", `{"phone":"13000000000","code":"012345","code":"012345"}`, 400)
	for _, code := range []string{"123", "123456789", "+123", "12 3", "１２"} {
		request("POST", "login", strings.Replace(loginBody, "012345", code, 1), 400)
	}
	request("POST", "login", loginBody, 200)
	request("POST", "login", loginBody, 409)
	request("POST", "sms", smsBody, 409)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("unsafe file")
	}
	s, err = ReadSession(path)
	if err != nil || s.ID != "app:test+" || s.DeviceID != f.deviceID {
		t.Fatal("saved session does not match the login request")
	}
	checkFormat()
	h = newWeb()
	if w := request("GET", "status", "", 200); !strings.Contains(w.Body.String(), `"active":true`) {
		t.Fatal("saved session not restored")
	}
	request("GET", "doors", "", 200)
	opened := request("POST", "open", input, 200)
	if strings.TrimSpace(opened.Body.String()) != `{"opened":true}` || f.lists != 1 || f.opens != 1 {
		t.Fatalf("open=%s lists=%d opens=%d", opened.Body, f.lists, f.opens)
	}
	request("POST", "logout", "{}", 200)
	request("POST", "open", input, 401)
	if call(h, "GET", "/api/doors", "").Code != 401 {
		t.Fatal("API still accessible")
	}
	s, err = ReadSession(path)
	if err != nil || s.ID != "" || s.DeviceID != f.deviceID {
		t.Fatal("logout not persisted")
	}
	checkFormat()
	h = newWeb()
	request("POST", "login", loginBody, 200)
	f.response = `{"code":0,"msg":"登录令牌已失效","data":{"openDoorState":1}}`
	request("POST", "open", input, 502)
	status := request("GET", "status", "", 200)
	if !strings.Contains(status.Body.String(), `"active":false`) {
		t.Fatal("expired login still active")
	}
	request("POST", "login", loginBody, 200)
	request("GET", "doors", "", 200)
}

// TestWebLoginResponse 验证登录标识的优先级和冲突处理，确保异常响应不会覆盖原会话。
func TestWebLoginResponse(t *testing.T) {
	deep := strings.Repeat("[", 12) + `{"sessionId":"nested"}` + strings.Repeat("]", 12)
	for _, tc := range []struct{ name, data, want string }{
		{"token fallback", `{"user":{"token":"fallback"},"extra":null}`, "fallback"},
		{"explicit in JSON", `{"token":"other","user":"{\"sessionID\":\"explicit\"}"}`, "explicit"},
		{"same ID", `{"sessionId":"one","user":{"sessionID":"one"}}`, "one"},
		{"optional token", `{"sessionId":"one","token":null}`, "one"},
		{"conflicting IDs", `{"sessionId":"one","user":{"sessionID":"two"}}`, ""},
		{"conflicting tokens", `{"token":"one","user":{"token":"two"}}`, ""},
		{"deep conflict", `{"sessionId":"one","user":` + deep + `}`, ""},
		{"deep explicit", `{"token":"other","user":` + deep + `}`, ""},
		{"invalid explicit", `{"sessionId":{"value":"one"},"token":"other"}`, ""},
		{"null explicit", `{"sessionID":null,"token":"other"}`, ""},
		{"empty explicit", `{"sessionId":" ","token":"other"}`, ""},
		{"padded explicit", `{"sessionId":" one ","token":"other"}`, ""},
		{"encoded object as ID", `{"sessionId":"{\"id\":\"one\"}","token":"other"}`, ""},
		{"malformed nested JSON", `{"user":"[broken","token":"other"}`, ""},
		{"duplicate in JSON", `{"user":"{\"sessionId\":\"one\",\"sessionId\":\"two\"}","token":"other"}`, ""},
	} {
		// 为每个响应样本准备独立的原始会话，便于检查登录后的文件内容。
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.json")
			const original = `{"deviceId":"device"}`
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			h := NewWeb(path, Session{DeviceID: "device"},
				transportFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path != "/api/app/v1/login" {
						t.Fatalf("unexpected request %s", r.URL.Path)
					}
					return response(tc.data)
				}))
			w := call(h, "POST", "/api/login", loginBody)
			if tc.want == "" {
				data, err := os.ReadFile(path)
				if w.Code != 502 || !strings.Contains(w.Body.String(), "login_failed") || w.Header().Get("Set-Cookie") != "" ||
					err != nil || string(data) != original || call(h, "GET", "/api/doors", "").Code != 401 {
					t.Fatalf("invalid login was not rejected cleanly: %d %s", w.Code, w.Body)
				}
				return
			}
			if s, err := ReadSession(path); w.Code != 200 || err != nil || s.ID != tc.want {
				t.Fatalf("unexpected login result: %d %v", w.Code, err)
			}
		})
	}
}

// TestWebSessionErrors 验证过期会话的状态，退出保存失败时保留内存会话并保护原文件。
func TestWebSessionErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "session.json")
	expiry := float64(1)
	s := Session{ID: "stale", DeviceID: "device", Expiry: &expiry}

	h := NewWeb(path, s, &fake{t: t})
	ctx := context.Background()
	status := webRequest(h, ctx, "status", "")
	if !strings.Contains(status.Body.String(), `"active":false`) || len(status.Result().Cookies()) != 0 {
		t.Fatal("expired session accepted")
	}
	s.Expiry = nil
	// 模拟服务运行中配置目录被移除。
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	h = NewWeb(path, s, &fake{t: t})
	if err := os.Remove(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	// 每次退出失败后检查内存会话是否仍然有效。
	logout := func() int { return webRequest(h, ctx, "logout", "{}").Code }
	authorized := func() bool {
		return strings.Contains(webRequest(h, ctx, "status", "").Body.String(), `"authorized":true`)
	}
	if logout() != 500 || !authorized() {
		t.Fatal("failed save changed session")
	}
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	oversized := strings.Repeat("x", 1<<20+1)
	if err := os.WriteFile(path, []byte(oversized), 0600); err != nil {
		t.Fatal(err)
	}
	if logout() != 500 || !authorized() {
		t.Fatal("oversized session file did not prevent logout")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != oversized {
		t.Fatal("oversized session file changed")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", path); err != nil {
		t.Fatal(err)
	}
	if logout() != 500 {
		t.Fatal("replaced a symlink during logout")
	}
	if target, err := os.Readlink(path); err != nil || target != "other" {
		t.Fatal("session symlink changed")
	}
}

// TestStatusDuringSMS 验证等待短信网关时，网页仍可查询登录状态。
func TestStatusDuringSMS(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	// 阻塞模拟短信网关，直到状态查询完成。
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{DeviceID: "device"}, transportFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-release
		return response("null")
	}))
	// 异步发起网页请求，返回用于接收状态码的通道。
	request := func(route, body string) <-chan int {
		done := make(chan int, 1)
		// 独立执行请求，让测试可以同时观察短信和状态查询的完成顺序。
		go func() {
			done <- webRequest(h, context.Background(), route, body).Code
		}()
		return done
	}
	sms := request("sms", smsBody)
	select {
	case <-started:
	case code := <-sms:
		t.Fatalf("unexpected sms response %d", code)
	}
	status := request("status", "")
	select {
	case code := <-status:
		if code != 200 {
			t.Errorf("unexpected status %d", code)
		}
	case <-time.After(time.Second):
		t.Error("status blocked by SMS network call")
	}
	for _, tc := range []struct{ route, body string }{{"sms", smsBody}, {"login", loginBody}, {"logout", "{}"}} {
		select {
		case code := <-request(tc.route, tc.body):
			if code != 409 {
				t.Errorf("%s during SMS: %d", tc.route, code)
			}
		case <-time.After(time.Second):
			t.Errorf("%s blocked by SMS network call", tc.route)
		}
	}
	close(release)
	if code := <-sms; code != 200 {
		t.Errorf("sms failed: %d", code)
	}
}

// TestSessionFileValidation 验证空白标识、重复字段和大小写折叠后重名的会话字段均被拒绝。
func TestSessionFileValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	const legacy = `{"DEVICEID":"device","\u017fessionId":"test","expireTIME_MS":1.5e3,"extra":{}}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := ReadSession(path); err != nil || s.DeviceID != "device" || s.ID != "test" || s.Expiry == nil || *s.Expiry != 1500 {
		t.Fatal("legacy session fields were not decoded correctly")
	}
	for _, body := range []string{
		`{}`,
		`{"sessionId":"test"}`,
		`{"deviceId":null}`,
		`{"deviceId":""}`,
		`{"deviceId":"  ","sessionId":"test"}`,
		`{"deviceId":42}`,
		`{"deviceId":"device","sessionId":false}`,
		`{"deviceId":"device","expireTime_ms":"123"}`,
		`{"deviceId":"device","expireTime_ms":1e999}`,
		`{"deviceId":"device","sessionID":null,"sessionId":"two"}`,
		`{"deviceId":"device","sessionId":"one","sessionId":"two"}`,
		`{"deviceId":"device","sessionId":"one","sessionID":"two"}`,
		`{"deviceId":"device","sessionId":"one","\u017fessionId":"two"}`,
		`{"deviceId":"device","expireTime_m\u017f":1,"expireTime_ms":2}`,
		`{"deviceId":"device","sessionId":"  "}`,
	} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSession(path); err == nil {
			t.Errorf("invalid session file accepted: %s", body)
		}
	}
}

// TestLogoutStopsDetachedRefresh 验证请求方断开后共享刷新仍可继续，而退出登录会取消旧会话的刷新。
func TestLogoutStopsDetachedRefresh(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	// 等待刷新上下文被取消，并允许测试提前结束时主动释放模拟请求。
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		select {
		case <-r.Context().Done():
			close(stopped)
			return nil, r.Context().Err()
		case <-release:
			return response("[]")
		}
	})
	s := Session{ID: "test", DeviceID: "device"}
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), s, transport)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	// 在后台发起可取消的查询，处理器返回时通知测试继续执行。
	go func() { webRequest(h, ctx, "doors", ""); close(done) }()
	select {
	case <-started:
	case <-done:
		t.Fatal("refresh did not start")
	}
	if w := webRequest(h, context.Background(), "logout", "{}"); w.Code != 409 || !strings.Contains(w.Body.String(), "busy") {
		t.Fatalf("logout during a door request: %d %s", w.Code, w.Body)
	}
	cancel()
	<-done
	select {
	case <-stopped:
		t.Fatal("one caller canceled shared refresh")
	default:
	}
	if w := webRequest(h, context.Background(), "logout", "{}"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("refresh still running after logout")
	}
}

// webRequest 在进程内模拟 API 请求。空正文使用 GET，其他情况使用 POST。
func webRequest(h http.Handler, ctx context.Context, route, body string) *httptest.ResponseRecorder {
	method := http.MethodPost
	if body == "" {
		method = http.MethodGet
	}
	r := httptest.NewRequest(method, "/api/"+route, strings.NewReader(body)).WithContext(ctx)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

const smsBody = `{"phone":"13000000000"}`
const loginBody = `{"phone":"13000000000","code":"012345"}`

// checkWritableSession 验证短信登录、重启和退出都能原地更新文件，包括清除较长的旧内容。
func checkWritableSession(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	transport := loginTransport{&fake{t: t}}
	h := NewWeb(path, s, transport)
	if state := webRequest(h, ctx, "status", ""); !strings.Contains(state.Body.String(), `"readOnly":false`) {
		t.Fatalf("writable file marked read-only: %s", state.Body)
	}
	sms := webRequest(h, ctx, "sms", smsBody)
	if sms.Code != 200 || len(sms.Result().Cookies()) != 0 {
		t.Fatalf("sms: %d %s", sms.Code, sms.Body)
	}
	login := webRequest(h, ctx, "login", loginBody)
	saved, err := ReadSession(path)
	if login.Code != 200 || err != nil || saved.ID != "app:test+" || saved.DeviceID == s.DeviceID || saved.DeviceID != transport.deviceID {
		t.Fatalf("login: %d %s, read: %v", login.Code, login.Body, err)
	}
	h = NewWeb(path, saved, transport)
	state := webRequest(h, ctx, "status", "")
	if !strings.Contains(state.Body.String(), `"active":true`) {
		t.Fatal("could not restore session")
	}
	logout := webRequest(h, ctx, "logout", "{}")
	saved, err = ReadSession(path)
	if logout.Code != 200 || err != nil || saved != (Session{DeviceID: transport.deviceID}) {
		t.Fatalf("logout: %d %s, read: %v", logout.Code, logout.Body, err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(info, after) || info.Mode() != after.Mode() {
		t.Fatal("session file replaced or permissions changed")
	}
}

// TestSessionTempDir 检查临时目录只影响保存，失败应保留原会话。
func TestSessionTempDir(t *testing.T) {
	dir, tmp := t.TempDir(), t.TempDir()
	path := filepath.Join(dir, "session.json")
	const original = `{"deviceId":"device","sessionId":"original"}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", filepath.Join(tmp, "missing"))
	if _, loaded, err := LoadSession(dir); err != nil || loaded.ID != "original" {
		t.Fatalf("temporary directory affected session load: %v", err)
	}
	s := Session{DeviceID: "device"}
	if err := s.save(path); err == nil {
		t.Fatal("save ignored unavailable TMPDIR")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != original {
		t.Fatal("temporary file failure changed session")
	}
	t.Setenv("TMPDIR", tmp)
	if err := s.save(path); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
		t.Fatal("temporary session file left behind")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "session.json" {
		t.Fatal("unexpected files in configuration directory")
	}
}

// TestSessionWriteFailure 模拟暂存数据读取中断，检查首次保存的清理和已有文件的回滚。
func TestSessionWriteFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	const partial = "incomplete"
	if _, s, err := LoadSession(filepath.Dir(path)); err != nil || s.DeviceID == "" {
		t.Fatalf("missing session did not generate device ID: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("startup created a session file")
	}
	if err := updateSessionFile(path, strings.NewReader(partial), int64(len(partial)+1)); err == nil {
		t.Fatal("short first write succeeded")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("partial session file left behind")
	}
	const original = `{"deviceId":"original"}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	broken := io.MultiReader(strings.NewReader(strings.Repeat(partial, 4)), iotest.ErrReader(io.ErrUnexpectedEOF))
	if err := updateSessionFile(path, broken, 100); err == nil {
		t.Fatal("interrupted update succeeded")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != original {
		t.Fatal("failed update did not restore original session")
	}
}

// TestRestoreSessionFile 验证关闭失败后的恢复只作用于原文件，不能覆盖替换后的路径。
func TestRestoreSessionFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.json")
	const original = `{"deviceId":"original"}`
	if err := os.WriteFile(path, []byte(`{"deviceId":"new","sessionId":"new"}`), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := restoreSessionFile(path, info, []byte(original)); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != original {
		t.Fatal("restore did not remove the new session")
	}
	if err := os.Rename(path, filepath.Join(dir, "previous")); err != nil {
		t.Fatal(err)
	}
	if err := restoreSessionFile(path, info, []byte(original)); !os.IsNotExist(err) {
		t.Fatalf("missing session recreated: %v", err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := restoreSessionFile(path, info, []byte(original)); err == nil {
		t.Fatal("restore accepted replacement file")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "replacement" {
		t.Fatal("restore changed replacement file")
	}
}

// checkReadOnlyLogin 验证只读文件不拦截短信和验证，实际保存失败时不切换会话。
func checkReadOnlyLogin(t *testing.T, path, cause string) {
	t.Helper()
	s, err := ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	h := NewWeb(path, s, loginTransport{&fake{t: t}})
	state := webRequest(h, ctx, "status", "")
	if state.Code != 200 || !strings.Contains(state.Body.String(), `"readOnly":false`) {
		t.Fatalf("unexpected status: %s", state.Body)
	}
	sms := webRequest(h, ctx, "sms", smsBody)
	if sms.Code != 200 || len(sms.Result().Cookies()) != 0 {
		t.Fatalf("sms: %d %s", sms.Code, sms.Body)
	}
	var logs strings.Builder
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)
	login := webRequest(h, ctx, "login", loginBody)
	if login.Code != 500 || strings.TrimSpace(login.Body.String()) != `{"error":"save_failed"}` || len(login.Result().Cookies()) != 0 {
		t.Fatalf("login: %d %s", login.Code, login.Body)
	}
	if !strings.Contains(logs.String(), "session.json") || !strings.Contains(logs.String(), "error=save_failed") ||
		!strings.Contains(logs.String(), cause) {
		t.Fatalf("missing save failure details: %s", logs.String())
	}
	for _, secret := range []string{"13000000000", "012345", "app:test+"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("save failure logged credentials")
		}
	}
	if after := webRequest(h, ctx, "status", ""); after.Body.String() != state.Body.String() {
		t.Fatal("failed login changed active session")
	}
}

// TestReadOnlySession 验证只读目录不影响可写文件，写入失败后恢复权限即可重试。
func TestReadOnlySession(t *testing.T) {
	ctx := context.Background()
	for _, target := range []string{"directory", "file"} {
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "session.json")
			const original = `{"sessionId":"app:test+","deviceId":"device","expireTime_ms":1}`
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			if target == "directory" {
				if err := os.Chmod(dir, 0500); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(dir, 0700)
				checkWritableSession(t, path)
				return
			}
			if err := os.Chmod(path, 0400); err != nil {
				t.Fatal(err)
			}
			// 特权进程可能仍能写入，服务应遵循实际文件操作的结果。
			probe, err := os.OpenFile(path, os.O_RDWR, 0)
			if err == nil {
				probe.Close()
				checkWritableSession(t, path)
				return
			}
			openErr, ok := err.(*os.PathError)
			if !ok || !os.IsPermission(err) {
				t.Fatal(err)
			}
			checkReadOnlyLogin(t, path, openErr.Err.Error())
			s, err := ReadSession(path)
			if err != nil {
				t.Fatal(err)
			}

			s.Expiry = nil
			f := &fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}
			h := NewWeb(path, s, f)
			state := webRequest(h, ctx, "status", "")
			if state.Code != 200 || !strings.Contains(state.Body.String(), `"active":true`) {
				t.Fatal("read-only session not active")
			}
			if w := webRequest(h, ctx, "logout", "{}"); w.Code != 500 || !strings.Contains(w.Body.String(), "save_failed") || len(w.Result().Cookies()) != 0 {
				t.Errorf("logout: %d %s", w.Code, w.Body)
			}
			if w := webRequest(h, ctx, "open", input); w.Code != 200 || f.opens != 1 {
				t.Fatal("read-only session lost door access")
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != original {
				t.Error("read-only session was changed")
			}
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
			if w := webRequest(h, ctx, "logout", "{}"); w.Code != 200 {
				t.Fatalf("retry logout: %d %s", w.Code, w.Body)
			}
			if saved, err := ReadSession(path); err != nil || saved != (Session{DeviceID: s.DeviceID}) {
				t.Fatal("logout did not persist after write access was restored")
			}
		})
	}
}

// TestSMSResend 取消的申请不发送，网关限流后仍能立即申请或直接登录。
func TestSMSResend(t *testing.T) {
	calls := 0
	upstream := loginTransport{&fake{t: t}}
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{DeviceID: "device"}, transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/member/sms/sendSecurityCode" {
			calls++
			if calls%2 == 0 {
				return &http.Response{StatusCode: 429, Body: http.NoBody}, nil
			}
		}
		return upstream.RoundTrip(r)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if w := webRequest(h, ctx, "sms", smsBody); w.Code == 200 || calls != 0 {
		t.Fatal("canceled SMS started work")
	}
	for i, want := range []int{200, 429, 200, 429} {
		if w := call(h, "POST", "/api/sms", smsBody); w.Code != want || calls != i+1 {
			t.Fatalf("attempt %d: status=%d calls=%d", i+1, w.Code, calls)
		}
	}
	if w := call(h, "POST", "/api/login", loginBody); w.Code != 200 || calls != 4 {
		t.Fatalf("login after throttling: status=%d sms=%d", w.Code, calls)
	}
}

// TestSMSResponse 回放短信网关的成功、拒绝及传输异常，检查本地状态码和脱敏日志。
func TestSMSResponse(t *testing.T) {
	var logs strings.Builder
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)
	for _, tc := range []struct {
		status int
		body   io.Reader
		err    error
		want   int
		reason string
	}{
		{200, strings.NewReader(recordedSMSSuccess), nil, 200, "-"},
		{200, strings.NewReader(`{"code":0}`), nil, 200, "-"},
		{200, strings.NewReader(`{"success":true,"code":"200"}`), nil, 200, "-"},
		{200, strings.NewReader(`{"success":true,"code":"0"}`), nil, 200, "-"},
		{200, strings.NewReader(`{"code":1,"message":"发送过于频繁，请稍后再试"}`), nil, 429, "wait"},
		{200, strings.NewReader(`{"success":false,"msg":"短信网关限流"}`), nil, 429, "wait"},
		{200, strings.NewReader(`{"code":429}`), nil, 429, "wait"},
		{200, strings.NewReader(`{"code":0,"message":"请勿频繁申请"}`), nil, 200, "-"},
		{200, strings.NewReader(`{"code":1,"message":"申请被拒绝"}`), nil, 502, "sms_rejected"},
		{200, strings.NewReader(`{"success":false,"code":0,"message":"13000000000"}`), nil, 502, "sms_rejected"},
		{200, strings.NewReader(`{"success":true,"code":"500"}`), nil, 502, "sms_rejected"},
		{200, strings.NewReader(`{"code":"200"}`), nil, 502, "sms_rejected"},
		{200, strings.NewReader("not JSON"), nil, 502, "sms_response"},
		{403, strings.NewReader(`{"message":"13000000000"}`), nil, 502, "sms_http_403"},
		{429, http.NoBody, nil, 429, "wait"},
		{0, nil, context.DeadlineExceeded, 502, "sms_timeout"},
		{0, nil, io.EOF, 502, "sms_network"},
		{200, iotest.ErrReader(context.DeadlineExceeded), nil, 502, "sms_timeout"},
		{200, iotest.ErrReader(io.ErrUnexpectedEOF), nil, 502, "sms_network"},
		{200, strings.NewReader(strings.Repeat("x", 1<<20+1)), nil, 502, "sms_too_large"},
	} {
		logs.Reset()
		calls := 0
		// 按样本返回指定的传输错误或响应正文，并记录是否重复调用。
		h := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{}, transportFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if tc.err != nil {
				return nil, tc.err
			}
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(tc.body)}, nil
		}))
		w := webRequest(h, context.Background(), "sms", smsBody)
		cookies := w.Result().Cookies()
		if calls != 1 || w.Code != tc.want {
			t.Errorf("calls %d, status %d, expected %d", calls, w.Code, tc.want)
		}
		if len(cookies) != 0 || (tc.want == 200 && strings.TrimSpace(w.Body.String()) != "true") {
			t.Error("unexpected SMS response or cookie")
		}
		errorOK := strings.Contains(logs.String(), " error="+tc.reason)
		if tc.reason == "-" {
			errorOK = !strings.Contains(logs.String(), " error=")
		}
		if !strings.Contains(logs.String(), "path=/api/sms") || !errorOK ||
			strings.Contains(logs.String()+w.Body.String(), "13000000000") {
			t.Errorf("upstream %d, expected %s: status %d, logs %q", tc.status, tc.reason, w.Code, logs.String())
		}
	}
}
