package integration

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"qinlinopen_http_api/internal/qinlin"
)

// HTTP 200 from POST /member/sms/sendSecurityCode on 2026-12-19.
// Only the observed JSON fields are replayed, without request or session data.
const recordedSMSSuccess = `{"code":0,"success":true,"message":"success","data":null}`

type loginTransport struct{ *fake }

// RoundTrip 回放短信成功响应，检查登录请求字段，并将门禁相关请求交给共享模拟传输层。
func (f loginTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := ""
	switch r.URL.Path {
	case "/member/sms/sendSecurityCode":
		if len(r.Header["appid"]) != 1 || r.Header["appid"][0] == "" || len(r.Header["sign"]) != 1 || len(r.Header["sign"][0]) != 32 {
			f.t.Error("missing SMS headers")
		}
		body = recordedSMSSuccess
	case "/api/app/v1/login":
		var input map[string]any
		if json.NewDecoder(r.Body).Decode(&input) != nil || input["smsCode"] != "012345" || len(input["mobile"].(string)) != 32 || r.URL.RawQuery != "sessionId=" {
			f.t.Error("invalid login")
		}
		body = `{"success":true,"data":{"token":"other","user":{"sessionId":"app:test+"}}}`
	default:
		return f.fake.RoundTrip(r)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// TestWebLifecycle 覆盖短信登录、重启后恢复授权、门禁操作、浏览器解锁、退出和会话失效流程。
func TestWebLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	s, err := qinlin.ReadSession(path)
	if err != nil || s.ID != "" || len(s.DeviceID) != 32 {
		t.Fatal("missing session startup")
	}
	s.DeviceID = "device"
	f := &fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}
	// 用当前测试会话重建网页服务，模拟重启后仅从文件恢复登录状态。
	newWeb := func() http.Handler {
		// 让各次启动使用相同令牌，以便检验登录实例变化对旧 Cookie 的影响。
		return qinlin.NewWeb(path, s, func(string) string { return "secret" }, loginTransport{f})
	}
	h := newWeb()
	var cookie *http.Cookie
	var view string
	// 携带当前浏览器凭据发起请求，更新视图标识并检查响应状态和缓存策略。
	request := func(method, route, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/web/"+route, strings.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.Header.Set("X-Qinlin-Web", "1")
		r.Header.Set("X-Qinlin-View", view)
		r.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if r.URL.Path != "/web/"+route || r.Header.Get("Authorization") != "" {
			t.Error("web request mutated")
		}
		if w.Code == 200 && (route == "unlock" || route == "login" || route == "status") {
			view = w.Header().Get("X-Qinlin-View")
		}
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %s", route, w.Code, w.Body.String())
		}
		return w
	}
	if w := call(h, "GET", "/", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "手机号码") {
		t.Fatal("missing page")
	}
	if w := call(h, "POST", "/web/logout", "{}"); w.Code != 403 {
		t.Fatal("missing web header")
	}
	request("GET", "doors", "", 401)
	request("POST", "login", loginBody, 400)
	sms := request("POST", "sms", smsBody, 200)
	request("POST", "login", loginBody, 400)
	cookie = sms.Result().Cookies()[0]
	request("POST", "sms", smsBody, 429)
	request("POST", "login", `{"phone":"13000000000","code":"012345","code":"012345"}`, 400)
	w := request("POST", "login", loginBody, 200)
	cookie = w.Result().Cookies()[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || strings.Contains(cookie.Value, "app:test+") {
		t.Fatal("unsafe cookie")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("unsafe file")
	}
	s, err = qinlin.ReadSession(path)
	if err != nil || s.ID != "app:test+" {
		t.Fatal("session missing")
	}
	h = newWeb()
	view = ""
	request("GET", "status", "", 200)
	request("GET", "doors", "", 200)
	request("POST", "open", input, 200)
	if f.opens != 1 {
		t.Fatal("open count")
	}
	oldCookie := cookie
	cookie = nil
	request("POST", "open", input, 401)
	request("POST", "logout", "{}", 401)
	request("POST", "unlock", `{"token":"wrong"}`, 401)
	cookie = request("POST", "unlock", `{"token":"secret"}`, 200).Result().Cookies()[0]
	request("POST", "logout", "{}", 200)
	request("POST", "open", input, 401)
	if call(h, "GET", "/doors", "").Code != 401 {
		t.Fatal("API still accessible")
	}
	s, err = qinlin.ReadSession(path)
	if err != nil || s.ID != "" || s.DeviceID != "device" {
		t.Fatal("logout not persisted")
	}
	// A new login may return the same upstream identifier.
	h = newWeb()
	cookie = request("POST", "sms", smsBody, 200).Result().Cookies()[0]
	login := request("POST", "login", loginBody, 200)
	cookie = oldCookie
	request("GET", "doors", "", 401)

	// A fresh instance has no SMS cooldown from the previous login.
	s, err = qinlin.ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	h = newWeb()
	cookie = login.Result().Cookies()[0]
	f.response = `{"code":0,"msg":"登录令牌已失效","data":{"openDoorState":1}}`
	request("POST", "open", input, 502)
	status := request("GET", "status", "", 200)
	if !strings.Contains(status.Body.String(), `"active":false`) || view != "" {
		t.Fatal("expired login still active")
	}
	request("POST", "sms", smsBody, 200)
}

