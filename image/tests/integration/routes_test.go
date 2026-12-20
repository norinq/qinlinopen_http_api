package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDoorClients 验证浏览器和脚本共用门禁接口，旧版请求头和 Cookie 不影响结果。
func TestDoorClients(t *testing.T) {
	f := &fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}
	s := Session{ID: "app:test+", DeviceID: "device"}
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), s, f)
	for _, tc := range []struct {
		name   string
		header http.Header
	}{
		{"脚本", http.Header{}},
		{"网页", http.Header{"Origin": {"https://example.com"}, "Sec-Fetch-Site": {"same-origin"}, "Sec-Fetch-Dest": {"empty"}}},
		{"旧网页", http.Header{"Cookie": {"qinlin_web_v2=old; qinlin_sms_v2=old"}, "X-Qinlin-Web": {"1"}, "X-Qinlin-View": {"old"}}},
		{"代理", http.Header{"Cookie": {"proxy=example"}, "Referer": {"https://example.com/entry/"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := f.opens
			for _, r := range []*http.Request{
				httptest.NewRequest("GET", "/api/doors", nil),
				httptest.NewRequest("HEAD", "/api/doors", nil),
				httptest.NewRequest("POST", "/api/open", strings.NewReader(input)),
				httptest.NewRequest("GET", getOpenPath, nil),
			} {
				r.Header = tc.header.Clone()
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" ||
					w.Header().Get("Set-Cookie") != "" || w.Header().Get("X-Qinlin-View") != "" {
					t.Errorf("%s %s: status=%d, headers=%v", r.Method, r.URL.Path, w.Code, w.Header())
				}
			}
			if f.lists != 1 || f.opens != before+2 {
				t.Fatalf("lists=%d opens=%d", f.lists, f.opens-before)
			}
		})
	}
	if w := call(NewHandler(Session{}, f), "GET", getOpenPath, ""); w.Code != 401 {
		t.Errorf("GET without server session: got %d", w.Code)
	}
}

// TestAPIMethods 错误方法应给出准确的 Allow，不能查询上游或修改共享会话。
func TestAPIMethods(t *testing.T) {
	s := Session{ID: "app:test+", DeviceID: "device"}
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected upstream request to %s", r.URL.Path)
		return nil, failed
	})
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), s, transport)
	for _, tc := range []struct{ method, path, allow string }{
		{"POST", "/api/status", "GET, HEAD"},
		{"GET", "/api/sms", "POST"},
		{"GET", "/api/login", "POST"},
		{"GET", "/api/logout", "POST"},
		{"POST", "/api/doors", "GET, HEAD"},
		{"HEAD", getOpenPath, "GET, POST"},
		{"PUT", getOpenPath, "GET, POST"},
	} {
		w := call(h, tc.method, tc.path, "")
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != tc.allow ||
			w.Header().Get("Cache-Control") != "no-store" ||
			(tc.method != "HEAD" && strings.TrimSpace(w.Body.String()) != `{"error":"method_not_allowed"}`) {
			t.Errorf("%s %s: status=%d Allow=%q body=%s", tc.method, tc.path, w.Code, w.Header().Get("Allow"), w.Body)
		}
	}
	if w := call(h, "HEAD", "/api/status", ""); w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("HEAD status: %d", w.Code)
	}
	if w := call(h, "GET", "/api/status", ""); !strings.Contains(w.Body.String(), `"active":true`) {
		t.Error("unsupported method changed session")
	}
	if w := call(NewHandler(Session{}, transport), "HEAD", getOpenPath, ""); w.Code != 405 || w.Header().Get("Allow") != "GET, POST" {
		t.Error("HEAD on open should be rejected even without a session")
	}
}

// changeWebWorkingDir 在测试结束后恢复原目录，兼容 Go 1.22。
func changeWebWorkingDir(t *testing.T, dir string) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(old); err != nil {
			t.Error(err)
		}
	})
}

