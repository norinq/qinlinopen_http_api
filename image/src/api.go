package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NewHTTPServer 配置入站 HTTP 服务，监听和退出由主程序管理。
func NewHTTPServer(addr, sessionPath string, session Session) *http.Server {
	return &http.Server{
		Addr:           addr,
		Handler:        NewWeb(sessionPath, session, nil),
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

type errorResponse struct {
	Error string `json:"error"`
}

type doorsResponse struct {
	Doors []Door `json:"doors"`
}

type openResponse struct {
	Opened bool `json:"opened"`
}

type statusResponse struct {
	Active     bool `json:"active"`
	Authorized bool `json:"authorized"`
	ReadOnly   bool `json:"readOnly"`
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

// NewHandler 为指定会话创建门禁查询和开门接口。
func NewHandler(session Session, transport http.RoundTripper) http.Handler {
	return newAPI(newClient(session, transport), nil)
}

// newAPI 为指定客户端创建门禁处理器，支持直接调用和网页会话检查。
func newAPI(c *client, browserAuth func(http.ResponseWriter, *http.Request) bool) http.Handler {
	a := &api{client: c}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/doors", a.list)
	mux.HandleFunc("GET /api/open", a.open)
	mux.HandleFunc("POST /api/open", a.open)
	// 统一检查会话、限制处理时间，并将日志中的未知路径替换为固定值。
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		record := &requestLog{ResponseWriter: w, status: 200, cache: "-", reason: "-"}
		w = record
		logPath := r.URL.Path
		if logPath != "/api/doors" && logPath != "/api/open" {
			logPath = "unknown"
		}
		// 请求结束时记录最终状态，包括鉴权失败等提前返回的情况。
		defer func() {
			log.Printf("method=%q path=%s status=%d duration=%s cache=%s error=%s", r.Method, logPath, record.status, time.Since(start), record.cache, record.reason)
		}()
		w.Header().Set("Cache-Control", "no-store")
		if c.session.ID == "" {
			reply(w, 401, errorResponse{"unauthorized"})
			return
		}
		// GET 开门由反向代理控制入口，不按浏览器请求特征分类。
		if r.Method != http.MethodGet || r.URL.Path != "/api/open" {
			if len(r.Header.Values("Sec-Purpose")) != 0 || len(r.Header.Values("Purpose")) != 0 {
				webError(w, 403, "forbidden")
				return
			}
			if len(r.Header.Values("X-Qinlin-Web")) != 0 {
				if browserAuth == nil {
					webError(w, 403, "forbidden")
					return
				}
				if !browserAuth(w, r) {
					return
				}
			} else if !directRequest(r) {
				webError(w, 403, "forbidden")
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

// directRequest 避免网页标记丢失时将浏览器请求当成脚本调用。
func directRequest(r *http.Request) bool {
	for _, key := range []string{viewHeader, "Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest", "Sec-Fetch-User"} {
		if len(r.Header.Values(key)) != 0 {
			return false
		}
	}
	// 升级前签发的 Cookie 可能仍在浏览器中。代理自己的 Cookie 不影响脚本调用。
	for _, cookie := range r.Cookies() {
		switch cookie.Name {
		case webCookie, smsCookie, "qinlin_web", "qinlin_sms":
			return false
		}
	}
	return true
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
	reply(w, 502, errorResponse{err.Error()})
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
		reply(w, 200, doorsResponse{doors})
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
	if err != nil || tok != json.Delim('}') || len(fields) != 0 {
		return false
	}
	_, err = d.Token()
	return err == io.EOF
}

// open 按原始小区和门禁编号选择授权门禁，两种方式共用开门锁。
func (a *api) open(w http.ResponseWriter, r *http.Request) {
	var community, doorID string
	switch r.Method {
	case http.MethodGet:
		// 仅接受两个查询参数，保留原始字符串，避免大整数精度损失。
		if r.ContentLength != 0 || strings.Count(r.URL.RawQuery, "&") != 1 {
			reply(w, 400, errorResponse{"invalid_door"})
			return
		}
		query := r.URL.Query()
		community, doorID = query.Get("communityId"), query.Get("doorControlId")
		if strings.TrimSpace(community) == "" || strings.TrimSpace(doorID) == "" {
			reply(w, 400, errorResponse{"invalid_door"})
			return
		}
	case http.MethodPost:
		if !readFields(w, r, map[string]*string{"communityId": &community, "doorControlId": &doorID}) {
			reply(w, 400, errorResponse{"invalid_door"})
			return
		}
	default:
		// Go 的 GET 路由也匹配 HEAD，探测请求不得触发开门。
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !a.opening.TryLock() {
		reply(w, 409, errorResponse{"open_in_progress"})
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
			reply(w, 200, openResponse{true})
			return
		}
	}
	reply(w, 404, errorResponse{"door_not_found"})
}

type apiServer struct {
	mu       sync.RWMutex // 切换会话时等待在途请求结束
	auth     sync.Mutex   // 串行处理登录变更，短信请求期间允许查询状态
	sessions *sessionManager
	handler  http.Handler
	view     string
}

// NewWeb 创建共享一个亲邻会话的网页和 API 处理器。
func NewWeb(path string, s Session, transport http.RoundTripper) http.Handler {
	b := &apiServer{sessions: newSessionManager(path, s, transport)}
	b.bindAPI()
	mux := http.NewServeMux()
	registerStatic(mux)
	for _, path := range []string{"/api/status", "/api/sms", "/api/login", "/api/logout"} {
		mux.HandleFunc(path, b.sessionAPI)
	}
	// 网页和直接调用共用门禁处理器，执行期间保持当前会话。
	doors := func(w http.ResponseWriter, r *http.Request) {
		b.mu.RLock()
		defer b.mu.RUnlock()
		b.handler.ServeHTTP(w, r)
	}
	mux.HandleFunc("/api/doors", doors)
	mux.HandleFunc("/api/open", doors)
	return mux
}

// bindAPI 在登录或退出后同步切换门禁处理器和视图标识。同一次登录的视图签名固定。
func (b *apiServer) bindAPI() {
	b.handler = newAPI(b.sessions.current, b.authorizeDoor)
	b.view = ""
	if b.sessions.current.session.ID != "" {
		b.view = b.signature("view")
	}
}

// signature 将 Cookie 到期时间或视图标记与当前登录实例绑定。
func (b *apiServer) signature(until string) string {
	mac := hmac.New(sha256.New, []byte(b.sessions.current.session.ID))
	mac.Write([]byte("qinlin/web/v2/" + until))
	if id := b.sessions.current.session.WebID; id != "" {
		mac.Write([]byte("\x00" + id))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// authorized 校验浏览器 Cookie 的有效期和签名。调用方另行决定是否要求会话仍然有效。
func (b *apiServer) authorized(r *http.Request) bool {
	cookie, err := r.Cookie(webCookie)
	if err != nil || b.sessions.current.session.ID == "" {
		return false
	}
	until, signature, ok := strings.Cut(cookie.Value, ".")
	expiry, err := strconv.ParseInt(until, 10, 64)
	return ok && err == nil && expiry > time.Now().Unix() && hmac.Equal([]byte(signature), []byte(b.signature(until)))
}

// Cookies are shared across tabs. Bind the displayed door list to its login.
const viewHeader = "X-Qinlin-View"

// 省略 Cookie Path，让浏览器按外部请求的 API 目录隔离各个代理前缀。
// 使用新名称，避免升级时旧的长路径 Cookie 覆盖新值。
const (
	webCookie = "qinlin_web_v2"
	smsCookie = "qinlin_sms_v2"
)

// currentView 核对标签页持有的登录标识，防止旧页面借用其他标签页更新后的 Cookie 执行操作。
func (b *apiServer) currentView(w http.ResponseWriter, r *http.Request) bool {
	views := r.Header.Values(viewHeader)
	if len(views) != 1 || b.view == "" || views[0] != b.view {
		webError(w, 409, "session_changed")
		return false
	}
	return true
}

// cookie 登录或查询有效会话后写入签名 Cookie 和视图标识，退出时通知浏览器删除 Cookie。
func (b *apiServer) cookie(w http.ResponseWriter, r *http.Request) {
	cookie := &http.Cookie{
		Name: webCookie, MaxAge: -1, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	}
	if b.sessions.current.session.ID != "" {
		w.Header().Set(viewHeader, b.view)
		cookie.MaxAge = 30 * 86400
		until := strconv.FormatInt(time.Now().Unix()+int64(cookie.MaxAge), 10)
		cookie.Value = until + "." + b.signature(until)
	}
	http.SetCookie(w, cookie)
}

// setSMSCookie 在同一外部 API 目录写入或清除临时短信凭据。
func setSMSCookie(w http.ResponseWriter, r *http.Request, challenge string, age int) {
	http.SetCookie(w, &http.Cookie{
		Name: smsCookie, Value: challenge, MaxAge: age,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
}

// webError 返回网页错误码，并在日志尚无更具体原因时将该错误码记入日志。
func webError(w http.ResponseWriter, status int, code string) {
	if record, ok := w.(*requestLog); ok && record.reason == "-" {
		record.reason = code
	}
	reply(w, status, errorResponse{code})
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
	if !b.sessions.current.active() || !b.authorized(r) {
		webError(w, 401, "unauthorized")
		return false
	}
	return b.currentView(w, r)
}

// sessionAPI 处理登录状态、短信、登录和退出。
// 登录状态变更串行处理，等待短信网关期间仍可查询状态。
func (b *apiServer) sessionAPI(w http.ResponseWriter, r *http.Request) {
	var authLog *requestLog
	path := r.URL.Path
	switch path {
	case "/api/sms", "/api/login", "/api/logout":
		start := time.Now()
		authLog = &requestLog{ResponseWriter: w, status: 200, reason: "-"}
		w = authLog
		// 记录所有短信申请及失败的登录和退出请求，省略凭据与请求正文。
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
		if active {
			b.cookie(w, r)
		}
		reply(w, 200, statusResponse{Active: active, Authorized: active, ReadOnly: b.sessions.readOnly})
		return
	case "POST /api/login", "POST /api/sms", "POST /api/logout":
	default:
		webError(w, 404, "unknown")
		return
	}

	var phone, code string
	fields := map[string]*string{}
	switch route {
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
	default:
		if b.sessions.readOnly {
			webError(w, 403, "session_read_only")
			return
		}
		if b.sessions.current.active() {
			webError(w, 409, "already_active")
			return
		}
		if len(phone) != 11 || phone[0] != '1' || !digits(phone) {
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
			setSMSCookie(w, r, b.sessions.challenge, 300)
			reply(w, 200, true)
			return
		}
		challenge, err := r.Cookie(smsCookie)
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
	if route == "POST /api/login" {
		setSMSCookie(w, r, "", -1)
	}
	reply(w, 200, true)
}
