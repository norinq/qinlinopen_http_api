package integration

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"qinlinopen_http_api/internal/qinlin"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func offline(fn transportFunc) http.Handler {
	return qinlin.NewHandler(qinlin.Session{ID: "private-session", DeviceID: "private-device"}, "secret", fn)
}

func response(data string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0,"data":` + data + `}`))}, nil
}

func TestConflictingStatus(t *testing.T) {
	for body, want := range map[string]string{
		`{"success":true,"code":401,"data":{"openDoorState":1}}`:                      "session_expired",
		`{"success":true,"code":500,"data":{"openDoorState":1}}`:                      "open_unconfirmed",
		`{"success":false,"code":200,"data":{"openDoorState":1}}`:                     "open_unconfirmed",
		`{"success":true,"message":"error","msg":"会话已失效","data":{"openDoorState":1}}`: "session_expired",
	} {
		f := &fake{t: t, response: body}
		h := handler(f)
		w := call(h, "POST", "/open", input)
		if w.Code != 502 || !strings.Contains(w.Body.String(), want) || f.opens != 1 {
			t.Fatal(body, w.Code, w.Body.String())
		}
		if want == "session_expired" {
			for method, path := range map[string]string{"GET": "/doors", "POST": "/open"} {
				w = call(h, method, path, input)
				if w.Code != 502 || !strings.Contains(w.Body.String(), want) || f.lists != 1 || f.opens != 1 {
					t.Fatal(w.Code, w.Body.String())
				}
			}
		}
	}
}

func TestInvalidListNotCached(t *testing.T) {
	for _, data := range []string{`"[broken"`, `null`, `{}`, `{"rows":"[broken"}`, `{"rows":[{"name":"unknown"}]}`, `[{"communityId":1},{}]`} {
		var calls atomic.Int32
		h := offline(func(r *http.Request) (*http.Response, error) {
			switch calls.Add(1) {
			case 1:
				return response(data)
			case 2:
				return response(`[{"communityId":"42"}]`)
			case 3:
				return response(`{"rows":"[broken"}`)
			default:
				return response(`{"rows":"[]"}`)
			}
		})
		for _, want := range []int{502, 502, 200, 200} {
			w := call(h, "GET", "/doors", "")
			if w.Code != want || (want == 200 && strings.TrimSpace(w.Body.String()) != `{"doors":[]}`) {
				t.Fatal(data, w.Code, w.Body.String())
			}
		}
		if calls.Load() != 4 {
			t.Fatal(calls.Load())
		}
	}
}

func TestLogRedaction(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	h := offline(func(r *http.Request) (*http.Response, error) { return response(`null`) })
	call(h, "GET", "/doors?token=private-query", "")
	call(h, "GET", "/private-path", "")
	for _, s := range []string{"private", "secret", "sessionId", "sign="} {
		if strings.Contains(buf.String(), s) {
			t.Fatal("sensitive log field", s)
		}
	}
	for _, s := range []string{"GET", "path=/doors", "status=502", "duration=", "cache=miss", "error=upstream_error"} {
		if !strings.Contains(buf.String(), s) {
			t.Fatal("missing log field", s)
		}
	}
}