// TestWebLoginResponse 验证登录标识的优先级和冲突处理，确保异常响应不会覆盖原会话或授权浏览器。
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
			// 提供固定的测试令牌，以便在无效登录后检查 API 是否仍拒绝访问。
			h := qinlin.NewWeb(path, qinlin.Session{DeviceID: "device"}, func(string) string { return "secret" },
				// 先模拟短信受理，再将当前样本作为登录响应的 data 字段返回。
				transportFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/member/sms/sendSecurityCode" {
						return response("null")
					}
					return response(tc.data)
				}))
			ctx := context.Background()
			sms := webRequest(h, ctx, "sms", smsBody, nil, "")
			if sms.Code != 200 || len(sms.Result().Cookies()) != 1 {
				t.Fatal("failed to start login")
			}
			w := webRequest(h, ctx, "login", loginBody, sms.Result().Cookies()[0], "")
			if tc.want == "" {
				data, err := os.ReadFile(path)
				if w.Code != 502 || !strings.Contains(w.Body.String(), "login_failed") || w.Header().Get("Set-Cookie") != "" ||
					err != nil || string(data) != original || call(h, "GET", "/doors", "").Code != 401 {
					t.Fatalf("invalid login was not rejected cleanly: %d %s", w.Code, w.Body)
				}
				return
			}
			if s, err := qinlin.ReadSession(path); w.Code != 200 || err != nil || s.ID != tc.want {
				t.Fatalf("unexpected login result: %d %v", w.Code, err)
			}
		})
	}
}

