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

// TestDoorBrowserChecks 核对列表和 POST 的网页校验，GET 开门不按浏览器标记拦截。
func TestDoorBrowserChecks(t *testing.T) {
	f := &fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}
	s := Session{ID: "app:test+", DeviceID: "device"}
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), s, f)
	state := webRequest(h, context.Background(), "status", "", nil, "")
	cookie, view := state.Result().Cookies()[0], state.Header().Get("X-Qinlin-View")
	cases := []struct {
		name   string
		cookie bool
		header http.Header
		want   int
	}{
		{"缺少网页标记", true, http.Header{"X-Qinlin-View": {view}}, 403},
		{"跨站请求", true, http.Header{"X-Qinlin-Web": {"1"}, "X-Qinlin-View": {view}, "Sec-Fetch-Site": {"cross-site"}}, 403},
		{"缺少视图", true, http.Header{"X-Qinlin-Web": {"1"}, "Sec-Fetch-Site": {"same-origin"}}, 409},
		{"跨站加载", false, http.Header{"Sec-Fetch-Site": {"cross-site"}}, 403},
		{"跨站来源", false, http.Header{"Origin": {"https://other.example"}}, 403},
		{"未标记的脚本加载", false, http.Header{"Sec-Fetch-Dest": {"empty"}}, 403},
		{"只有资源类型", false, http.Header{"Sec-Fetch-Dest": {"image"}}, 403},
		{"重复站点", false, http.Header{"Sec-Fetch-Site": {"none", "cross-site"}}, 403},
		{"重复资源类型", false, http.Header{"Sec-Fetch-Dest": {"document", "image"}}, 403},
		{"外部链接", false, http.Header{"Referer": {"https://other.example/"}}, 403},
		{"重复网页标记", true, http.Header{"X-Qinlin-Web": {"1", "0"}, "X-Qinlin-View": {view}}, 403},
		{"重复来源", true, http.Header{"X-Qinlin-Web": {"1"}, "X-Qinlin-View": {view}, "Sec-Fetch-Site": {"same-origin", "cross-site"}}, 403},
		{"重复视图", true, http.Header{"X-Qinlin-Web": {"1"}, "X-Qinlin-View": {view, "old"}}, 409},
		{"只有 Cookie", true, http.Header{}, 403},
		{"只有短信 Cookie", false, http.Header{"Cookie": {smsCookie + "=pending"}}, 403},
		{"升级前的网页 Cookie", false, http.Header{"Cookie": {"qinlin_web=old"}}, 403},
		{"预取", false, http.Header{"Sec-Purpose": {"prefetch"}}, 403},
		{"只有导航标记", false, http.Header{"Sec-Fetch-User": {"?1"}}, 403},
		{"只有导航模式", false, http.Header{"Sec-Fetch-Mode": {"navigate"}}, 403},
		{"同源导航", false, http.Header{"Sec-Fetch-Site": {"same-origin"}, "Sec-Fetch-Dest": {"document"}}, 403},
		{"带网页凭据的预取", true, http.Header{"X-Qinlin-Web": {"1"}, "X-Qinlin-View": {view}, "Sec-Purpose": {"prefetch"}, "Sec-Fetch-Dest": {"empty"}}, 403},
		{"网页预取", true, http.Header{"X-Qinlin-Web": {"1"}, "X-Qinlin-View": {view}, "Purpose": {"prefetch"}}, 403},
		{"地址栏导航", true, http.Header{"Sec-Fetch-User": {"?1"}, "Sec-Fetch-Site": {"none"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}}, 403},
	}
	// 先验证拒绝的请求，避免已有缓存掩盖意外的上游查询。
	for _, tc := range cases {
		for _, req := range []*http.Request{
			httptest.NewRequest("POST", "/api/open", strings.NewReader(input)),
			httptest.NewRequest("GET", "/api/doors", nil),
		} {
			req.Header = tc.header.Clone()
			if tc.cookie {
				req.AddCookie(cookie)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want || rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s %s: status=%d want=%d", tc.name, req.URL, rec.Code, tc.want)
			}
		}
	}
	if w := call(NewHandler(Session{}, f), "GET", getOpenPath, ""); w.Code != 401 {
		t.Errorf("GET without server session: got %d", w.Code)
	}
	if f.lists != 0 || f.opens != 0 {
		t.Fatalf("rejected requests reached upstream: lists=%d opens=%d", f.lists, f.opens)
	}
	r := httptest.NewRequest("GET", "/api/doors", nil)
	r.AddCookie(&http.Cookie{Name: "proxy", Value: "example"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || f.lists != 1 || f.opens != 0 {
		t.Error("unrelated proxy cookie blocked direct access")
	}
	for _, tc := range cases {
		req := httptest.NewRequest("GET", getOpenPath, nil)
		req.Header = tc.header.Clone()
		if tc.cookie {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		before := f.opens
		h.ServeHTTP(rec, req)
		if rec.Code != 200 || f.opens != before+1 || f.lists != 1 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s GET: status=%d opens=%d lists=%d", tc.name, rec.Code, f.opens-before, f.lists)
		}
	}
	for _, dest := range [][]string{{"image"}, {"empty", "image"}} {
		req := httptest.NewRequest("GET", getOpenPath, nil)
		req.AddCookie(cookie)
		req.Header.Set("X-Qinlin-Web", "1")
		req.Header.Set("X-Qinlin-View", view)
		req.Header["Sec-Fetch-Dest"] = dest
		rec := httptest.NewRecorder()
		before := f.opens
		h.ServeHTTP(rec, req)
		if rec.Code != 200 || f.opens != before+1 {
			t.Errorf("web GET destination %v: status=%d opens=%d", dest, rec.Code, f.opens-before)
		}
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
		{"/assets/login.js?v=13", `fetch("api/"`, "text/javascript; charset=utf-8", "public, max-age=604800"},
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
