package qinlin

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/*
var pages embed.FS

var mobile = regexp.MustCompile("^1[0-9]{10}$")
var smsCode = regexp.MustCompile("^[0-9]{4,8}$")

type webServer struct {
	mu        sync.RWMutex // protect API replacement against in-flight requests
	auth      sync.Mutex   // serialize login changes without blocking status during SMS requests
	path      string
	tokenFor  func(string) string
	transport http.RoundTripper
	api       *api
	handler   http.Handler
	token     string
	phone     string
	challenge string
	sent      time.Time
	attempts  int
}

func NewWeb(path string, s Session, tokenFor func(string) string, transport http.RoundTripper) http.Handler {
	b := &webServer{path: path, tokenFor: tokenFor, transport: transport}
	b.install(s)
	mux := http.NewServeMux()
	for route, file := range map[string]string{"/{$}": "index.html", "/assets/login.css": "login.css", "/assets/login.js": "login.js"} {
		mux.HandleFunc("GET "+route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=0, s-maxage=300, must-revalidate")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
			http.ServeFileFS(w, r, pages, "web/"+file)
		})
	}
	mux.HandleFunc("/web/", b.web)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b.mu.RLock()
		defer b.mu.RUnlock()
		b.handler.ServeHTTP(w, r)
	})
	return mux
}

// Replace the entire API so a previous account's cache cannot be reused.
func (b *webServer) install(s Session) {
	if b.api != nil {
		b.api.mu.Lock()
		b.api.invalidateLocked()
		b.api.mu.Unlock()
	}
	b.token = ""
	if s.ID != "" {
		b.token = b.tokenFor(s.ID)
	}
	b.api, b.handler = newAPI(s, b.token, b.transport)
	b.phone, b.challenge = "", ""
}

func (b *webServer) active() bool {
	b.api.mu.Lock()
	defer b.api.mu.Unlock()
	s := b.api.client.session
	return s.ID != "" && !s.expired() && !b.api.invalid
}

func (b *webServer) signature(until string) string {
	mac := hmac.New(sha256.New, []byte(b.api.client.session.ID))
	mac.Write([]byte("qinlin/web/v1/" + until + "/" + b.token))
	if id := b.api.client.session.WebID; id != "" {
		mac.Write([]byte("\x00" + id))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func (b *webServer) authorized(r *http.Request) bool {
	cookie, err := r.Cookie("qinlin_web")
	if err != nil || b.token == "" {
		return false
	}
	until, signature, ok := strings.Cut(cookie.Value, ".")
	expiry, err := strconv.ParseInt(until, 10, 64)
	return ok && err == nil && expiry > time.Now().Unix() && hmac.Equal([]byte(signature), []byte(b.signature(until)))
}

// Cookies are shared across tabs. Bind the displayed door list to its login.
const viewHeader = "X-Qinlin-View"

func (b *webServer) currentView(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get(viewHeader) != b.signature("view") {
		webError(w, 409, "session_changed")
		return false
	}
	return true
}

func (b *webServer) cookie(w http.ResponseWriter, r *http.Request) {
	cookie := &http.Cookie{
		Name: "qinlin_web", Path: "/web/", MaxAge: -1, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	}
	if b.token != "" {
		w.Header().Set(viewHeader, b.signature("view"))
		cookie.MaxAge = 30 * 86400
		until := strconv.FormatInt(time.Now().Unix()+int64(cookie.MaxAge), 10)
		cookie.Value = until + "." + b.signature(until)
	}
	http.SetCookie(w, cookie)
}

func webError(w http.ResponseWriter, status int, code string) {
	reply(w, status, map[string]string{"error": code})
}

func (b *webServer) web(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	site := r.Header.Get("Sec-Fetch-Site")
	if r.Header.Get("X-Qinlin-Web") != "1" || (site != "" && site != "same-origin") {
		webError(w, 403, "forbidden")
		return
	}
	route := r.Method + " " + r.URL.Path
	switch route {
	case "GET /web/status", "GET /web/doors", "POST /web/open":
		b.mu.RLock()
		defer b.mu.RUnlock()
		active := b.active()
		authorized := active && b.authorized(r)
		if route == "GET /web/status" {
			if authorized {
				w.Header().Set(viewHeader, b.signature("view"))
			}
			reply(w, 200, map[string]bool{"active": active, "authorized": authorized})
			return
		}
		if !authorized {
			webError(w, 401, "unauthorized")
			return
		}
		if !b.currentView(w, r) {
			return
		}
		r = r.Clone(r.Context())
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/web")
		r.URL.RawPath = ""
		r.Header.Set("Authorization", "Bearer "+b.token)
		b.handler.ServeHTTP(w, r)
		return
	case "POST /web/login", "POST /web/sms", "POST /web/logout", "POST /web/unlock":
	default:
		webError(w, 404, "unknown")
		return
	}

	var phone, code, token string
	fields := map[string]*string{}
	switch route {
	case "POST /web/unlock":
		fields["token"] = &token
	case "POST /web/sms":
		fields["phone"] = &phone
	case "POST /web/login":
		fields["phone"], fields["code"] = &phone, &code
	}
	if !readFields(w, r, fields) {
		webError(w, 400, "invalid_input")
		return
	}
	if !b.auth.TryLock() {
		webError(w, 409, "busy")
		return
	}
	defer b.auth.Unlock()
	s := Session{DeviceID: b.api.client.session.DeviceID}
	switch route {
	case "POST /web/logout":
		if !b.authorized(r) {
			webError(w, 401, "unauthorized")
			return
		}
		if !b.currentView(w, r) {
			return
		}
	case "POST /web/unlock":
		if !b.active() || subtle.ConstantTimeCompare([]byte(token), []byte(b.token)) != 1 {
			webError(w, 401, "invalid_token")
			return
		}
		b.cookie(w, r)
		reply(w, 200, true)
		return
	default:
		if b.active() {
			webError(w, 409, "already_active")
			return
		}
		if !mobile.MatchString(phone) {
			webError(w, 400, "invalid_phone")
			return
		}
		encrypted := encryptMobile(phone)
		if encrypted == "" || os.Getenv("QINLIN_SMS_APP_ID") == "" || os.Getenv("QINLIN_SMS_APP_SECRET") == "" {
			webError(w, 503, "sms_config")
			return
		}
		c := client{s, b.api.client.http}
		if route == "POST /web/sms" {
			if time.Since(b.sent) < time.Minute {
				webError(w, 429, "wait")
				return
			}
			var nonce [16]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				webError(w, 500, "sms_failed")
				return
			}
			b.sent, b.phone, b.challenge = time.Now(), "", ""
			if c.sms(r.Context(), phone) != nil {
				webError(w, 502, "sms_failed")
				return
			}
			b.phone, b.attempts = phone, 0
			b.challenge = hex.EncodeToString(nonce[:])
			http.SetCookie(w, &http.Cookie{
				Name: "qinlin_sms", Value: b.challenge, Path: "/web/login", MaxAge: 300,
				HttpOnly: true, SameSite: http.SameSiteStrictMode,
				Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
			})
			reply(w, 200, true)
			return
		}
		challenge, err := r.Cookie("qinlin_sms")
		if err != nil || b.challenge == "" || !hmac.Equal([]byte(challenge.Value), []byte(b.challenge)) ||
			!smsCode.MatchString(code) || phone != b.phone || time.Since(b.sent) > 5*time.Minute || b.attempts >= 3 {
			webError(w, 400, "invalid_code")
			return
		}
		b.attempts++
		data, err := c.post(r.Context(), "app/v1/login", map[string]any{"mobile": encrypted, "smsCode": code, "appChannel": 1})
		if err != nil {
			webError(w, 502, "login_failed")
			return
		}
		// Distinguish consecutive logins even if the provider reuses a session ID.
		s.WebID = b.challenge
		b.phone, b.challenge = "", ""
		s.ID = loginID(data)
		if s.ID == "" {
			webError(w, 502, "login_failed")
			return
		}
	}
	if route == "POST /web/logout" {
		if !b.mu.TryLock() {
			webError(w, 409, "busy")
			return
		}
	} else {
		b.mu.Lock()
	}
	defer b.mu.Unlock()
	if err := s.save(b.path); err != nil {
		webError(w, 500, "save_failed")
		return
	}
	b.install(s)
	b.cookie(w, r)
	reply(w, 200, true)
}
