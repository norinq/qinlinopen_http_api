//go:build go1.25

package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"qinlinopen_http_api/internal/qinlin"
)

// TestSMSResend 验证重发失败仍受限流且保留原验证凭据、有效期和尝试次数，重发成功才替换凭据。
func TestSMSResend(t *testing.T) {
	for _, scenario := range []string{"throttled", "rejected", "expired", "attempt limit", "replaced"} {
		// 每个重发场景使用独立的会话路径，避免上一次登录影响后续判断。
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.json")
			// 在模拟时钟下跨过一分钟冷却期或五分钟有效期，无需实际等待。
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				sends, logins := 0, 0
				// 固定登录后的访问令牌，便于单独检查短信验证状态。
				h := qinlin.NewWeb(path, qinlin.Session{DeviceID: "test"}, func(string) string { return "secret" },
					// 区分短信和登录请求，按场景模拟受理、拒绝或限流并分别计数。
					transportFunc(func(r *http.Request) (*http.Response, error) {
						if strings.HasSuffix(r.URL.Path, "/login") {
							logins++
							if scenario == "attempt limit" {
								return &http.Response{StatusCode: 403, Body: http.NoBody}, nil
							}
							return response(`{"sessionId":"new"}`)
						}
						sends++
						if sends == 1 || scenario == "replaced" {
							return response("null")
						}
						if scenario == "rejected" {
							return &http.Response{StatusCode: 403, Body: http.NoBody}, nil
						}
						return &http.Response{StatusCode: 429, Body: http.NoBody}, nil
					}))
				first := webRequest(h, ctx, "sms", smsBody, nil, "")
				if first.Code != 200 || len(first.Result().Cookies()) != 1 {
					t.Fatal("first SMS failed")
				}
				cookie := first.Result().Cookies()[0]
				// 每次使用当前 Cookie 验证，便于比较重发前后两份凭据的有效性。
				login := func() int { return webRequest(h, ctx, "login", loginBody, cookie, "").Code }
				if scenario == "attempt limit" && login() != 502 {
					t.Fatal("first login should be rejected by gateway")
				}
				time.Sleep(61 * time.Second)
				resend := webRequest(h, ctx, "sms", smsBody, nil, "")
				if scenario == "replaced" {
					if resend.Code != 200 || login() != 400 {
						t.Fatal("successful resend did not replace challenge")
					}
					cookie = resend.Result().Cookies()[0]
					if login() != 200 {
						t.Fatal("new challenge failed")
					}
					return
				}
				want := 429
				if scenario == "rejected" {
					want = 502
				}
				if resend.Code != want || len(resend.Result().Cookies()) != 0 {
					t.Fatal("unexpected resend response")
				}
				if retry := webRequest(h, ctx, "sms", smsBody, nil, ""); retry.Code != 429 || sends != 2 {
					t.Fatal("failed resend did not enforce cooldown")
				}
				switch scenario {
				case "expired":
					time.Sleep(240 * time.Second)
					if login() != 400 || logins != 0 {
						t.Fatal("resend extended verification time")
					}
				case "attempt limit":
					if login() != 502 || login() != 502 || login() != 400 || logins != 3 {
						t.Fatal("resend changed attempt limit")
					}
				default:
					if login() != 200 || logins != 1 {
						t.Fatal("failed resend invalidated the previous challenge")
					}
				}
			})
		})
	}
}

// TestRefreshAndCancellation 验证并发查询共享一次刷新，已取消请求立即返回，并在缓存到期后重新查询。
func TestRefreshAndCancellation(t *testing.T) {
	// 利用模拟时钟让两个请求同时等待刷新，再推进到缓存到期边界。
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		// 延迟一秒返回空列表，为并发请求留出共享刷新的时间。
		h := offline(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			time.Sleep(time.Second)
			return response("[]")
		})
		done := make(chan int, 2)
		for range 2 {
			// 并发查询同一列表，各自报告响应状态。
			go func() { done <- call(h, "GET", "/doors", "").Code }()
		}
		synctest.Wait()
		ctx, cancel := context.WithCancel(context.Background())
		r := httptest.NewRequest("GET", "/doors", nil).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		cancel()
		start := time.Now()
		h.ServeHTTP(w, r)
		if w.Code != 502 || time.Since(start) != 0 {
			t.Fatal("waiter blocked")
		}
		if <-done != 200 || <-done != 200 || calls.Load() != 1 {
			t.Fatal("refresh not shared")
		}
		time.Sleep(4 * time.Minute)
		if call(h, "GET", "/doors", "").Code != 200 || calls.Load() != 1 {
			t.Fatal("miss before expiry")
		}
		time.Sleep(time.Minute)
		if call(h, "GET", "/doors", "").Code != 200 || calls.Load() != 2 {
			t.Fatal("stale cache")
		}
	})
}

