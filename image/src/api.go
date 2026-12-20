package main

import (
	"context"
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
	ReadOnly   bool `json:"readOnly"` // 兼容旧客户端，服务不再预判写权限，始终为 false。
}

type requestLog struct {
	http.ResponseWriter
	status        int
	cache, reason string
}

func (w *requestLog) errorField() string {
	if w.reason == "-" {
		return ""
	}
	return " error=" + w.reason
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
	return newAPI(newClient(session, transport))
}

// newAPI 为指定客户端创建门禁处理器，网页和脚本共用同一套接口。
func newAPI(c *client) http.Handler {
	a := &api{client: c}
	// 统一检查会话、限制处理时间，并将日志中的未知路径替换为固定值。
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		record := &requestLog{ResponseWriter: w, status: 200, cache: "-", reason: "-"}
		w = record
		logPath := r.URL.Path
		// 请求结束时记录最终状态，包括未登录等提前返回的情况。
		defer func() {
			log.Printf("method=%q path=%s status=%d duration=%s cache=%s%s", r.Method, logPath, record.status, time.Since(start), record.cache, record.errorField())
		}()
		w.Header().Set("Cache-Control", "no-store")
		// 先核对方法，避免 GET 路由自动匹配 HEAD，且探测结果不依赖登录状态。
		var handle http.HandlerFunc
		switch logPath {
		case "/api/doors":
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				methodNotAllowed(w, "GET, HEAD")
				return
			}
			handle = a.list
		case "/api/open":
			if r.Method != http.MethodGet && r.Method != http.MethodPost {
				methodNotAllowed(w, "GET, POST")
				return
			}
			handle = a.open
		default:
			logPath = "unknown"
			apiError(w, 404, "unknown")
			return
		}
		if c.session.ID == "" {
			apiError(w, 401, "unauthorized")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		handle(w, r.WithContext(ctx))
	})
}

// reply 设置 HTTP 状态码，并将响应正文编码为 UTF-8 JSON。
func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// apiError 返回接口错误码，并在日志尚无更具体原因时将该错误码记入日志。
func apiError(w http.ResponseWriter, status int, code string) {
	if record, ok := w.(*requestLog); ok && record.reason == "-" {
		record.reason = code
	}
	reply(w, status, errorResponse{code})
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	apiError(w, http.StatusMethodNotAllowed, "method_not_allowed")
}

// doors 获取当前会话的门禁列表。返回 false 时已写入错误响应，调用方应停止处理。
func (a *api) doors(w http.ResponseWriter, r *http.Request) ([]Door, bool) {
	doors, cache, err := a.client.load(r.Context())
	w.(*requestLog).cache = cache
	if err != nil {
		apiError(w, 502, err.Error())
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
	if r.Method == http.MethodGet {
		// 仅接受两个查询参数，保留原始字符串，避免大整数精度损失。
		if r.ContentLength != 0 || strings.Count(r.URL.RawQuery, "&") != 1 {
			apiError(w, 400, "invalid_door")
			return
		}
		query := r.URL.Query()
		community, doorID = query.Get("communityId"), query.Get("doorControlId")
		if strings.TrimSpace(community) == "" || strings.TrimSpace(doorID) == "" {
			apiError(w, 400, "invalid_door")
			return
		}
	} else if !readFields(w, r, map[string]*string{"communityId": &community, "doorControlId": &doorID}) {
		apiError(w, 400, "invalid_door")
		return
	}
	if !a.opening.TryLock() {
		apiError(w, 409, "open_in_progress")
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
				apiError(w, 502, err.Error())
				return
			}
			reply(w, 200, openResponse{true})
			return
		}
	}
	apiError(w, 404, "door_not_found")
}

type apiServer struct {
	mu       sync.RWMutex // 切换会话时等待在途请求结束
	auth     sync.Mutex   // 串行处理登录变更，短信请求期间允许查询状态
	sessions *sessionManager
	handler  http.Handler
}

// NewWeb 创建共享一个亲邻会话的网页和 API 处理器。
func NewWeb(path string, s Session, transport http.RoundTripper) http.Handler {
	b := &apiServer{sessions: newSessionManager(path, s, transport)}
	b.handler = newAPI(b.sessions.current)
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

// sessionAPI 处理登录状态、短信、登录和退出。
// 登录状态变更串行处理，等待短信网关期间仍可查询状态。
func (b *apiServer) sessionAPI(w http.ResponseWriter, r *http.Request) {
	var authLog *requestLog
	var loginInfo string
	path := r.URL.Path
	switch path {
	case "/api/sms", "/api/login", "/api/logout":
		start := time.Now()
		authLog = &requestLog{ResponseWriter: w, status: 200, reason: "-"}
		w = authLog
		// 登录成功时只附加设备标识是否变化，不记录标识、凭据或请求正文。
		defer func() {
			log.Printf("method=%q path=%s status=%d duration=%s%s%s", r.Method, path, authLog.status, time.Since(start), authLog.errorField(), loginInfo)
		}()
	}
	w.Header().Set("Cache-Control", "no-store")
	route := r.Method + " " + path
	switch route {
	case "GET /api/status", "HEAD /api/status":
		b.mu.RLock()
		defer b.mu.RUnlock()
		active := b.sessions.current.active()
		reply(w, 200, statusResponse{Active: active, Authorized: active})
		return
	case "POST /api/login", "POST /api/sms", "POST /api/logout":
	default:
		if path == "/api/status" {
			methodNotAllowed(w, "GET, HEAD")
		} else {
			methodNotAllowed(w, "POST")
		}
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
		apiError(w, 400, "invalid_input")
		return
	}
	if !b.auth.TryLock() {
		apiError(w, 409, "busy")
		return
	}
	defer b.auth.Unlock()
	var s Session
	switch route {
	case "POST /api/logout":
		if b.sessions.current.session.ID == "" {
			apiError(w, 401, "unauthorized")
			return
		}
		s = b.sessions.guestSession()
	default:
		if b.sessions.current.active() {
			apiError(w, 409, "already_active")
			return
		}
		if len(phone) != 11 || phone[0] != '1' || !digits(phone) {
			apiError(w, 400, "invalid_phone")
			return
		}
		if route == "POST /api/sms" {
			if err := b.sessions.requestSMS(r.Context(), phone); err != nil {
				if err == smsWait {
					apiError(w, 429, "wait")
				} else {
					authLog.reason = err.Error()
					apiError(w, 502, "sms_failed")
				}
				return
			}
			reply(w, 200, true)
			return
		}
		var err error
		s, err = b.sessions.login(r.Context(), phone, code)
		if err != nil {
			switch err {
			case smsConfig:
				apiError(w, 503, "sms_config")
			case invalidCode:
				apiError(w, 400, "invalid_code")
			default:
				apiError(w, 502, "login_failed")
			}
			return
		}
	}
	if route == "POST /api/logout" {
		if !b.mu.TryLock() {
			apiError(w, 409, "busy")
			return
		}
	} else {
		b.mu.Lock()
	}
	defer b.mu.Unlock()
	previousDevice := b.sessions.current.session.DeviceID
	// 先保存 session.json，再切换内存会话。打开或创建文件被拒绝时，日志的 cause 保留系统错误。
	if err := b.sessions.replace(s); err != nil {
		authLog.reason = "save_failed file=session.json cause=" + strconv.Quote(err.Error())
		apiError(w, 500, "save_failed")
		return
	}
	if route == "POST /api/login" {
		loginInfo = " device_changed=" + strconv.FormatBool(s.DeviceID != previousDevice)
	}
	b.handler = newAPI(b.sessions.current)
	reply(w, 200, true)
}