// TestStaticAssets 核对对外提供的三个文件、浏览器和共享缓存策略及条件请求。
func TestStaticAssets(t *testing.T) {
	changeWebWorkingDir(t, "../..")
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{}, nil)
	if w := call(h, "GET", "/favicon.ico", ""); w.Code != 204 {
		t.Errorf("favicon: %d", w.Code)
	}
	for _, tc := range []struct{ path, content, contentType, policy string }{
		{"/", "手机号码", "text/html; charset=utf-8", "no-cache"},
		{"/assets/login.css?v=1", "box-sizing", "text/css; charset=utf-8", "public, max-age=604800"},
		{"/assets/login.js?v=19", `fetch("api/"`, "text/javascript; charset=utf-8", "public, max-age=604800"},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip, br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s: unexpected application compression", tc.path)
		}
		if tc.path != "/" && !strings.Contains(call(h, "GET", "/", "").Body.String(), `"`+strings.TrimPrefix(tc.path, "/")+`"`) {
			t.Errorf("missing versioned resource %s", tc.path)
		}
		if w.Code != 200 || !strings.Contains(w.Body.String(), tc.content) || w.Header().Get("Content-Security-Policy") == "" ||
			w.Header().Get("Content-Type") != tc.contentType || w.Header().Get("Cache-Control") != tc.policy || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s: unexpected static response %d, headers %v", tc.path, w.Code, w.Header())
		}
		for header, validator := range map[string]string{"If-Modified-Since": "Last-Modified", "If-None-Match": "ETag"} {
			r := httptest.NewRequest("GET", tc.path, nil)
			r.Header.Set(header, w.Header().Get(validator))
			conditional := httptest.NewRecorder()
			h.ServeHTTP(conditional, r)
			if conditional.Code != 304 || conditional.Body.Len() != 0 || conditional.Header().Get("Cache-Control") != tc.policy {
				t.Errorf("%s: %s returned %d", tc.path, header, conditional.Code)
			}
		}
	}
}

// TestStaticFilesOnDemand 验证缺少网页时 API 可用，静态文件按需读取且不开放整个目录。
func TestStaticFilesOnDemand(t *testing.T) {
	changeWebWorkingDir(t, t.TempDir())
	dir := "web"
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{}, nil)
	if w := call(h, "GET", "/", ""); w.Code != 404 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing page served or cached")
	}
	if w := call(h, "GET", "/api/status", ""); w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("status unavailable without static files")
	}
	// 同一秒内更新首页，浏览器同时发送上次的修改时间和可用的 ETag。
	index := filepath.Join(dir, "index.html")
	req := httptest.NewRequest("GET", "/", nil)
	for i, text := range []string{"first", "updated"} {
		if err := os.WriteFile(index, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(1700000000, int64(i)*int64(time.Millisecond))
		if err := os.Chtimes(index, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 || w.Body.String() != text {
			t.Fatalf("page was not read on demand: %d %q", w.Code, w.Body)
		}
		req.Header.Set("If-Modified-Since", w.Header().Get("Last-Modified"))
		if tag := w.Header().Get("ETag"); tag != "" {
			req.Header.Set("If-None-Match", tag)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("session.json", filepath.Join(dir, "login.js")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "login.css"), 0700); err != nil {
		t.Fatal(err)
	}
	// 旧开门和解锁入口必须返回 404，避免重定向到现有接口。
	for _, path := range []string{"/open", "/web/open", "/api/web/open", "/api/unlock"} {
		if w := call(h, "POST", path, input); w.Code != 404 || w.Header().Get("Location") != "" {
			t.Errorf("obsolete route %s returned %d", path, w.Code)
		}
	}
	for _, path := range []string{"/doors", "/private", "/api/private", "/index.html", "/session.json", "/assets/", "/assets/session.json", "/web/index.html", "/assets/login.js", "/assets/login.css"} {
		if w := call(h, "GET", path, ""); w.Code != 404 {
			t.Errorf("unexpected static path %s returned %d", path, w.Code)
		}
	}
}
