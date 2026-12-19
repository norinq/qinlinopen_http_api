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

// RoundTrip 将请求交给测试用函数处理，使其可以直接用作 HTTP 传输层。
func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

// offline 为自定义上游响应创建带有固定测试会话的离线 API。
func offline(fn transportFunc) http.Handler {
	return qinlin.NewHandler(qinlin.Session{ID: "private-session", DeviceID: "private-device"}, "secret", fn)
}

// response 将给定的 JSON 片段放入业务成功响应的 data 字段。
func response(data string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0,"data":` + data + `}`))}, nil
}

// TestNoRetry 验证开门响应异常或会话失效时只发送一次指令，并检查失效后不再访问上游。
func TestNoRetry(t *testing.T) {
	for body, want := range map[string]string{
		`{"code":401,"msg":"app:test"}`:                                                 "session_expired",
		`{"code":500,"message":"登录已过期"}`:                                                "session_expired",
		`{"code":500,"message":"session ID expired"}`:                                   "session_expired",
		`{"code":500,"msg":"SessionId invalid"}`:                                        "session_expired",
		`{"code":500,"message":"登录时间已过期"}`:                                              "session_expired",
		`{"code":500,"message":"请重新登录"}`:                                                "session_expired",
		`{"code":401,"message":"登录态即将过期，请重新登录"}`:                                        "session_expired",
		`{"code":0,"message":"登录态即将过期","msg":"会话已失效"}`:                                  "session_expired",
		`{"code":500,"message":"登录态已过期"}`:                                               "session_expired",
		`{"code":0,"message":"登录令牌已失效","data":{"openDoorState":1}}`:                     "session_expired",
		`{"code":0,"msg":"登录授权已过期","data":{"openDoorState":1}}`:                         "session_expired",
		`{"success":true,"message":"session token expired","data":{"openDoorState":1}}`: "session_expired",
		`{"code":500,"msg":"SessionToken is invalid"}`:                                  "session_expired",
		`{"success":true,"code":401,"data":{"openDoorState":1}}`:                        "session_expired",
		`{"success":true,"message":"error","msg":"会话已失效","data":{"openDoorState":1}}`:   "session_expired",

		`{"success":true,"code":500,"data":{"openDoorState":1}}`:        "open_unconfirmed",
		`{"success":false,"code":200,"data":{"openDoorState":1}}`:       "open_unconfirmed",
		`{"code":0,"data":{"openDoorState":0}}`:                         "open_unconfirmed",
		`{"code":0,"data":{"openDoorState":true}}`:                      "open_unconfirmed",
		`{"code":500,"code":0,"data":{"openDoorState":1}}`:              "open_unconfirmed",
		`{"code":0,"data":{"openDoorState":0,"openDoorState":1}}`:       "open_unconfirmed",
		`{"code":0,"data":"{\"openDoorState\":0,\"openDoorState\":1}"}`: "open_unconfirmed",
		"broken": "open_unconfirmed",
	} {
		f := &fake{t: t, response: body}
		h := handler(f)
		w := call(h, "POST", "/open", input)
		if w.Code != 502 || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "app:test") || f.opens != 1 {
			t.Errorf("upstream %s: status=%d body=%s opens=%d", body, w.Code, w.Body, f.opens)
			continue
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

// TestInvalidListNotCached 验证损坏的小区或门禁列表不会进入缓存，后续成功获取的空列表可以复用。
func TestInvalidListNotCached(t *testing.T) {
	for _, data := range []string{
		`"[broken"`, `null`, `{}`, `{"rows":"[broken"}`, `{"rows":[{"name":"unknown"}]}`, `[{"communityId":1},{}]`,
		`{"rows":[{"communityId":"42"}],"other":"[{\"communityId\":2,\"communityId\":3}]"}`,
	} {
		var calls atomic.Int32
		// 依次返回损坏的小区列表、含损坏门禁的有效小区以及可缓存的空门禁列表。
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
		for i, want := range []int{502, 502, 200, 200} {
			w := call(h, "GET", "/doors", "")
			if i == 0 && calls.Load() != 1 {
				t.Fatalf("requested doors for invalid communities: %s", data)
			}
			if w.Code != want || (want == 200 && strings.TrimSpace(w.Body.String()) != `{"doors":[]}`) {
				t.Fatal(data, w.Code, w.Body.String())
			}
		}
		if calls.Load() != 4 {
			t.Fatal(calls.Load())
		}
	}
}

// TestLogRedaction 检查请求日志保留排查所需的字段，同时排除令牌、查询参数和未知路径原文。
func TestLogRedaction(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	// 返回无效的列表数据，触发可预测的上游错误日志。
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

// TestAmbiguousDoorRequest 验证重复、大小写不符或为 null 的门禁字段会在访问上游前被拒绝。
func TestAmbiguousDoorRequest(t *testing.T) {
	for _, prefix := range []string{`"communityId":"99",`, `"DoorControlID":"other",`, `"doorControlId":null,`} {
		f := &fake{t: t}
		if w := call(handler(f), "POST", "/open", "{"+prefix+input[1:]); w.Code != 400 || f.lists != 0 || f.opens != 0 {
			t.Errorf("ambiguous request reached backend: %d", w.Code)
		}
	}
}

// TestExpiryWarnings 验证会话临期提醒和明确未过期的提示不会使有效会话失效。
func TestExpiryWarnings(t *testing.T) {
	for _, msg := range []string{
		"会话即将过期", "登录态即将过期", "登录状态未过期", "session is not expired",
		"登录态即将过期，请重新登录", "会话即将过期，请及时重新登录", "登录凭证即将到期，请重新登录", "session ID is not expired",
		"登录令牌即将失效，请重新登录", "登录授权未过期", "session token has not expired", "session token will expire soon",
	} {
		f := &fake{t: t, response: `{"code":0,"message":"` + msg + `","data":{"openDoorState":1}}`}
		h := handler(f)
		if w := call(h, "POST", "/open", input); w.Code != 200 || call(h, "GET", "/doors", "").Code != 200 {
			t.Errorf("valid session rejected for %q", msg)
		}
	}
}

// doorListHandler 用固定小区和指定门禁数据构造测试接口，供列表校验和缓存测试复用。
func doorListHandler(data string, calls *atomic.Int32) http.Handler {
	// 分别响应小区查询和门禁查询，并计数以判断下一次请求是否命中缓存。
	return offline(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if strings.HasSuffix(r.URL.Path, "/communityInfo") {
			return response(`[{"communityId":"42"}]`)
		}
		return response(data)
	})
}

// TestDoorListIntegrity 验证小区归属冲突、无效记录或损坏的嵌套分组会使整次刷新失败且不写缓存。
func TestDoorListIntegrity(t *testing.T) {
	for _, data := range []string{
		`{"groups":[{"doorControlId":"1"},{}]}`,
		`{"groups":[{"communityId":"43","rows":[{"doorControlId":"5"}]}]}`,
		`{"communityId":43,"groups":[{"communityId":42,"rows":[{"doorControlId":"5","communityId":42}]}]}`,
		`{"groups":"[{\"communityId\":null,\"rows\":[{\"doorControlId\":\"5\"}]}]"}`,
		`{"rows":[{"doorControlId":"1"}],"groups":"[broken"}`,
		`{"rows":[{"doorControlId":"1"}],"groups":"[{\"doorControlId\":2,\"doorControlId\":3}]"}`,
		`{"rows":[{"doorControlId":"1"}],"other":"{\"rows\":["}`,
		`{"rows":[[],[{"doorControlId":"5"},{}]]}`,
		`{"rows":[[],null]}`,
		`{"metadata":[]}`,
		`{"rows":[{"doorControlId":"1","communityId":"43"}]}`,
		`{"rows":[{"doorControlId":"1","communityId":{"id":"43"}}]}`,
		`{"rows":[{"doorControlId":"1","communityId":null}]}`,
		`{"rows":[{"doorControlId":"1","communityId":""}]}`,
		`{"rows":[{"doorControlId":"1"},{"doorControlId":null,"rows":[]}]}`,
	} {
		var calls atomic.Int32
		h := doorListHandler(data, &calls)
		for range 2 {
			if w := call(h, "GET", "/doors", ""); w.Code != 502 {
				t.Errorf("accepted invalid list %s", data)
			}
		}
		if calls.Load() != 4 {
			t.Errorf("invalid list cached: %s", data)
		}
	}
}

// TestNestedDoorGroups 检查嵌套空分组和字符串形式的门禁列表能正确解析并缓存。
func TestNestedDoorGroups(t *testing.T) {
	for data, want := range map[string]int{
		`{"rows":[[],[{"doorControlId":"5"}]]}`:                                   1,
		`{"rows":[[]]}`:                                                           0,
		`{"groups":[{"doors":[{"doorControlId":"5"}]},{"doors":[]}]}`:             1,
		`{"groups":[[],{"communityId":42,"rows":"[{\"doorControlId\":\"5\"}]"}]}`: 1,
		`{"rows":[{"doorControlId":"1","doorName":"[南门]"}],"groups":"[{\"communityId\":\"42\",\"doorControlId\":2}]","note":null}`: 2,
	} {
		var calls atomic.Int32
		h := doorListHandler(data, &calls)
		for range 2 {
			w := call(h, "GET", "/doors", "")
			if w.Code != 200 || strings.Count(w.Body.String(), `"communityId":"42"`) != want {
				t.Errorf("nested groups %s: %d %s", data, w.Code, w.Body)
			}
		}
		if calls.Load() != 2 {
			t.Errorf("valid list not cached: %s", data)
		}
	}
}
