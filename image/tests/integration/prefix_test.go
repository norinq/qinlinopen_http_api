package main

import (
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestForwardedPrefix(t *testing.T) {
	changeWebWorkingDir(t, "../..")
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{}, nil)
	plain := call(h, "GET", "/", "")
	if plain.Header().Get("Vary") != "X-Forwarded-Prefix" || strings.Contains(plain.Body.String(), "<base ") || !strings.Contains(plain.Header().Get("Content-Security-Policy"), "base-uri 'none'") {
		t.Fatal("unexpected base without header")
	}
	request := func(method, header, value string, prefixes ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/", nil)
		if header != "" {
			r.Header.Set(header, value)
		}
		for _, v := range prefixes {
			r.Header.Add("X-Forwarded-Prefix", v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, prefix := range []string{"/", "/gate", "/home/C-123_~/"} {
		w := request("GET", "If-None-Match", plain.Header().Get("ETag"), prefix)
		body := w.Body.String()
		base := `<base href="` + strings.TrimSuffix(prefix, "/") + `/">`
		if w.Code != 200 || body != strings.Replace(plain.Body.String(), "<head>", "<head>"+base, 1) {
			t.Fatalf("unexpected index for %q", prefix)
		}
		hdr := w.Header()
		if hdr.Get("Vary") != "X-Forwarded-Prefix" || hdr.Get("Cache-Control") != "no-store" || hdr.Get("ETag") != "" || hdr.Get("Last-Modified") != "" || hdr.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(hdr.Get("Content-Security-Policy"), "base-uri 'self'") {
			t.Fatalf("unexpected headers %v", hdr)
		}
		head := request("HEAD", "If-Modified-Since", plain.Header().Get("Last-Modified"), prefix)
		if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(len(body)) {
			t.Fatal("HEAD mismatch")
		}
	}
	for _, tc := range []struct {
		header, value string
		status        int
	}{
		{"If-None-Match", "*", 304},
		{"If-Match", plain.Header().Get("ETag"), 412},
	} {
		w := request("GET", tc.header, tc.value, "/gate")
		if w.Code != tc.status || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %q: got %d, body length %d", tc.header, tc.value, w.Code, w.Body.Len())
		}
	}
	for _, values := range [][]string{{""}, {"abc"}, {"//other.example"}, {"/x//y"}, {"/../x"}, {"/x/."}, {"/%2f"}, {"/a?b"}, {"/a#b"}, {`/a\b`}, {`/"><script>`}, {"/a,/b"}, {"/a", "/b"}} {
		w := request("GET", "", "", values...)
		if w.Code != 400 || w.Header().Get("Cache-Control") != "no-store" || w.Body.String() != "invalid forwarded prefix\n" {
			t.Errorf("unexpected response to %q: %d", values, w.Code)
		}
	}
}
