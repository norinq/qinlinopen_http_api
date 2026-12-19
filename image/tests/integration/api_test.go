package main

import (
	"crypto/md5"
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

// RoundTrip 模拟小区、门禁和开门接口，核对开门请求及签名，并记录列表和开门调用次数。
func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	q := r.URL.Query()
	if r.Method != "POST" || q.Get("sessionId") != "app:test+" || r.Header["openid"][0] != "device" || r.Header.Get("Authorization") != "" {
		f.t.Error("unexpected upstream request")
	}
	body := ""
	switch r.URL.Path {
	case "/api/app/user/v2/communityInfo":
		f.lists++
		body = `{"code":0,"data":[{"communityId":42,"name":"小区"}]}`
	case "/api/app/user/v2/queryUserDoorByCacheNew":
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

// handler 使用与模拟上游匹配的设备和会话创建门禁处理器。
func handler(f *fake) http.Handler {
	return NewHandler(Session{ID: "app:test+", DeviceID: "device"}, f)
}

// call 在进程内发起请求，返回完整的响应记录。
func call(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestOpen 验证输入校验、门禁归属和列表缓存，确保大整数编号能原样用于开门。
func TestOpen(t *testing.T) {
	f := &fake{t: t, response: `{"success":true,"data":"{\"openDoorState\":1}"}`}
	h := handler(f)
	if call(h, "PUT", "/api/open", "").Code != 405 {
		t.Fatal("invalid request accepted")
	}
	for _, body := range []string{
		input + input,
		input + " null",
		input + "[",
		input + strings.Repeat(" ", 4097-len(input)),
		`{"communityId":"99",` + input[1:],
		`{"DoorControlID":"other",` + input[1:],
		`{"doorControlId":null,` + input[1:],
	} {
		if w := call(h, "POST", "/api/open", body); w.Code != 400 || f.lists != 0 || f.opens != 0 {
			t.Fatalf("invalid door request %s: status=%d lists=%d opens=%d", body, w.Code, f.lists, f.opens)
		}
	}
	w := call(h, "GET", "/api/doors", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "南门") {
		t.Fatal(w.Body.String())
	}
	if call(h, "POST", "/api/open", strings.Replace(input, "42", "43", 1)).Code != 404 || f.opens != 0 {
		t.Fatal("unknown door accepted")
	}
	w = call(h, "POST", "/api/open", input+strings.Repeat(" ", 4096-len(input)))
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
	indexed := call(h, "GET", "/api/open?door=0", "")
	close(f.release)
	if <-done != 200 || second.Code != 409 || indexed.Code != 409 || f.opens != 1 {
		t.Fatal(second.Code, f.opens)
	}
}

// TestOpenByIndex 用逆序的上游数据核对下标以对外列表顺序为准。
func TestOpenByIndex(t *testing.T) {
	var opened []string
	lists := 0
	h := offline(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/app/user/v2/communityInfo":
			lists++
			return response(`[{"communityId":"42"}]`)
		case "/api/app/user/v2/queryUserDoorByCacheNew":
			return response(`[{"doorControlId":"8","name":"B"},{"doorControlId":"7","name":"A"}]`)
		case "/api/open/doorcontrol/v2/open":
			q := r.URL.Query()
			opened = append(opened, q.Get("communityId")+"/"+q.Get("doorControlId"))
			return response(`{"openDoorState":1}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			return response("null")
		}
	})
	if call(h, "HEAD", "/api/open?door=0", "").Code != 405 {
		t.Fatal("HEAD request accepted")
	}
	for _, query := range []string{"", "?door=", "?door=-1", "?door=1.5", "?door=0&door=1", "?door=0&x=1", "?door=18446744073709551616"} {
		if w := call(h, "GET", "/api/open"+query, ""); w.Code != 400 {
			t.Errorf("%s returned %d", query, w.Code)
		}
	}
	if call(h, "GET", "/api/open?door=0", input).Code != 400 || lists != 0 || len(opened) != 0 {
		t.Fatal("invalid request accepted or reached upstream")
	}
	for _, index := range []string{"0", "1"} {
		w := call(h, "GET", "/api/open?door="+index, "")
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"opened":true}` || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("door=%s: %d %s", index, w.Code, w.Body)
		}
	}
	if call(h, "GET", "/api/open?door=2", "").Code != 404 || lists != 1 || strings.Join(opened, ",") != "42/7,42/8" {
		t.Fatalf("lists=%d opened=%v", lists, opened)
	}
}
