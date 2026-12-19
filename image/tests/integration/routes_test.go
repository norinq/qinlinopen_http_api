package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestAPIRoutes 验证旧入口不会重定向或发出指令，新门禁接口仍共享同一会话和列表缓存。
func TestAPIRoutes(t *testing.T) {
	f := &fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}
	s := Session{ID: "app:test+", DeviceID: "device"}
	// 为两项门禁接口使用相同的测试令牌。
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), s, func(string) string { return "secret" }, f)
	paths := []string{"/doors", "/open"}
	for _, name := range []string{"status", "doors", "open", "sms", "login", "unlock", "logout"} {
		paths = append(paths, "/web/"+name, "/api/web/"+name)
	}
	for _, path := range paths {
		method := "POST"
		if strings.HasSuffix(path, "/doors") || strings.HasSuffix(path, "/status") {
			method = "GET"
		}
		w := call(h, method, path, input)
		if w.Code != 404 || w.Header().Get("Location") != "" {
			t.Errorf("old route %s %s returned %d", method, path, w.Code)
		}
	}
	if f.lists != 0 || f.opens != 0 {
		t.Fatal("old route reached upstream")
	}
	ctx := context.Background()
	unlock := webRequest(h, ctx, "unlock", `{"token":"secret"}`, nil, "")
	cookie, view := unlock.Result().Cookies()[0], unlock.Header().Get("X-Qinlin-View")
	list := call(h, "GET", "/api/doors", "")
	page := webRequest(h, ctx, "doors", "", cookie, view)
	open := call(h, "POST", "/api/open", input)
	click := webRequest(h, ctx, "open", input, cookie, view)
	if list.Body.String() != page.Body.String() || open.Body.String() != click.Body.String() {
		t.Fatal("browser and Bearer responses differ")
	}
	for _, w := range []*httptest.ResponseRecorder{list, page, open, click} {
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("door API returned %d, headers %v", w.Code, w.Header())
		}
	}
	if f.lists != 1 || f.opens != 2 {
		t.Fatalf("unexpected requests: lists=%d opens=%d", f.lists, f.opens)
	}
}

// TestDoorAuthConflicts 确保共享门禁接口不会忽略混用的凭据或重复请求头中的冲突值。
func TestDoorAuthConflicts(t *testing.T) {
	f := &fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}
	s := Session{ID: "app:test+", DeviceID: "device"}
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), s, func(string) string { return "secret" }, f)
	unlock := webRequest(h, context.Background(), "unlock", `{"token":"secret"}`, nil, "")
	cookie, view := unlock.Result().Cookies()[0], unlock.Header().Get("X-Qinlin-View")
	for _, tc := range []struct {
		name   string
		cookie bool
		header http.Header
		want   int
	}{
		{"缺少网页标记", true, http.Header{"X-Qinlin-View": {view}, "Sec-Fetch-Site": {"same-origin"}}, 401},
		{"跨站请求", true, http.Header{"X-Qinlin-Web": {"1"}, "X-Qinlin-View": {view}, "Sec-Fetch-Site": {"cross-site"}}, 403},
		{"网页与令牌", true, http.Header{"X-Qinlin-Web": {"1"}, "X-Qinlin-View": {view}, "Authorization": {"Bearer secret"}}, 401},
		{"缺少视图", true, http.Header{"X-Qinlin-Web": {"1"}, "Sec-Fetch-Site": {"same-origin"}}, 409},
		{"令牌与网页 Cookie", true, http.Header{"Authorization": {"Bearer secret"}}, 401},
		{"令牌与旧视图", false, http.Header{"Authorization": {"Bearer secret"}, "X-Qinlin-View": {"old"}}, 401},
		{"重复令牌", false, http.Header{"Authorization": {"Bearer secret", "Bearer other"}}, 401},
		{"网页与重复令牌", true, http.Header{"X-Qinlin-Web": {"1"}, "X-Qinlin-View": {view}, "Authorization": {"", "Bearer secret"}}, 401},
		{"重复网页标记", true, http.Header{"X-Qinlin-Web": {"1", "0"}, "X-Qinlin-View": {view}}, 403},
		{"重复来源", true, http.Header{"X-Qinlin-Web": {"1"}, "X-Qinlin-View": {view}, "Sec-Fetch-Site": {"same-origin", "cross-site"}}, 403},
		{"重复视图", true, http.Header{"X-Qinlin-Web": {"1"}, "X-Qinlin-View": {view, "old"}}, 409},
	} {
		r := httptest.NewRequest("POST", "/api/open", strings.NewReader(input))
		r.Header = tc.header
		if tc.cookie {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: got %d, want %d", tc.name, w.Code, tc.want)
		}
	}
	if f.lists != 0 || f.opens != 0 {
		t.Errorf("ambiguous requests reached upstream: lists=%d opens=%d", f.lists, f.opens)
	}
}

// TestStaticAssets 核对对外提供的三个文件、浏览器和共享缓存策略及条件请求。
func TestStaticAssets(t *testing.T) {
	t.Setenv("QINLIN_WEB_DIR", "../../src/web")
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{}, nil, nil)
	if w := call(h, "GET", "/favicon.ico", ""); w.Code != 204 {
		t.Errorf("favicon: %d", w.Code)
	}
	for _, tc := range []struct{ path, content, policy string }{
		{"/", "手机号码", "no-cache"},
		{"/assets/login.css?v=1", "box-sizing", "public, max-age=604800"},
		{"/assets/login.js?v=12", `fetch("/api/"`, "public, max-age=604800"},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip, br")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s: unexpected application compression", tc.path)
		}
		if tc.path != "/" && !strings.Contains(call(h, "GET", "/", "").Body.String(), tc.path+`"`) {
			t.Errorf("missing versioned resource %s", tc.path)
		}
		if w.Code != 200 || !strings.Contains(w.Body.String(), tc.content) || w.Header().Get("Content-Security-Policy") == "" ||
			w.Header().Get("Cache-Control") != tc.policy || w.Header().Get("Set-Cookie") != "" {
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
	dir := t.TempDir()
	t.Setenv("QINLIN_WEB_DIR", dir)
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{}, nil, nil)
	if w := call(h, "GET", "/", ""); w.Code != 404 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing page served or cached")
	}
	if w := webRequest(h, context.Background(), "status", "", nil, ""); w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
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
	for _, path := range []string{"/private", "/api/private", "/index.html", "/session.json", "/assets/", "/assets/session.json", "/web/index.html", "/assets/login.js", "/assets/login.css"} {
		if w := call(h, "GET", path, ""); w.Code != 404 {
			t.Errorf("unexpected static path %s returned %d", path, w.Code)
		}
	}
}