// TestWebSessionErrors 验证过期会话和篡改的 Cookie 被拒绝，退出保存失败时保留内存会话并保护原文件。
func TestWebSessionErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "session.json")
	expiry := float64(1)
	s := qinlin.Session{ID: "stale", DeviceID: "device", Expiry: &expiry}
	// 固定令牌，避免令牌变化干扰会话持久化失败时的授权检查。
	token := func(string) string { return "secret" }
	h := qinlin.NewWeb(path, s, token, &fake{t: t})
	var view string
	// 构造解锁、状态和退出请求，沿用最近一次成功响应中的视图标识。
	request := func(method, route string, cookie *http.Cookie) *httptest.ResponseRecorder {
		body := "{}"
		if route == "unlock" {
			body = `{"token":"secret"}`
		}
		r := httptest.NewRequest(method, "/web/"+route, strings.NewReader(body))
		r.Header.Set("X-Qinlin-Web", "1")
		r.Header.Set("X-Qinlin-View", view)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if r.URL.Path != "/web/"+route || r.Header.Get("Authorization") != "" {
			t.Error("web request mutated")
		}
		if w.Code == 200 && (route == "unlock" || route == "login" || route == "status") {
			view = w.Header().Get("X-Qinlin-View")
		}
		return w
	}
	if !strings.Contains(request("GET", "status", nil).Body.String(), `"active":false`) || request("POST", "unlock", nil).Code != 401 {
		t.Fatal("expired session accepted")
	}
	s.Expiry = nil
	// Simulate losing write access after the startup check.
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	h = qinlin.NewWeb(path, s, token, &fake{t: t})
	if err := os.Remove(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	cookie := request("POST", "unlock", nil).Result().Cookies()[0]
	if request("POST", "logout", cookie).Code != 500 || !strings.Contains(request("GET", "status", cookie).Body.String(), `"authorized":true`) {
		t.Fatal("failed save changed session")
	}
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("original"), 0400); err != nil {
		t.Fatal(err)
	}
	if request("POST", "logout", cookie).Code != 500 {
		t.Fatal("replaced session made read-only after startup")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	oversized := strings.Repeat("x", 1<<20+1)
	if err := os.WriteFile(path, []byte(oversized), 0600); err != nil {
		t.Fatal(err)
	}
	if request("POST", "logout", cookie).Code != 500 || !strings.Contains(request("GET", "status", cookie).Body.String(), `"authorized":true`) {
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
	if request("POST", "logout", cookie).Code != 500 {
		t.Fatal("replaced a symlink during logout")
	}
	if target, err := os.Readlink(path); err != nil || target != "other" {
		t.Fatal("session symlink changed")
	}
	cookie.Value += "x"
	if request("POST", "logout", cookie).Code != 401 {
		t.Fatal("tampered cookie accepted")
	}
}

// TestStatusDuringSMS 验证等待短信网关时，网页仍可查询登录状态。
func TestStatusDuringSMS(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	// 使用固定令牌并阻塞模拟短信网关，直到状态查询完成。
	h := qinlin.NewWeb(filepath.Join(t.TempDir(), "session.json"), qinlin.Session{DeviceID: "device"}, func(string) string { return "test" }, transportFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-release
		return response("null")
	}))
	// 异步发起网页请求，返回用于接收状态码的通道。
	request := func(route, body string) <-chan int {
		done := make(chan int, 1)
		// 独立执行请求，让测试可以同时观察短信和状态查询的完成顺序。
		go func() {
			done <- webRequest(h, context.Background(), route, body, nil, "").Code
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
	close(release)
	if code := <-sms; code != 200 {
		t.Errorf("sms failed: %d", code)
	}
}

// TestWebStalePage 验证旧标签页即使携带新 Cookie，也无法用过期视图开门或退出。
func TestWebStalePage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	f := &fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}
	ctx := context.Background()
	var h http.Handler
	var cookie *http.Cookie
	var view string
	for _, id := range []string{"old", "new"} {
		s := qinlin.Session{DeviceID: "device", ID: "app:test+", WebID: id}
		// 保持令牌和会话 ID 不变，仅切换网页登录实例以模拟另一个标签页重新登录。
		h = qinlin.NewWeb(path, s, func(string) string { return "secret" }, f)
		w := webRequest(h, ctx, "unlock", `{"token":"secret"}`, cookie, view)
		cookie = w.Result().Cookies()[0]
		if id == "old" {
			view = w.Header().Get("X-Qinlin-View")
		}
	}
	// Tabs share the current cookie, but the older tab displays the previous account.
	if w := webRequest(h, ctx, "open", input, cookie, view); w.Code != 409 || f.opens != 0 || f.lists != 0 {
		t.Error("stale open reached backend")
	}
	if w := webRequest(h, ctx, "logout", "{}", cookie, view); w.Code != 409 {
		t.Error("stale logout accepted")
	}
}

