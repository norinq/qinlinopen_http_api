package integration

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"qinlinopen_http_api/internal/qinlin"
)

type loginTransport struct{ *fake }

func (f loginTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := ""
	switch r.URL.Path {
	case "/member/sms/sendSecurityCode":
		if r.Header["appid"][0] != "test" || len(r.Header["sign"][0]) != 32 {
			f.t.Error("missing SMS headers")
		}
		body = `{"code":0}`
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

func TestWebLifecycle(t *testing.T) {
	t.Setenv("QINLIN_SMS_APP_ID", "test")
	t.Setenv("QINLIN_SMS_APP_SECRET", "test")
	t.Setenv("QINLIN_AES_KEY", "00000000000000000000000000000000")
	path := filepath.Join(t.TempDir(), "session.json")
	s, err := qinlin.ReadSession(path)
	if err != nil || s.ID != "" || len(s.DeviceID) != 32 {
		t.Fatal("missing session startup")
	}
	s.DeviceID = "device"
	f := &fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}
	newWeb := func() http.Handler {
		return qinlin.NewWeb(path, s, func(string) string { return "secret" }, loginTransport{f})
	}
	h := newWeb()
	var cookie *http.Cookie
	var view string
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
	request("POST", "login", `{"phone":"13000000000","code":"012345"}`, 400)
	sms := request("POST", "sms", `{"phone":"13000000000"}`, 200)
	request("POST", "login", `{"phone":"13000000000","code":"012345"}`, 400)
	cookie = sms.Result().Cookies()[0]
	request("POST", "sms", `{"phone":"13000000000"}`, 429)
	request("POST", "login", `{"phone":"13000000000","code":"012345","code":"012345"}`, 400)
	w := request("POST", "login", `{"phone":"13000000000","code":"012345"}`, 200)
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
	cookie = request("POST", "sms", `{"phone":"13000000000"}`, 200).Result().Cookies()[0]
	login := request("POST", "login", `{"phone":"13000000000","code":"012345"}`, 200)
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
	request("POST", "sms", `{"phone":"13000000000"}`, 200)
}

func TestWebLoginResponse(t *testing.T) {
	t.Setenv("QINLIN_SMS_APP_ID", "test")
	t.Setenv("QINLIN_SMS_APP_SECRET", "test")
	t.Setenv("QINLIN_AES_KEY", strings.Repeat("0", 32))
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
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.json")
			const original = `{"deviceId":"device"}`
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			h := qinlin.NewWeb(path, qinlin.Session{DeviceID: "device"}, func(string) string { return "secret" },
				transportFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/member/sms/sendSecurityCode" {
						return response("null")
					}
					return response(tc.data)
				}))
			post := func(route, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", "/web/"+route, strings.NewReader(body))
				r.Header.Set("X-Qinlin-Web", "1")
				if cookie != nil {
					r.AddCookie(cookie)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			sms := post("sms", `{"phone":"13000000000"}`, nil)
			if sms.Code != 200 || len(sms.Result().Cookies()) != 1 {
				t.Fatal("failed to start login")
			}
			w := post("login", `{"phone":"13000000000","code":"012345"}`, sms.Result().Cookies()[0])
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

func TestWebSessionErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "session.json")
	expiry := float64(1)
	s := qinlin.Session{ID: "stale", DeviceID: "device", Expiry: &expiry}
	token := func(string) string { return "secret" }
	h := qinlin.NewWeb(path, s, token, &fake{t: t})
	var view string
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
	h = qinlin.NewWeb(path, s, token, &fake{t: t})
	cookie := request("POST", "unlock", nil).Result().Cookies()[0]
	if request("POST", "logout", cookie).Code != 500 || !strings.Contains(request("GET", "status", cookie).Body.String(), `"authorized":true`) {
		t.Fatal("failed save changed session")
	}
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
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

func TestStatusDuringSMS(t *testing.T) {
	t.Setenv("QINLIN_SMS_APP_ID", "test")
	t.Setenv("QINLIN_SMS_APP_SECRET", "test")
	t.Setenv("QINLIN_AES_KEY", "00000000000000000000000000000000")
	started, release := make(chan struct{}), make(chan struct{})
	h := qinlin.NewWeb(filepath.Join(t.TempDir(), "session.json"), qinlin.Session{DeviceID: "device"}, func(string) string { return "test" }, transportFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-release
		return response("null")
	}))
	request := func(method, path, body string) <-chan int {
		done := make(chan int, 1)
		go func() {
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("X-Qinlin-Web", "1")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			done <- w.Code
		}()
		return done
	}
	sms := request("POST", "/web/sms", `{"phone":"13000000000"}`)
	select {
	case <-started:
	case code := <-sms:
		t.Fatalf("unexpected sms response %d", code)
	}
	status := request("GET", "/web/status", "")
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

func TestWebStalePage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	f := &fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}
	var h http.Handler
	var cookie *http.Cookie
	var view string
	post := func(route, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/web/"+route, strings.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.Header.Set("X-Qinlin-Web", "1")
		r.Header.Set("X-Qinlin-View", view)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, id := range []string{"old", "new"} {
		s := qinlin.Session{DeviceID: "device", ID: "app:test+", WebID: id}
		h = qinlin.NewWeb(path, s, func(string) string { return "secret" }, f)
		w := post("unlock", `{"token":"secret"}`)
		cookie = w.Result().Cookies()[0]
		if id == "old" {
			view = w.Header().Get("X-Qinlin-View")
		}
	}
	// Tabs share the current cookie, but the older tab displays the previous account.
	if w := post("open", input); w.Code != 409 || f.opens != 0 || f.lists != 0 {
		t.Error("stale open reached backend")
	}
	if w := post("logout", "{}"); w.Code != 409 {
		t.Error("stale logout accepted")
	}
}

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

func TestLogoutStopsDetachedRefresh(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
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
	h := qinlin.NewWeb(filepath.Join(t.TempDir(), "session.json"), s, func(string) string { return "secret" }, transport)
	var cookie *http.Cookie
	var view string
	request := func(ctx context.Context, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/web/"+path, strings.NewReader(body)).WithContext(ctx)
		r.Header.Set("X-Qinlin-Web", "1")
		r.Header.Set("X-Qinlin-View", view)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	auth := request(context.Background(), "POST", "unlock", `{"token":"secret"}`)
	cookie = auth.Result().Cookies()[0]
	view = auth.Header().Get("X-Qinlin-View")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { request(ctx, "GET", "doors", ""); close(done) }()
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
	if w := request(context.Background(), "POST", "logout", "{}"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("refresh still running after logout")
	}
}
