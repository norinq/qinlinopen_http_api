package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// APIToken 优先使用 QINLIN_API_TOKEN，去除首尾空白后为空时从会话 ID 派生令牌。
func APIToken(sessionID string) string {
	if token := strings.TrimSpace(os.Getenv("QINLIN_API_TOKEN")); token != "" {
		return token
	}
	// Keep the local bearer token separate from the upstream credential.
	mac := hmac.New(sha256.New, []byte(sessionID))
	mac.Write([]byte("qinlinopen_http_api/bearer/v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// NewHTTPServer 配置入站 HTTP 服务，监听和退出由主程序管理。
func NewHTTPServer(addr, sessionPath string, session Session) *http.Server {
	return &http.Server{
		Addr:           addr,
		Handler:        NewWeb(sessionPath, session, APIToken, nil),
		ReadTimeout:    5 * time.Second,
		WriteTimeout:   30 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 16384,
		ErrorLog:       log.Default(),
	}
}

type api struct {
	client  *client
	opening sync.Mutex
}

type requestLog struct {
	http.ResponseWriter
	status        int
	cache, reason string
}

// WriteHeader 记录请求日志所需的状态码，并将其传递给底层响应。
func (w *requestLog) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap 返回底层响应写入器，供 HTTP 控制器访问其原有能力。
func (w *requestLog) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// NewHandler 为指定会话创建使用 Bearer 令牌鉴权的门禁查询和开门接口。
func NewHandler(session Session, token string, transport http.RoundTripper) http.Handler {
	return newAPI(newClient(session, transport), token, nil)
}

// newAPI 为指定客户端创建门禁处理器，支持令牌鉴权和可选的浏览器鉴权。
func newAPI(c *client, token string, browserAuth func(http.ResponseWriter, *http.Request) bool) http.Handler {
	a := &api{client: c}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/doors", a.list)
	mux.HandleFunc("POST /api/open", a.open)
	// 统一校验客户端或浏览器凭据、限制处理时间，并将日志中的未知路径替换为固定值。
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		record := &requestLog{ResponseWriter: w, status: 200, cache: "-", reason: "-"}
		w = record
		path := r.URL.Path
		if path != "/api/doors" && path != "/api/open" {
			path = "unknown"
		}
		// 请求结束时记录最终状态，包括鉴权失败等提前返回的情况。
		defer func() {
			log.Printf("method=%q path=%s status=%d duration=%s cache=%s error=%s", r.Method, path, record.status, time.Since(start), record.cache, record.reason)
		}()
		w.Header().Set("Cache-Control", "no-store")
		if browserAuth != nil && r.Header.Get("X-Qinlin-Web") != "" {
			if !browserAuth(w, r) {
				return
			}
		} else if !validBearer(r, token) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			reply(w, 401, map[string]string{"error": "unauthorized"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

// validBearer 仅接受一个令牌，避免网页标记丢失时用令牌跳过视图校验。
func validBearer(r *http.Request, token string) bool {
	auth := r.Header.Values("Authorization")
	if token == "" || len(auth) != 1 ||
		len(r.Header.Values(viewHeader)) != 0 || len(r.Header.Values("X-Qinlin-Web")) != 0 {
		return false
	}
	_, err := r.Cookie("qinlin_web")
	return err == http.ErrNoCookie && subtle.ConstantTimeCompare([]byte(auth[0]), []byte("Bearer "+token)) == 1
}

// reply 设置 HTTP 状态码，并将响应正文编码为 UTF-8 JSON。
func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// upstreamError 记录上游错误类别并返回 502。
func upstreamError(w http.ResponseWriter, err error) {
	w.(*requestLog).reason = err.Error()
	reply(w, 502, map[string]string{"error": err.Error()})
}

// doors 获取当前会话的门禁列表。返回 false 时已写入错误响应，调用方应停止处理。
func (a *api) doors(w http.ResponseWriter, r *http.Request) ([]Door, bool) {
	doors, cache, err := a.client.load(r.Context())
	w.(*requestLog).cache = cache
	if err != nil {
		upstreamError(w, err)
		return nil, false
	}
	return doors, true
}

// list 将当前会话的授权门禁列表写入 doors 字段。
func (a *api) list(w http.ResponseWriter, r *http.Request) {
	if doors, ok := a.doors(w, r); ok {
		reply(w, 200, map[string][]Door{"doors": doors})
	}
}

// readFields 按精确字段名读取最多 4096 字节的单个 JSON 对象。
// 每读到一个非空白字符串就从 fields 中删除对应项，以拒绝重复、未知和缺失字段。
func readFields(w http.ResponseWriter, r *http.Request, fields map[string]*string) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		target := fields[key]
		if err != nil || !ok || target == nil {
			return false
		}
		value, err := d.Token()
		text, ok := value.(string)
		if err != nil || !ok || strings.TrimSpace(text) == "" {
			return false
		}
		*target = text
		delete(fields, key)
	}
	tok, err := d.Token()
	return err == nil && tok == json.Delim('}') && len(fields) == 0 && d.Decode(new(any)) == io.EOF
}

// open 按小区和门禁编号核对权限后提交一次开门请求。已有请求执行时返回 409。
func (a *api) open(w http.ResponseWriter, r *http.Request) {
	var community, doorID string
	if !readFields(w, r, map[string]*string{"communityId": &community, "doorControlId": &doorID}) {
		reply(w, 400, map[string]string{"error": "invalid_door"})
		return
	}
	if !a.opening.TryLock() {
		reply(w, 409, map[string]string{"error": "open_in_progress"})
		return
	}
	defer a.opening.Unlock()
	doors, ok := a.doors(w, r)
	if !ok {
		return
	}
	for _, door := range doors {
		if door.Community == community && door.ID == doorID {
			if err := a.client.open(r.Context(), door.Community, door.ID); err != nil {
				upstreamError(w, err)
				return
			}
			reply(w, 200, map[string]bool{"opened": true})
			return
		}
	}
	reply(w, 404, map[string]string{"error": "door_not_found"})
}

var mobile = regexp.MustCompile("^1[0-9]{10}$")

type apiServer struct {
	mu       sync.RWMutex // 切换会话时等待在途请求结束
	auth     sync.Mutex   // 串行处理登录变更，短信请求期间允许查询状态
	sessions *sessionManager
	tokenFor func(string) string
	handler  http.Handler
	token    string
}

// NewWeb 创建共享一个亲邻会话的网页和 Bearer API 处理器。
// 启动时检查会话路径，后续登录成功时通过 tokenFor 取得新会话的访问令牌。
func NewWeb(path string, s Session, tokenFor func(string) string, transport http.RoundTripper) http.Handler {
	b := &apiServer{sessions: newSessionManager(path, s, transport), tokenFor: tokenFor}
	b.bindAPI()
	mux := http.NewServeMux()
	registerStatic(mux)
	for _, path := range []string{"/api/status", "/api/sms", "/api/login", "/api/unlock", "/api/logout"} {
		mux.HandleFunc(path, b.sessionAPI)
	}
	// 两种鉴权方式共用门禁处理器，执行期间保持当前会话。
	doors := func(w http.ResponseWriter, r *http.Request) {
		b.mu.RLock()
		defer b.mu.RUnlock()
		b.handler.ServeHTTP(w, r)
	}
	mux.HandleFunc("/api/doors", doors)
	mux.HandleFunc("/api/open", doors)
	return mux
}

// bindAPI 根据当前会话更新本地访问令牌和门禁处理器。
func (b *apiServer) bindAPI() {
	c := b.sessions.current
	b.token = ""
	if c.session.ID != "" {
		b.token = b.tokenFor(c.session.ID)
	}
	b.handler = newAPI(c, b.token, b.authorizeDoor)
}

// signature 将 Cookie 到期时间或视图标记与当前令牌和登录实例绑定，生成签名。
func (b *apiServer) signature(until string) string {
	mac := hmac.New(sha256.New, []byte(b.sessions.current.session.ID))
	mac.Write([]byte("qinlin/web/v1/" + until + "/" + b.token))
	if id := b.sessions.current.session.WebID; id != "" {
		mac.Write([]byte("\x00" + id))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// authorized 校验浏览器 Cookie 的有效期和签名。调用方另行决定是否要求会话仍然有效。
func (b *apiServer) authorized(r *http.Request) bool {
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

// currentView 核对标签页持有的登录标识，防止旧页面借用其他标签页更新后的 Cookie 执行操作。
func (b *apiServer) currentView(w http.ResponseWriter, r *http.Request) bool {
	views := r.Header.Values(viewHeader)
	if len(views) != 1 || views[0] != b.signature("view") {
		webError(w, 409, "session_changed")
		return false
	}
	return true
}

// cookie 登录或解锁后写入签名 Cookie 和视图标识，退出时通知浏览器删除 Cookie。
func (b *apiServer) cookie(w http.ResponseWriter, r *http.Request) {
	cookie := &http.Cookie{
		Name: "qinlin_web", Path: "/api/", MaxAge: -1, HttpOnly: true,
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

// webError 返回网页错误码，并在日志尚无更具体原因时将该错误码记入日志。
func webError(w http.ResponseWriter, status int, code string) {
	if record, ok := w.(*requestLog); ok && record.reason == "-" {
		record.reason = code
	}
	reply(w, status, map[string]string{"error": code})
}

// webOrigin 校验网页请求标记及浏览器提供的来源信息。
func webOrigin(w http.ResponseWriter, r *http.Request) bool {
	markers, sites := r.Header.Values("X-Qinlin-Web"), r.Header.Values("Sec-Fetch-Site")
	if len(markers) != 1 || markers[0] != "1" ||
		len(sites) > 1 || (len(sites) == 1 && sites[0] != "same-origin") {
		webError(w, 403, "forbidden")
		return false
	}
	return true
}

// authorizeDoor 在共享门禁接口上校验浏览器凭据和标签页视图。调用方持有 b.mu 读锁。
func (b *apiServer) authorizeDoor(w http.ResponseWriter, r *http.Request) bool {
	if !webOrigin(w, r) {
		return false
	}
	if len(r.Header.Values("Authorization")) > 1 || r.Header.Get("Authorization") != "" ||
		!b.sessions.current.active() || !b.authorized(r) {
		webError(w, 401, "unauthorized")
		return false
	}
	return b.currentView(w, r)
}

// sessionAPI 处理登录状态、短信、登录、解锁和退出。
// 登录状态变更串行处理，等待短信网关期间仍可查询状态。
func (b *apiServer) sessionAPI(w http.ResponseWriter, r *http.Request) {
	var authLog *requestLog
	path := r.URL.Path
	switch path {
	case "/api/sms", "/api/login", "/api/logout", "/api/unlock":
		start := time.Now()
		authLog = &requestLog{ResponseWriter: w, status: 200, reason: "-"}
		w = authLog
		// 记录所有短信申请及失败的登录、退出和解锁请求，省略凭据与请求正文。
		defer func() {
			if path == "/api/sms" || authLog.status >= 400 {
				log.Printf("method=%q path=%s status=%d duration=%s error=%s", r.Method, path, authLog.status, time.Since(start), authLog.reason)
			}
		}()
	}
	w.Header().Set("Cache-Control", "no-store")
	if !webOrigin(w, r) {
		return
	}
	route := r.Method + " " + path
	switch route {
	case "GET /api/status":
		b.mu.RLock()
		defer b.mu.RUnlock()
		active := b.sessions.current.active()
		authorized := active && b.authorized(r)
		if authorized {
			w.Header().Set(viewHeader, b.signature("view"))
		}
		reply(w, 200, map[string]bool{"active": active, "authorized": authorized, "readOnly": b.sessions.readOnly})
		return
	case "POST /api/login", "POST /api/sms", "POST /api/logout", "POST /api/unlock":
	default:
		webError(w, 404, "unknown")
		return
	}

	var phone, code, token string
	fields := map[string]*string{}
	switch route {
	case "POST /api/unlock":
		fields["token"] = &token
	case "POST /api/sms":
		fields["phone"] = &phone
	case "POST /api/login":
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
	var s Session
	switch route {
	case "POST /api/logout":
		if !b.authorized(r) {
			webError(w, 401, "unauthorized")
			return
		}
		if !b.currentView(w, r) {
			return
		}
		if b.sessions.readOnly {
			webError(w, 403, "session_read_only")
			return
		}
		s = b.sessions.guestSession()
	case "POST /api/unlock":
		if !b.sessions.current.active() || subtle.ConstantTimeCompare([]byte(token), []byte(b.token)) != 1 {
			webError(w, 401, "invalid_token")
			return
		}
		b.cookie(w, r)
		reply(w, 200, true)
		return
	default:
		if b.sessions.readOnly {
			webError(w, 403, "session_read_only")
			return
		}
		if b.sessions.current.active() {
			webError(w, 409, "already_active")
			return
		}
		if !mobile.MatchString(phone) {
			webError(w, 400, "invalid_phone")
			return
		}
		if route == "POST /api/sms" {
			if err := b.sessions.requestSMS(r.Context(), phone); err != nil {
				switch err {
				case smsConfig:
					webError(w, 503, "sms_config")
				case smsWait:
					webError(w, 429, "wait")
				case smsNonce:
					webError(w, 500, "sms_failed")
				default:
					authLog.reason = err.Error()
					webError(w, 502, "sms_failed")
				}
				return
			}
			http.SetCookie(w, &http.Cookie{
				Name: "qinlin_sms", Value: b.sessions.challenge, Path: "/api/login", MaxAge: 300,
				HttpOnly: true, SameSite: http.SameSiteStrictMode,
				Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
			})
			reply(w, 200, true)
			return
		}
		challenge, err := r.Cookie("qinlin_sms")
		if err != nil {
			webError(w, 400, "invalid_code")
			return
		}
		s, err = b.sessions.login(r.Context(), phone, code, challenge.Value)
		if err != nil {
			switch err {
			case smsConfig:
				webError(w, 503, "sms_config")
			case invalidCode:
				webError(w, 400, "invalid_code")
			default:
				webError(w, 502, "login_failed")
			}
			return
		}
	}
	if route == "POST /api/logout" {
		if !b.mu.TryLock() {
			webError(w, 409, "busy")
			return
		}
	} else {
		b.mu.Lock()
	}
	defer b.mu.Unlock()
	if err := b.sessions.replace(s); err != nil {
		webError(w, 500, "save_failed")
		return
	}
	b.bindAPI()
	b.cookie(w, r)
	reply(w, 200, true)
}