// TestSessionFileValidation 验证空白标识、重复字段和大小写折叠后重名的会话字段均被拒绝。
func TestSessionFileValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	for _, body := range []string{
		`{"deviceId":"  ","sessionId":"test"}`,
		`{"deviceId":"device","sessionId":"one","sessionId":"two"}`,
		`{"deviceId":"device","sessionId":"one","sessionID":"two"}`,
		`{"deviceId":"device","sessionId":"one","\u017fessionId":"two"}`,
		`{"deviceId":"device","expireTime_m\u017f":1,"expireTime_ms":2}`,
		`{"deviceId":"device","sessionId":"  "}`,
	} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := qinlin.ReadSession(path); err == nil {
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
	s := qinlin.Session{ID: "test", DeviceID: "device"}
	// 使用固定令牌解锁测试会话，后续请求共享同一份刷新状态。
	h := qinlin.NewWeb(filepath.Join(t.TempDir(), "session.json"), s, func(string) string { return "secret" }, transport)
	auth := webRequest(h, context.Background(), "unlock", `{"token":"secret"}`, nil, "")
	cookie := auth.Result().Cookies()[0]
	view := auth.Header().Get("X-Qinlin-View")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	// 在后台发起可取消的查询，处理器返回时通知测试继续执行。
	go func() { webRequest(h, ctx, "doors", "", cookie, view); close(done) }()
	select {
	case <-started:
	case <-done:
		t.Fatal("refresh did not start")
	}
	cancel()
	<-done
	select {
	case <-stopped:
		t.Fatal("one caller canceled shared refresh")
	default:
	}
	if w := webRequest(h, context.Background(), "logout", "{}", cookie, view); w.Code != 200 {
		t.Fatal(w.Code)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("refresh still running after logout")
	}
}

// webRequest 在进程内模拟携带 Cookie 和视图标识的网页请求。空正文使用 GET，其他情况使用 POST。
func webRequest(h http.Handler, ctx context.Context, route, body string, cookie *http.Cookie, view string) *httptest.ResponseRecorder {
	method := http.MethodPost
	if body == "" {
		method = http.MethodGet
	}
	r := httptest.NewRequest(method, "/web/"+route, strings.NewReader(body)).WithContext(ctx)
	r.Header.Set("X-Qinlin-Web", "1")
	r.Header.Set("X-Qinlin-View", view)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

const smsBody = `{"phone":"13000000000"}`
const loginBody = `{"phone":"13000000000","code":"012345"}`

// TestReadOnlySession 验证只读会话可解锁和开门，但禁止退出、申请短信和提交验证码。
func TestReadOnlySession(t *testing.T) {
	ctx := context.Background()
	for _, target := range []string{"directory", "file"} {
		// 分别将目录或已有会话文件设为只读，验证两种部署执行相同的访问限制。
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "session.json")
			const original = `{"sessionId":"app:test+","deviceId":"device"}`
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			if target == "directory" {
				if err := os.Chmod(dir, 0500); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(dir, 0700)
			} else if err := os.Chmod(path, 0400); err != nil {
				t.Fatal(err)
			}
			s, err := qinlin.ReadSession(path)
			if err != nil {
				t.Fatal(err)
			}
			// 让有效和过期会话使用同一测试令牌，单独验证只读限制。
			token := func(string) string { return "secret" }
			f := &fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}
			h := qinlin.NewWeb(path, s, token, f)
			unlock := webRequest(h, ctx, "unlock", `{"token":"secret"}`, nil, "")
			if unlock.Code != 200 || len(unlock.Result().Cookies()) != 1 {
				t.Fatal("read-only session could not be unlocked")
			}
			cookie, view := unlock.Result().Cookies()[0], unlock.Header().Get("X-Qinlin-View")
			if w := webRequest(h, ctx, "logout", "{}", cookie, view); w.Code != 403 || !strings.Contains(w.Body.String(), "session_read_only") {
				t.Errorf("logout: %d %s", w.Code, w.Body)
			}
			if w := webRequest(h, ctx, "open", input, cookie, view); w.Code != 200 || f.opens != 1 {
				t.Fatal("read-only session lost door access")
			}
			expired := float64(1)
			s.Expiry = &expired
			// 将任何上游调用标为失败，确保只读检查发生在发送请求之前。
			h = qinlin.NewWeb(path, s, token, transportFunc(func(*http.Request) (*http.Response, error) {
				t.Error("read-only login reached upstream")
				return response("null")
			}))
			if w := webRequest(h, ctx, "status", "", nil, ""); !strings.Contains(w.Body.String(), `"readOnly":true`) {
				t.Error("missing read-only status")
			}
			for route, body := range map[string]string{"sms": smsBody, "login": loginBody} {
				w := webRequest(h, ctx, route, body, nil, "")
				if w.Code != 403 || !strings.Contains(w.Body.String(), "session_read_only") || len(w.Result().Cookies()) != 0 {
					t.Errorf("%s: %d %s", route, w.Code, w.Body)
				}
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != original {
				t.Error("read-only session was changed")
			}
		})
	}
}

