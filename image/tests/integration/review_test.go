package main

import (
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

// RoundTrip 将请求交给测试用函数处理，使其可以直接用作 HTTP 传输层。
func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

// offline 为自定义上游响应创建带有固定测试会话的离线 API。
func offline(fn transportFunc) http.Handler {
	return NewHandler(Session{ID: "private-session", DeviceID: "private-device"}, fn)
}

// response 将给定的 JSON 片段放入业务成功响应的 data 字段。
func response(data string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0,"data":` + data + `}`))}, nil
}

// TestNoRetry 验证开门响应异常或会话失效时只发送一次指令，并检查失效后不再访问上游。
func TestNoRetry(t *testing.T) {
	for body, want := range map[string]string{
		`{"code":500,"message":"账号需要重新登录"}`:                                             "session_expired",
		`{"code":500,"msg":"请您先重新登录后再操作。"}`:                                             "session_expired",
		`{"code":401,"msg":"已重新登录成功"}`:                                                  "session_expired",
		`{"code":0,"message":"无需重新登录","msg":"登录已失效"}`:                                   "session_expired",
		`{"code":0,"message":"已重新登录成功","msg":"请重新登陆后再试！"}`:                              "session_expired",
		`{"code":500,"msg":"您需要重新登录"}`:                                                  "session_expired",
		`{"code":500,"msg":"无需重新登录"}`:                                                   "open_unconfirmed",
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
		`{"code":0,"message":"会话已到期","data":{"openDoorState":1}}`:                       "session_expired",
		`{"code":0,"msg":"登录凭证已经到期","data":{"openDoorState":1}}`:                        "session_expired",
		`{"code":0,"msg":"user_session_expired","data":{"openDoorState":1}}`:            "session_expired",
		`{"code":0,"msg":"登录授权已过期","data":{"openDoorState":1}}`:                         "session_expired",
		`{"success":true,"message":"session token expired","data":{"openDoorState":1}}`: "session_expired",
		`{"code":500,"msg":"SessionToken is invalid"}`:                                  "session_expired",
		`{"code":0,"msg":"SESSION_id-has_EXPIRED!"}`:                                    "session_expired",
		`{"code":0,"msg":"Not Logged In"}`:                                              "session_expired",
		`{"code":0,"msg":"登陆\t状态 已经 超时"}`:                                               "session_expired",
		`{"code":0,"msg":"未登陆"}`:                                                        "session_expired",
		`{"code":0,"message":"将处理，过期请重新登陆"}`:                                            "session_expired",
		`{"code":0,"message":"快要一二三四五六七八九十甲乙丙到期","msg":"重新登录"}`:                         "session_expired",
		`{"success":true,"code":401,"data":{"openDoorState":1}}`:                        "session_expired",
		`{"success":true,"message":"error","msg":"会话已失效","data":{"openDoorState":1}}`:   "session_expired",

		`{"success":true,"code":500,"data":{"openDoorState":1}}`:                   "open_unconfirmed",
		`{"success":false,"code":200,"data":{"openDoorState":1}}`:                  "open_unconfirmed",
		`{"code":0,"data":{"openDoorState":1,"communityId":43}}`:                   "open_unconfirmed",
		`{"code":0,"data":{"openDoorState":1,"doorControlId":"9007199254740992"}}`: "open_unconfirmed",
		`{"code":0,"data":{"openDoorState":1,"communityId":null}}`:                 "open_unconfirmed",
		`{"code":0,"data":{"openDoorState":1,"doorControlId":false}}`:              "open_unconfirmed",
		`{"code":0,"data":{"openDoorState":0}}`:                                    "open_unconfirmed",
		`{"code":0,"data":{"openDoorState":true}}`:                                 "open_unconfirmed",
		`{"code":500,"code":0,"data":{"openDoorState":1}}`:                         "open_unconfirmed",
		`{"code":0,"data":{"openDoorState":0,"openDoorState":1}}`:                  "open_unconfirmed",
		`{"code":0,"data":"{\"openDoorState\":0,\"openDoorState\":1}"}`:            "open_unconfirmed",
		"broken": "open_unconfirmed",
	} {
		f := &fake{t: t, response: body}
		h := handler(f)
		w := call(h, "POST", "/api/open", input)
		if w.Code != 502 || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "app:test") || f.opens != 1 {
			t.Errorf("upstream %s: status=%d body=%s opens=%d", body, w.Code, w.Body, f.opens)
			continue
		}
		if want == "session_expired" {
			for _, req := range []struct{ method, path, body string }{
				{"GET", getOpenPath, ""},
				{"GET", "/api/doors", ""},
				{"POST", "/api/open", input},
			} {
				w = call(h, req.method, req.path, req.body)
				if w.Code != 502 || !strings.Contains(w.Body.String(), want) || f.lists != 1 || f.opens != 1 {
					t.Fatal(w.Code, w.Body.String())
				}
			}
		}
	}
}

// TestInvalidListNotCached 损坏的小区或门禁列表不能写入缓存，恢复后空列表只需查询一次。
func TestInvalidListNotCached(t *testing.T) {
	communities := []string{
		`"[broken"`, `null`, `{}`, `{"rows":"[broken"}`, `{"rows":[{"name":"unknown"}]}`, `[{"communityId":1},{}]`,
		`{"rows":[{"communityId":"42"}],"other":"[{\"communityId\":2,\"communityId\":3}]"}`,
	}
	doors := []string{
		`{"rows":"[broken"}`,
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
	}
	var lists, queries atomic.Int32
	h := offline(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/communityInfo") {
			if i := int(lists.Add(1)) - 1; i < len(communities) {
				return response(communities[i])
			}
			return response(`[{"communityId":"42"}]`)
		}
		if i := int(queries.Add(1)) - 1; i < len(doors) {
			return response(doors[i])
		}
		return response(`{"rows":"[]"}`)
	})
	for i, data := range append(communities, doors...) {
		w := call(h, "GET", "/api/doors", "")
		if w.Code != 502 || int(lists.Load()) != i+1 || int(queries.Load()) != max(0, i+1-len(communities)) {
			t.Fatalf("invalid or cached list: %s", data)
		}
	}
	for range 2 {
		w := call(h, "GET", "/api/doors", "")
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"doors":[]}` {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if int(lists.Load()) != len(communities)+len(doors)+1 || int(queries.Load()) != len(doors)+1 {
		t.Fatal("empty list not cached")
	}
}

// TestLogRedaction 检查请求日志保留排查所需的字段，同时排除登录凭据、查询参数和未知路径原文。
func TestLogRedaction(t *testing.T) {
	var buf strings.Builder
	defer log.SetOutput(log.Writer())
	log.SetOutput(&buf)
	hOK := offline(func(*http.Request) (*http.Response, error) { return response(`[]`) })
	call(hOK, "GET", "/api/doors", "")
	// 返回无效的列表数据，触发可预测的上游错误日志。
	h := offline(func(r *http.Request) (*http.Response, error) { return response(`null`) })
	call(h, "GET", "/api/doors?token=private-query", "")
	call(h, "GET", "/api/open?communityId=private-community&doorControlId=private-door", "")
	call(h, "POST", "/api/open", `{"doorControlId":"private-door"}`)
	call(h, "GET", "/private-path", "")
	web := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{}, transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
	}))
	call(web, "POST", "/api/login?private-query", strings.Replace(loginBody, "012345", "012345x", 1))
	call(web, "POST", "/api/login?private-query", loginBody)
	call(web, "POST", "/api/logout", "{}")
	// 登录和退出均可审计，设备只记录是否改变。
	auth := loginTransport{&fake{t: t, deviceID: "private-device"}}
	web = NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{DeviceID: auth.deviceID}, auth)
	call(web, "POST", "/api/login", loginBody)
	call(web, "POST", "/api/logout", "{}")
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, " status=200 ") && strings.Contains(line, " error=") {
			t.Fatal("unexpected error field in success log")
		}
	}
	for _, s := range []string{"private", "13000000000", "012345", "sessionId", "app:test+", auth.deviceID, "sign="} {
		if strings.Contains(buf.String(), s) {
			t.Fatal("sensitive log field")
		}
	}
	for _, s := range []string{"GET", "path=/api/doors status=200", "path=/api/open status=502", "duration=", "cache=miss", "error=upstream_error",
		"error=invalid_door", "path=/api/login status=200", "device_changed=true", "path=/api/logout status=200",
		"path=/api/login status=400", "error=invalid_code", "path=/api/login status=502", "error=login_failed", "path=/api/logout status=401", "error=unauthorized"} {
		if !strings.Contains(buf.String(), s) {
			t.Fatal("missing log field", s)
		}
	}
}

