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

const getOpenPath = "/api/open?communityId=42&doorControlId=9007199254740993"
const input = `{"communityId":"42","doorControlId":"9007199254740993"}`

type fake struct {
	t                *testing.T
	deviceID         string
	response         string
	lists, opens     int
	started, release chan struct{}
}

// RoundTrip 模拟小区、门禁和开门接口，核对开门请求及签名，并记录列表和开门调用次数。
func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	q := r.URL.Query()
	deviceID := f.deviceID
	if deviceID == "" {
		deviceID = "device"
	}
	if r.Method != "POST" || q.Get("sessionId") != "app:test+" || len(r.Header["openid"]) != 1 || r.Header["openid"][0] != deviceID || r.Header.Get("Authorization") != "" {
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
	f := &fake{t: t, response: `{"success":true,"data":"{\"openDoorState\":1,\"communityId\":\"42\",\"doorControlId\":9007199254740993}"}`}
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
	get := call(h, "GET", getOpenPath, "")
	close(f.release)
	if <-done != 200 || second.Code != 409 || get.Code != 409 || f.opens != 1 {
		t.Fatalf("concurrent POST=%d GET=%d opens=%d", second.Code, get.Code, f.opens)
	}
}

// TestOpenByID 验证 GET 用原始编号匹配门禁，参数和列表顺序不影响目标。
func TestOpenByID(t *testing.T) {
	var opened []string
	lists := 0
	h := offline(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/app/user/v2/communityInfo":
			lists++
			return response(`[{"communityId":"42"},{"communityId":"44"}]`)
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
	const target = "/api/open?communityId=42&doorControlId=7"
	if call(h, "HEAD", target, "").Code != 405 {
		t.Fatal("HEAD request accepted")
	}
	for _, query := range []string{
		"", "door=0", "communityId=42", "doorControlId=7",
		"communityId=&doorControlId=7", "communityId=42&doorControlId=%20",
		"communityId=42&doorControlId=%zz", "communityId=42&doorControlId=7&door=0",
		"communityId=42&communityId=42&doorControlId=7", "communityId=42&doorControlId=7&doorControlId=8",
		"communityId=42&doorControlId=7&x=1", "communityId=42&doorControlId=7&%",
	} {
		if w := call(h, "GET", "/api/open?"+query, ""); w.Code != 400 {
			t.Errorf("%s returned %d", query, w.Code)
		}
	}
	if call(h, "GET", target, input).Code != 400 || lists != 0 || len(opened) != 0 {
		t.Fatal("invalid request accepted or reached upstream")
	}
	for _, path := range []string{"/api/open?doorControlId=8&communityId=42", target, "/api/open?communityId=44&doorControlId=%37"} {
		w := call(h, "GET", path, "")
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"opened":true}` || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	for _, query := range []string{"communityId=43&doorControlId=7", "communityId=42&doorControlId=0", "communityId=42&doorControlId=07"} {
		if w := call(h, "GET", "/api/open?"+query, ""); w.Code != 404 {
			t.Errorf("%s returned %d", query, w.Code)
		}
	}
	if lists != 1 || strings.Join(opened, ",") != "42/8,42/7,44/7" {
		t.Fatalf("lists=%d opened=%v", lists, opened)
	}
}