// TestCanceledSMS 验证已取消的短信请求不会访问网关、下发凭据或占用下一次申请的冷却时间。
func TestCanceledSMS(t *testing.T) {
	calls := 0
	// 统计模拟网关调用次数，确保只有后续有效请求到达网关。
	h := qinlin.NewWeb(filepath.Join(t.TempDir(), "session.json"), qinlin.Session{}, nil, transportFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return response("null")
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := webRequest(h, ctx, "sms", smsBody, nil, "")
	if calls != 0 || w.Code == 200 || len(w.Result().Cookies()) != 0 {
		t.Errorf("canceled SMS started work: calls=%d status=%d", calls, w.Code)
	}
	if w := webRequest(h, context.Background(), "sms", smsBody, nil, ""); w.Code != 200 || calls != 1 {
		t.Error("canceled request consumed the cooldown")
	}
}

// TestLoginFailureLogs 检查登录、退出和解锁失败时的日志类别，排除手机号、验证码及浏览器凭据。
func TestLoginFailureLogs(t *testing.T) {
	var logs strings.Builder
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)
	h := qinlin.NewWeb(filepath.Join(t.TempDir(), "session.json"), qinlin.Session{}, nil, nil)
	cookie := &http.Cookie{Name: "qinlin_sms", Value: "private-cookie"}
	webRequest(h, context.Background(), "login?private-query", loginBody, cookie, "private-view")
	webRequest(h, context.Background(), "logout", "{}", cookie, "private-view")
	webRequest(h, context.Background(), "unlock", `{"token":"private-token"}`, nil, "")
	for _, want := range []string{"path=/web/login status=400", "error=invalid_code", "path=/web/logout status=401", "error=unauthorized", "path=/web/unlock status=401", "error=invalid_token"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing log field %q", want)
		}
	}
	for _, secret := range []string{"13000000000", "012345", "private-"} {
		if strings.Contains(logs.String(), secret) {
			t.Error("sensitive request data in logs")
		}
	}
}

// TestSMSResponse 回放短信网关的成功、拒绝及传输异常，检查本地状态码、Cookie 和脱敏日志。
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
		h := qinlin.NewWeb(filepath.Join(t.TempDir(), "session.json"), qinlin.Session{}, nil, transportFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if tc.err != nil {
				return nil, tc.err
			}
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(tc.body)}, nil
		}))
		w := webRequest(h, context.Background(), "sms", smsBody, nil, "")
		cookies := w.Result().Cookies()
		if calls != 1 || w.Code != tc.want {
			t.Errorf("calls %d, status %d, expected %d", calls, w.Code, tc.want)
		}
		if tc.want == 200 {
			if strings.TrimSpace(w.Body.String()) != "true" || len(cookies) != 1 ||
				cookies[0].Name != "qinlin_sms" || cookies[0].Value == "" || !cookies[0].HttpOnly ||
				cookies[0].Path != "/web/login" || cookies[0].MaxAge != 300 {
				t.Error("SMS acceptance must return true and a five-minute login cookie")
			}
		} else if len(cookies) != 0 {
			t.Error("failed SMS request set a cookie")
		}
		if !strings.Contains(logs.String(), "path=/web/sms") || !strings.Contains(logs.String(), "error="+tc.reason) ||
			strings.Contains(logs.String()+w.Body.String(), "13000000000") {
			t.Errorf("upstream %d, expected %s: status %d, logs %q", tc.status, tc.reason, w.Code, logs.String())
		}
	}
}

// TestWebIcon 验证图标请求直接返回 204，同时保持其他未知路径的鉴权要求。
func TestWebIcon(t *testing.T) {
	h := qinlin.NewWeb("", qinlin.Session{}, nil, nil)
	if call(h, "GET", "/favicon.ico", "").Code != 204 || call(h, "GET", "/private", "").Code != 401 {
		t.Fatal("unexpected icon or protected route status")
	}
}
