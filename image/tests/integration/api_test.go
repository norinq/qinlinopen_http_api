package main

import (
	"crypto/md5"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const input = `{"communityId":"42","doorControlId":"9007199254740993"}`

type fake struct {
	t                *testing.T
	response         string
	lists, opens     int
	started, release chan struct{}
}

// RoundTrip 模拟小区、门禁和开门接口，核对请求格式及签名，并记录列表和开门调用次数。
func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	q := r.URL.Query()
	if r.Method != "POST" || q.Get("sessionId") != "app:test+" || r.Header["openid"][0] != "device" || r.Header.Get("Authorization") != "" {
		f.t.Error("unexpected upstream request")
	}
	body := ""
	switch r.URL.Path {
	case "/api/app/user/v2/communityInfo":
		var fields map[string]any
		if json.NewDecoder(r.Body).Decode(&fields) != nil || fields["method"] != "communityInfo" || fields["sign"] == nil {
			f.t.Error("bad community request")
		}
		f.lists++
		body = `{"code":0,"data":[{"communityId":42,"name":"小区"}]}`
	case "/api/app/user/v2/queryUserDoorByCacheNew":
		if r.ParseMultipartForm(4096) != nil || r.FormValue("communityId") != "42" || r.FormValue("sign") == "" {
			f.t.Error("bad multipart")
		}
		body = `{"code":200,"data":{"rows":"[{\"doorControlId\":9007199254740993,\"name\":\"南门\"}]"}}`
	case "/api/open/doorcontrol/v2/open":
		f.opens++
		plain := fmt.Sprintf("appChannel=1&communityId=42&doorControlId=9007199254740993&nonce=%s&timestamp=%s&token=app:test%%2B&version=%s&key=qiAnlPinP", q.Get("nonce"), q.Get("timestamp"), q.Get("version"))
		if q.Get("sign") != fmt.Sprintf("%X", md5.Sum([]byte(plain))) || q.Has("token") || len(q.Get("nonce")) != 5 || r.ContentLength != 0 || q.Get("doorControlId") != "9007199254740993" || q.Get("communityId") != "42" {
			f.t.Error("bad open request")
		}
		if f.started != nil {
			close(f.started)
			<-f.release
		}
		body = f.response
	default:
		f.t.Errorf("unexpected endpoint %s", r.URL.Path)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// handler 使用与模拟上游匹配的设备、会话和令牌创建门禁处理器。
func handler(f *fake) http.Handler {
	return NewHandler(Session{ID: "app:test+", DeviceID: "device"}, "secret", f)
}

// call 携带测试用 Bearer 令牌在进程内发起请求，返回完整的响应记录。
func call(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestOpen 验证鉴权、输入校验、门禁归属和列表缓存，确保大整数编号能原样用于开门。
func TestOpen(t *testing.T) {
	f := &fake{t: t, response: `{"success":true,"data":"{\"openDoorState\":1}"}`}
	h := handler(f)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/open", strings.NewReader(input)))
	if w.Code != 401 || call(h, "GET", "/api/open", "").Code != 405 {
		t.Fatal("invalid request accepted")
	}
	for _, body := range []string{
		input + input,
		`{"communityId":"99",` + input[1:],
		`{"DoorControlID":"other",` + input[1:],
		`{"doorControlId":null,` + input[1:],
	} {
		if w := call(h, "POST", "/api/open", body); w.Code != 400 || f.lists != 0 || f.opens != 0 {
			t.Fatalf("invalid door request %s: status=%d lists=%d opens=%d", body, w.Code, f.lists, f.opens)
		}
	}
	w = call(h, "GET", "/api/doors", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "南门") {
		t.Fatal(w.Body.String())
	}
	if call(h, "POST", "/api/open", strings.Replace(input, "42", "43", 1)).Code != 404 || f.opens != 0 {
		t.Fatal("unknown door accepted")
	}
	w = call(h, "POST", "/api/open", input)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"opened":true}` || f.opens != 1 || f.lists != 1 {
		t.Fatal(w.Body.String(), f)
	}
}

// TestConcurrentOpen 验证开门请求尚未完成时，第二个请求返回 409 且不会再次调用上游。
func TestConcurrentOpen(t *testing.T) {
	f := &fake{t: t, started: make(chan struct{}), release: make(chan struct{}), response: `{"code":0,"data":{"openDoorState":1}}`}
	h := handler(f)
	done := make(chan int, 1)
	// 让第一条指令停在模拟上游，直到并发请求得到响应。
	go func() { done <- call(h, "POST", "/api/open", input).Code }()
	select {
	case <-f.started:
	case code := <-done:
		t.Fatalf("first call returned %d", code)
	}
	second := call(h, "POST", "/api/open", input)
	close(f.release)
	if <-done != 200 || second.Code != 409 || f.opens != 1 {
		t.Fatal(second.Code, f.opens)
	}
}
