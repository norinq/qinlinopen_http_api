//go:build go1.25

package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestRefreshAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		h := offline(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			time.Sleep(time.Second)
			return response("[]")
		})
		done := make(chan int, 2)
		for range 2 {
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

func TestUpstreamTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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

func TestBatchFailureAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var lists atomic.Int32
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

func TestExpiryDuringRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var lists atomic.Int32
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

func TestCanceledRequestDoesNotStartWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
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
