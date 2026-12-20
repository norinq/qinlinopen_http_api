package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

type recordedExchange struct {
	Request struct {
		Method, Path    string
		Headers, Fields map[string]string
		Query           url.Values
	}
	Response struct {
		Status      int
		ContentType string
		Body        json.RawMessage
	}
}

// replayDoors 按顺序回放列表和可选的开门通信，禁止访问网络或额外重试。
func replayDoors(t *testing.T, withOpen bool) http.Handler {
	t.Helper()
	for _, key := range []string{"QINLIN_CHANNEL", "QINLIN_VENDOR", "QINLIN_VERSION", "QINLIN_VERSION_CODE"} {
		t.Setenv(key, "")
	}
	raw, err := os.ReadFile("testdata/doors.json")
	if err != nil {
		t.Fatal(err)
	}
	var exchanges []recordedExchange
	if err := json.Unmarshal(raw, &exchanges); err != nil || len(exchanges) != 2 {
		t.Fatalf("invalid door capture: %v", err)
	}
	if withOpen {
		raw, err := os.ReadFile("testdata/open.json")
		if err != nil {
			t.Fatal(err)
		}
		var open recordedExchange
		if err := json.Unmarshal(raw, &open); err != nil {
			t.Fatal(err)
		}
		exchanges = append(exchanges, open)
	}
	var calls atomic.Int32
	t.Cleanup(func() {
		if got := int(calls.Load()); got != len(exchanges) {
			t.Errorf("upstream calls = %d, want %d", got, len(exchanges))
		}
	})
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		i := int(calls.Add(1)) - 1
		if i >= len(exchanges) {
			return nil, fmt.Errorf("unexpected upstream request")
		}
		req, res := exchanges[i].Request, exchanges[i].Response
		query := r.URL.Query()
		if req.Path == "/api/open/doorcontrol/v2/open" {
			if r.ContentLength != 0 || (r.Body != nil && r.Body != http.NoBody) {
				t.Error("open request must have an empty body")
			}
			for key, pattern := range map[string]string{"timestamp": "^[0-9]{13}$", "nonce": "^[0-9]{5}$", "sign": "^[0-9A-F]{32}$"} {
				if ok, _ := regexp.MatchString(pattern, query.Get(key)); !ok || len(query[key]) != 1 {
					t.Errorf("invalid open parameter %s", key)
				}
				query.Set(key, "<"+key+">")
			}
		} else if err := checkRecordedFields(r, req.Fields); err != nil {
			t.Errorf("request %d: %v", i, err)
		}
		if r.Method != req.Method || r.URL.Scheme != "https" || r.URL.Host != "mobileapi3.qinlinkeji.com" ||
			r.URL.Path != req.Path || query.Encode() != req.Query.Encode() {
			t.Errorf("request %d: unexpected method, endpoint or query", i)
		}
		for name, want := range req.Headers {
			values := r.Header[name]
			if len(values) != 1 || strings.SplitN(values[0], "; boundary=", 2)[0] != want {
				t.Errorf("request %d: unexpected %s", i, name)
			}
		}
		return &http.Response{StatusCode: res.Status, Header: http.Header{"Content-Type": {res.ContentType}}, Body: io.NopCloser(bytes.NewReader(res.Body))}, nil
	})
	return NewHandler(Session{ID: "offline-session", DeviceID: "offline-device"}, transport)
}

// TestRecordedDoors 核对门禁列表的归属、顺序和重复查询的缓存命中。
func TestRecordedDoors(t *testing.T) {
	h := replayDoors(t, false)
	want := []Door{{"42", "8", "示例小区", "A门"}, {"42", "7", "示例小区", "B门"}}
	for i := 0; i < 2; i++ {
		w := call(h, "GET", "/api/doors", "")
		var result struct{ Doors []Door }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || !slices.Equal(result.Doors, want) {
			t.Fatalf("list %d: status=%d doors=%v", i, w.Code, result.Doors)
		}
	}
}

// TestRecordedOpen 直接 GET 时按需加载列表，POST 按实测顺序先查门再从缓存选择门禁。
func TestRecordedOpen(t *testing.T) {
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/open?communityId=42&doorControlId=8", ""},
		{"POST", "/api/open", `{"communityId":"42","doorControlId":"8"}`},
	} {
		t.Run(tc.method, func(t *testing.T) {
			h := replayDoors(t, true)
			if tc.method == "POST" {
				if w := call(h, "GET", "/api/doors", ""); w.Code != 200 {
					t.Fatalf("list before open: %d %s", w.Code, w.Body)
				}
			}
			w := call(h, tc.method, tc.path, tc.body)
			if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"opened":true}` {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

// checkRecordedFields 先检查动态字段的格式，再与脱敏记录比较，保留 JSON 数字和表单字符串的区别。
func checkRecordedFields(r *http.Request, want map[string]string) error {
	defer r.Body.Close()
	fields := map[string]string{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(4096); err != nil {
			return err
		}
		for key, values := range r.PostForm {
			if len(values) != 1 {
				return fmt.Errorf("duplicate field %s", key)
			}
			fields[key] = values[0]
		}
		if ok, _ := regexp.MatchString("^[0-9]{13}$", fields["timestamp"]); !ok {
			return fmt.Errorf("invalid form timestamp")
		}
		fields["timestamp"] = "<milliseconds-string>"
	} else {
		var body map[string]any
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil {
			return err
		}
		for key, value := range body {
			if key == "timestamp" {
				n, ok := value.(json.Number)
				if !ok || len(n.String()) != 13 {
					return fmt.Errorf("invalid JSON timestamp")
				}
				if _, err := n.Int64(); err != nil {
					return err
				}
				fields[key] = "<milliseconds>"
				continue
			}
			v, ok := value.(string)
			if !ok {
				return fmt.Errorf("non-string field %s", key)
			}
			fields[key] = v
		}
	}
	for key, pattern := range map[string]string{"nonce": "^[0-9]{5}$", "sign": "^[0-9A-F]{32}$"} {
		if ok, _ := regexp.MatchString(pattern, fields[key]); !ok {
			return fmt.Errorf("invalid %s", key)
		}
		fields[key] = "<" + key + ">"
	}
	if !maps.Equal(fields, want) {
		return fmt.Errorf("request fields differ from capture")
	}
	return nil
}