// TestUpstreamTimeout 验证上游请求在 15 秒超时后返回 502。
func TestUpstreamTimeout(t *testing.T) {
	// 用模拟时钟精确测量上游请求的超时时间。
	synctest.Test(t, func(t *testing.T) {
		// 保持请求挂起，直到客户端取消上下文。
		h := offline(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		start := time.Now()
		w := call(h, "GET", "/doors", "")
		if w.Code != 502 || time.Since(start) != 15*time.Second {
			t.Fatal(w.Code, time.Since(start))
		}
	})
}

// TestBatchFailureAndRecovery 验证单个小区查询失败时不会缓存部分结果，重试时四个小区分两批完成查询。
func TestBatchFailureAndRecovery(t *testing.T) {
	// 用固定的模拟耗时检查并发批次数和失败后的完整重查。
	synctest.Test(t, func(t *testing.T) {
		var lists atomic.Int32
		// 让首轮第二个小区查询失败，后续查询返回完整数据。
		h := offline(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "communityInfo") {
				lists.Add(1)
				return response(`[{"communityId":1},{"communityId":2},{"communityId":3},{"communityId":4}]`)
			}
			time.Sleep(time.Second)
			if lists.Load() == 1 && r.FormValue("communityId") == "2" {
				return response("null")
			}
			return response(`[{"doorControlId":7}]`)
		})
		if call(h, "GET", "/doors", "").Code != 502 {
			t.Fatal("partial list accepted")
		}
		start := time.Now()
		w := call(h, "GET", "/doors", "")
		if w.Code != 200 || strings.Count(w.Body.String(), "doorControlId") != 4 || lists.Load() != 2 || time.Since(start) != 2*time.Second {
			t.Fatal(w.Code, w.Body.String(), time.Since(start))
		}
	})
}

// TestExpiryDuringRefresh 验证开门操作确认会话失效后，并发刷新的结果无法恢复旧缓存。
func TestExpiryDuringRefresh(t *testing.T) {
	// 将开门请求安排在缓存到期前，使其失效响应先于新列表返回。
	synctest.Test(t, func(t *testing.T) {
		var lists atomic.Int32
		// 延迟第二次小区查询和开门响应，模拟刷新与会话失效重叠。
		h := offline(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "communityInfo"):
				if lists.Add(1) > 1 {
					time.Sleep(2 * time.Second)
				}
				return response(`[{"communityId":"42"}]`)
			case strings.HasSuffix(r.URL.Path, "/open"):
				time.Sleep(2 * time.Second)
				return &http.Response{StatusCode: 401, Body: http.NoBody}, nil
			default:
				return response(`[{"doorControlId":"9007199254740993"}]`)
			}
		})
		if call(h, "GET", "/doors", "").Code != 200 {
			t.Fatal("initial load failed")
		}
		time.Sleep(5*time.Minute - time.Second)
		opened := make(chan *httptest.ResponseRecorder, 1)
		// 在后台使用即将到期的缓存发起开门，让前台继续触发列表刷新。
		go func() { opened <- call(h, "POST", "/open", input) }()
		synctest.Wait()
		time.Sleep(time.Second)
		refreshed := call(h, "GET", "/doors", "")
		for _, w := range []*httptest.ResponseRecorder{<-opened, refreshed, call(h, "GET", "/doors", "")} {
			if w.Code != 502 || !strings.Contains(w.Body.String(), "session_expired") {
				t.Fatal(w.Code, w.Body.String())
			}
		}
		if lists.Load() != 2 {
			t.Fatal(lists.Load())
		}
	})
}

// TestCanceledRequestDoesNotStartWork 验证开门请求在处理前已取消时，无论缓存是否命中都不会发起上游调用。
func TestCanceledRequestDoesNotStartWork(t *testing.T) {
	// 分别在首次加载和已缓存两种条件下检查取消行为。
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		// 统计所有上游调用，以发现取消后仍然发出的查询或开门指令。
		h := offline(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			switch {
			case strings.HasSuffix(r.URL.Path, "communityInfo"):
				return response(`[{"communityId":"42"}]`)
			case strings.HasSuffix(r.URL.Path, "/open"):
				return response(`{"openDoorState":1}`)
			default:
				return response(`[{"doorControlId":"9007199254740993"}]`)
			}
		})
		for _, warm := range []bool{false, true} {
			if warm && call(h, "GET", "/doors", "").Code != 200 {
				t.Fatal("cache warm-up failed")
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			r := httptest.NewRequest("POST", "/open", strings.NewReader(input)).WithContext(ctx)
			r.Header.Set("Authorization", "Bearer secret")
			w := httptest.NewRecorder()
			before := calls.Load()
			h.ServeHTTP(w, r)
			synctest.Wait()
			if calls.Load() != before || w.Code == 200 {
				t.Errorf("canceled request started work, warm=%v calls=%d status=%d", warm, calls.Load()-before, w.Code)
			}
		}
	})
}