// TestExpiryWarnings 验证临期提醒、无需登录和登录成功提示不会使有效会话失效。
func TestExpiryWarnings(t *testing.T) {
	for _, msg := range []string{
		"无需重新登录", "不需要重新登陆", "您无需重新登录。", "不必重新登录", "无需申请重新登录",
		"已重新登录成功", "重新登陆成功", "重新登录已完成", "无需重新登录，请继续使用",
		"会话即将过期", "登录态即将过期", "登录状态未过期", "session is not expired",
		"登录态即将过期，请重新登录", "会话即将过期，请及时重新登录", "登录凭证即将到期，请重新登录", "session ID is not expired",
		"登录令牌即将失效，请重新登录", "登录授权未过期", "session token has not expired", "session token will expire soon",
		"session invalidation", "session_id_expired_at", "sessionexpired", "session isinvalid",
		"Activity not logged", "Activity not logged internally", "possession expired", "登录到期时间已更新", "登录过期时间已更新", "会话超时时间为半小时",
		"快要一二三四五六七八九十甲乙到期，请重新登陆", "还没过期，请重新登录",
	} {
		f := &fake{t: t, response: `{"code":0,"message":"` + msg + `","data":{"openDoorState":1}}`}
		h := handler(f)
		opened := call(h, "POST", "/api/open", input)
		list := call(h, "GET", "/api/doors", "")
		if opened.Code != 200 || list.Code != 200 || f.opens != 1 || f.lists != 1 {
			t.Errorf("valid session rejected for %q: open=%d list=%d opens=%d lists=%d", msg, opened.Code, list.Code, f.opens, f.lists)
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
		h := offline(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			if strings.HasSuffix(r.URL.Path, "/communityInfo") {
				return response(`[{"communityId":"42"}]`)
			}
			return response(data)
		})
		for range 2 {
			w := call(h, "GET", "/api/doors", "")
			if w.Code != 200 || strings.Count(w.Body.String(), `"communityId":"42"`) != want {
				t.Errorf("nested groups %s: %d %s", data, w.Code, w.Body)
			}
		}
		if calls.Load() != 2 {
			t.Errorf("valid list not cached: %s", data)
		}
	}
}
