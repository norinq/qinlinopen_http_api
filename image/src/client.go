package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const base = "https://mobileapi3.qinlinkeji.com/api/"

var (
	expired          = errors.New("session_expired")
	failed           = errors.New("upstream_error")
	uncertain        = errors.New("open_unconfirmed")
	invalidResponse  = errors.New("invalid response")
	responseTooLarge = errors.New("response too large")
)

// skipWord 跳过一个匹配的前缀。英文候选用大写，按 Unicode 简单大小写折叠比较。
func skipWord(s string, words ...string) string {
next:
	for _, word := range words {
		rest := s
		for _, want := range word {
			r, n := utf8.DecodeRuneInString(rest)
			if r != want && (want > unicode.MaxASCII || foldSessionRune(r) != want) {
				continue next
			}
			rest = rest[n:]
		}
		return rest
	}
	return s
}

const asciiAlnum = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// englishExpiry 检查 session 后面的文字。ID 和 token 可紧接 session，其余单词必须分隔。
func englishExpiry(s string) bool {
	const sep = " _-"
	name := strings.TrimLeft(s, sep)
	if rest := skipWord(name, "ID", "TOKEN"); rest != name {
		s = rest
	}
	word := strings.TrimLeft(s, sep)
	if word == s {
		return false
	}
	if rest := skipWord(word, "HAS", "IS"); rest != word {
		word = strings.TrimLeft(rest, sep)
		if word == rest {
			return false
		}
	}
	rest := skipWord(word, "EXPIRED", "INVALID")
	// 保持 ASCII 单词边界，排除 invalidation、expired_at 等非失效提示。
	return rest != word && (rest == "" || !strings.ContainsRune(asciiAlnum+"_", rune(rest[0])))
}

// chineseExpiry 检查“登录”或“会话”后面的文字，区分“已到期”和“过期时间”等说明。
func chineseExpiry(s string) bool {
	const space = " \t\n\f\r"
	s = skipWord(strings.TrimLeft(s, space), "状态", "态", "信息", "凭证", "时间", "令牌", "授权")
	s = strings.TrimLeft(s, space)
	if after := skipWord(s, "已经", "已"); after != s {
		s = strings.TrimLeft(after, space)
		return skipWord(s, "过期", "到期", "失效", "超时") != s
	}
	after := skipWord(s, "过期", "失效", "超时")
	return after != s && !strings.HasPrefix(strings.TrimLeft(after, space), "时间")
}

// loginError 仅接受明确的失效提示，避免把未过期、即将过期等提示包含在内。
func loginError(msg string) bool {
	for i, r := range msg {
		s := msg[i:]
		switch foldSessionRune(r) {
		case '未':
			if strings.HasPrefix(s, "未登录") || strings.HasPrefix(s, "未登陆") {
				return true
			}
		case '登', '会':
			if rest := skipWord(s, "登录", "登陆", "会话"); rest != s && chineseExpiry(rest) {
				return true
			}
		case 'N', 'S':
			// 接受 user_session_expired 等业务码，排除 possession 等单词中的 session。
			if i > 0 && strings.ContainsRune(asciiAlnum, rune(msg[i-1])) {
				continue
			}
			if skipWord(s, "NOT LOGGED") != s {
				return true
			}
			if rest := skipWord(s, "SESSION"); rest != s && englishExpiry(rest) {
				return true
			}
		}
	}
	return false
}

// expiryWarning 提醒词与到期提示之间最多间隔 12 个字符，不能跨逗号、句号或换行。
func expiryWarning(s string) bool {
	const maxGap = 12
	gap := maxGap + 1
	for s != "" {
		if rest := skipWord(s, "将", "快要", "未", "还没"); rest != s {
			s, gap = rest, 0
			continue
		}
		if gap <= maxGap && skipWord(s, "过期", "到期", "失效", "超时") != s {
			return true
		}
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		gap++
		if strings.ContainsRune("，。,\n", r) {
			gap = maxGap + 1
		}
	}
	return false
}

// reloginRequired 只接受明确的重新登录指令，排除“无需重新登录”和“重新登录成功”等说明。
func reloginRequired(s string) bool {
	if !strings.Contains(s, "重新登") {
		return false
	}
	for s != "" {
		i := strings.IndexAny(s, "，。！？；：,!?;:\r\n")
		clause := s
		if i < 0 {
			s = ""
		} else {
			_, size := utf8.DecodeRuneInString(s[i:])
			clause, s = s[:i], s[i+size:]
		}
		if before, after, ok := strings.Cut(clause, "请"); ok && !strings.HasSuffix(before, "申") {
			clause = after
		}
		clause = strings.TrimSpace(skipWord(strings.TrimSpace(clause), "您", "当前账号", "账号"))
		clause = strings.TrimSpace(skipWord(clause, "需要", "需", "必须", "立即", "及时", "先"))
		rest := skipWord(clause, "重新登录", "重新登陆")
		if rest != clause {
			switch strings.TrimSpace(rest) {
			case "", "后再试", "后重试", "后再操作", "后继续", "后继续操作":
				return true
			}
		}
	}
	return false
}

// sessionExpired 检查两个消息字段中的会话失效提示，避免将临期提醒当成已过期。
func sessionExpired(message, msg string) bool {
	if loginError(message) || loginError(msg) {
		return true
	}
	relogin := reloginRequired(message) || reloginRequired(msg)
	return relogin && !expiryWarning(message) && !expiryWarning(msg)
}

type Session struct {
	DeviceID string   `json:"deviceId"`
	ID       string   `json:"sessionId"`
	WebID    string   `json:"webId,omitempty"`
	Expiry   *float64 `json:"expireTime_ms"`
}

// expired 按本地毫秒时间戳判断会话是否到期。未提供到期时间时由上游判定。
func (s Session) expired() bool {
	return s.Expiry != nil && *s.Expiry <= float64(time.Now().UnixMilli())
}

const maxSessionSize = 1 << 20

// foldSessionRune 为会话字段名和失效提示中的等价字符选取统一值，例如 ſ 和 S。
func foldSessionRune(r rune) rune {
	first := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		first = min(first, next)
	}
	return first
}

// ReadSession 校验并读取普通会话文件，拒绝重复字段及无效标识。
// 文件不存在时仅在内存中生成设备标识，首次成功保存时才写入磁盘。
func ReadSession(path string) (Session, error) {
	f, _, err := openSessionFile(path, os.O_RDONLY)
	if err != nil {
		return Session{}, err
	}
	if f == nil {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return Session{}, err
		}
		id[6] = id[6]&15 | 64
		id[8] = id[8]&63 | 128
		return Session{DeviceID: hex.EncodeToString(id[:])}, nil
	}
	b, err := readSessionData(f)
	if err := errors.Join(err, f.Close()); err != nil {
		return Session{}, err
	}
	invalid := errors.New("会话文件格式无效")
	fields, ok := decode(b).(map[string]any)
	if !ok {
		return Session{}, invalid
	}
	// 复用已解析的对象，顶层字段按 encoding/json 的大小写规则匹配与查重。
	var s Session
	ids := map[string]*string{"DEVICEID": &s.DeviceID, "SESSIONID": &s.ID, "WEBID": &s.WebID}
	seen := map[string]bool{}
	for key, value := range fields {
		name := strings.Map(foldSessionRune, key)
		if seen[name] {
			return Session{}, invalid
		}
		seen[name] = true
		if value == nil {
			continue
		}
		if id := ids[name]; id != nil {
			text, ok := value.(string)
			if !ok || strings.TrimSpace(text) != text {
				return Session{}, invalid
			}
			*id = text
		} else if name == "EXPIRETIME_MS" {
			n, ok := value.(json.Number)
			if !ok {
				return Session{}, invalid
			}
			expiry, err := n.Float64()
			if err != nil {
				return Session{}, invalid
			}
			s.Expiry = &expiry
		}
	}
	if s.DeviceID == "" {
		return Session{}, invalid
	}
	return s, nil
}

// openSessionFile 按本次操作打开普通文件，返回核对后的文件身份。文件不存在时返回 nil。
func openSessionFile(path string, flag int) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("会话路径不是普通文件")
	}
	if info.Size() > maxSessionSize {
		return nil, nil, errors.New("会话文件过大")
	}
	f, err := os.OpenFile(path, flag, 0)
	if err != nil {
		return nil, nil, err
	}
	opened, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !os.SameFile(info, opened) {
		f.Close()
		return nil, nil, errors.New("会话文件已变更")
	}
	return f, opened, nil
}

// readSessionData 限制实际读取的字节数，防止文件在打开后继续增大。
func readSessionData(f *os.File) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(f, maxSessionSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSessionSize {
		return nil, errors.New("会话文件过大")
	}
	return data, nil
}

// writeSession 从头写入，完整写入后才截掉旧尾部，保留挂载文件的身份和权限。
func writeSession(f *os.File, src io.Reader, size int64) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.CopyN(f, src, size); err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		return err
	}
	return f.Sync()
}

// save 在系统临时目录暂存新会话，再原地写回，避免跨挂载重命名和在配置目录创建临时文件。
func (s Session) save(path string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if len(data)+1 > maxSessionSize {
		return errors.New("会话文件过大")
	}
	tmp, err := os.CreateTemp("", ".session-*")
	// scratch 或只读根文件系统可能没有可写的 /tmp。显式指定的 TMPDIR 始终优先。
	if err != nil && runtime.GOOS == "linux" && os.Getenv("TMPDIR") == "" {
		tmp, err = os.CreateTemp("/dev/shm", ".session-*")
	}
	if err != nil {
		return err
	}
	// Linux 可在写入凭据前删除临时文件名，异常退出后也不会留下会话副本。
	if runtime.GOOS == "linux" {
		if err := os.Remove(tmp.Name()); err != nil {
			tmp.Close()
			return err
		}
	} else {
		defer os.Remove(tmp.Name())
	}
	defer tmp.Close()
	data = append(data, '\n')
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	size := int64(len(data))
	return updateSessionFile(path, io.NewSectionReader(tmp, 0, size), size)
}

// updateSessionFile 首次保存时独占创建文件。已有文件原地更新，写回失败时尽量恢复原内容。
func updateSessionFile(path string, src io.Reader, size int64) error {
	f, info, err := openSessionFile(path, os.O_RDWR)
	if err != nil {
		return err
	}
	if f == nil {
		f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		created, err := f.Stat()
		if err == nil {
			err = writeSession(f, src, size)
		}
		if err = errors.Join(err, f.Close()); err != nil {
			// 只清理本次创建的文件，避免误删已被其他进程替换的路径。
			current, _ := os.Lstat(path)
			if os.SameFile(created, current) {
				err = errors.Join(err, os.Remove(path))
			}
		}
		return err
	}
	original, err := readSessionData(f)
	if err != nil {
		f.Close()
		return err
	}
	if err = writeSession(f, src, size); err != nil {
		return errors.Join(err, writeSession(f, bytes.NewReader(original), int64(len(original))), f.Close())
	}
	if err = f.Close(); err != nil {
		return errors.Join(err, restoreSessionFile(path, info, original))
	}
	return nil
}

// restoreSessionFile 处理关闭时才报告的写入错误，只尝试恢复本次更新的文件。
func restoreSessionFile(path string, info os.FileInfo, original []byte) error {
	f, current, err := openSessionFile(path, os.O_WRONLY)
	if err != nil {
		return err
	}
	if f == nil {
		return os.ErrNotExist
	}
	if !os.SameFile(info, current) {
		f.Close()
		return errors.New("会话文件已变更")
	}
	return errors.Join(writeSession(f, bytes.NewReader(original), int64(len(original))), f.Close())
}

// LoadSession 准备会话目录并读取本地会话。
func LoadSession(dir string) (string, Session, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", Session{}, err
	}
	path := filepath.Join(dir, "session.json")
	s, err := ReadSession(path)
	return path, s, err
}

type client struct {
	session    Session
	http       *http.Client
	mu         sync.Mutex
	cached     []Door
	validUntil time.Time
	refreshing *refresh
	invalid    bool
}

type refresh struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

// newClient 为一个会话创建上游客户端，禁止跟随重定向重复提交请求。
func newClient(s Session, transport http.RoundTripper) *client {
	return &client{session: s, http: &http.Client{
		Transport: transport, Timeout: 15 * time.Second,
		// 保留原始重定向响应。
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// active 根据本地会话标识、到期时间和已知失效状态判断是否已登录。
func (c *client) active() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session.ID != "" && !c.session.expired() && !c.invalid
}

// invalidate 使当前会话及其门禁缓存失效。
func (c *client) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.invalidateLocked()
}

// env 读取非空环境变量，变量缺失或值为空时返回默认值。
func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// query 按键名排序并编码请求参数，按上游签名规则保留冒号。
func query(v url.Values) string {
	return strings.ReplaceAll(v.Encode(), "%3A", ":")
}

// post 向 fields 写入随机数、时间戳、版本和大写签名，再按接口要求发送请求。
// 签名使用排序后的字段和会话令牌，令牌不作为 token 参数发送。
func (c *client) post(ctx context.Context, endpoint string, fields map[string]any) (any, error) {
	s := c.session
	if s.expired() {
		return nil, expired
	}
	n, err := rand.Int(rand.Reader, big.NewInt(100000))
	if err != nil {
		return nil, failed
	}
	fields["nonce"] = fmt.Sprintf("%05d", n)
	fields["timestamp"] = time.Now().UnixMilli()
	fields["version"] = env("QINLIN_VERSION", "5.2.6")
	v := url.Values{}
	for k, f := range fields {
		v.Set(k, fmt.Sprint(f))
	}
	v.Set("token", s.ID)
	signature := fmt.Sprintf("%X", md5.Sum([]byte(query(v)+"&key=qiAnlPinP")))
	v.Del("token")
	v.Set("sign", signature)
	fields["sign"] = signature

	var body bytes.Buffer
	params := url.Values{"sessionId": {s.ID}}
	contentType := "application/json; charset=utf-8"
	switch endpoint {
	case "open/doorcontrol/v2/open":
		v.Set("sessionId", s.ID)
		params = v
	case "app/user/v2/queryUserDoorByCacheNew":
		w := multipart.NewWriter(&body)
		for k := range v {
			if err := w.WriteField(k, v.Get(k)); err != nil {
				return nil, failed
			}
		}
		if err := w.Close(); err != nil {
			return nil, failed
		}
		contentType = w.FormDataContentType()
	default:
		if err := json.NewEncoder(&body).Encode(fields); err != nil {
			return nil, failed
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+endpoint+"?"+query(params), &body)
	if err != nil {
		return nil, failed
	}
	req.Header.Set("Content-Type", contentType)
	c.headers(req)
	return c.send(req)
}

// headers 为上游请求设置公共请求头，直接写入以保留协议规定的小写键名。
func (c *client) headers(req *http.Request) {
	req.Header.Set("User-Agent", "Dart/3.8 (dart:io)")
	req.Header["openid"] = []string{c.session.DeviceID}
	req.Header["qplatform"] = []string{"0"}
	req.Header["qversioncode"] = []string{env("QINLIN_VERSION_CODE", "3146")}
	req.Header["qchannel"] = []string{env("QINLIN_CHANNEL", "google")}
	req.Header["qvendor"] = []string{env("QINLIN_VENDOR", "linux")}
}

// send 发送业务请求，将 HTTP 401 视为会话失效，仅对 2xx 响应继续检查业务状态。
func (c *client) send(req *http.Request) (any, error) {
	if req.Context().Err() != nil {
		return nil, failed
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, failed
	}
	defer res.Body.Close()
	if res.StatusCode == 401 {
		return nil, expired
	}
	if res.StatusCode/100 != 2 {
		return nil, failed
	}
	result, err := readResult(res.Body)
	if err != nil {
		return nil, failed
	}
	return checkResult(result)
}

// readResult 读取不超过 1 MiB 的 JSON 对象，分别报告读取失败、正文过大和格式异常。
func readResult(body io.Reader) (map[string]any, error) {
	const limit = 1 << 20
	b, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, responseTooLarge
	}
	result, ok := decode(b).(map[string]any)
	if !ok {
		return nil, invalidResponse
	}
	return result, nil
}

// checkResult 优先识别会话失效，确认所有已提供的业务状态均表示成功后返回解码的 data。
func checkResult(result map[string]any) (any, error) {
	code, hasCode := result["code"]
	number, _ := code.(json.Number)
	num, parseErr := strconv.Atoi(number.String())
	if num == 401 || sessionExpired(field(result, "message"), field(result, "msg")) {
		return nil, expired
	}
	success, hasSuccess := result["success"]
	if hasSuccess && success != true {
		return nil, failed
	}
	if hasCode && (parseErr != nil || (num != 0 && num/100 != 2)) {
		return nil, failed
	}
	if !hasCode && !hasSuccess {
		return nil, failed
	}
	return normalize(result["data"]), nil
}

// decode 解析单个 UTF-8 JSON 值，保留数字原文。输入无效或值为 null 时返回 nil。
func decode(b []byte) any {
	if !utf8.Valid(b) {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, err := decodeValue(d, 0)
	if err != nil {
		return nil
	}
	if _, err = d.Token(); err != io.EOF {
		return nil
	}
	return v
}

// decodeValue 递归读取 JSON 并限制嵌套深度，拒绝同一对象内重复的键，防止状态或编号被覆盖。
func decodeValue(d *json.Decoder, depth int) (any, error) {
	if depth > 128 {
		return nil, failed
	}
	tok, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		obj := make(map[string]any)
		for d.More() {
			k, err := d.Token()
			key, ok := k.(string)
			if err != nil || !ok {
				return nil, failed
			}
			if _, duplicate := obj[key]; duplicate {
				return nil, failed
			}
			value, err := decodeValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			obj[key] = value
		}
		if end, err := d.Token(); err != nil || end != json.Delim('}') {
			return nil, failed
		}
		return obj, nil
	case json.Delim('['):
		var list []any
		for d.More() {
			item, err := decodeValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, item)
		}
		if end, err := d.Token(); err != nil || end != json.Delim(']') {
			return nil, failed
		}
		return list, nil
	default:
		return tok, nil
	}
}

// normalize 解码以大括号或方括号开头的嵌套 JSON 字符串，其他值原样返回。
func normalize(v any) any {
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
			return decode([]byte(s))
		}
	}
	return v
}

// records 遍历指定编号字段对应的记录，校验分组归属并接受显式空列表。
// 校验可能在调用 visit 后失败，调用方应在出错时丢弃已收集的结果。
func records(data any, key, communityID string, visit func(map[string]any)) error {
	var walk func(any, int, bool) (bool, error)
	// 返回当前分支是否包含有效记录或允许的空集合。列表中的无效项会使整批解析失败。
	walk = func(v any, depth int, collection bool) (bool, error) {
		if depth > 64 {
			return false, failed
		}
		found := false
		switch x := normalize(v).(type) {
		case nil:
			// A failed nested decode must not silently drop part of a list.
			if v != nil {
				return false, failed
			}
		case map[string]any:
			if _, present := x[key]; present {
				if strings.TrimSpace(field(x, key)) == "" {
					return false, failed
				}
				found = true
				visit(x)
			}
			for k, child := range x {
				var list bool
				switch k {
				case "communityId", "doorControlId", "communityName", "doorControlName", "doorName", "name":
					// IDs and display names are scalar fields, even when they start with '['.
					continue
				case "rows", "list", "items", "records", "data", "groups":
					list = true
				case "doors":
					list = key == "doorControlId"
				}
				ok, err := walk(child, depth+1, list)
				if err != nil {
					return false, err
				}
				found = found || ok
			}
			// Check the door and every enclosing group against the queried community.
			if found && communityID != "" {
				if _, present := x["communityId"]; present && field(x, "communityId") != communityID {
					return false, failed
				}
			}
		case []any:
			found = collection && len(x) == 0
			missing := false
			for _, child := range x {
				ok, err := walk(child, depth+1, collection)
				if err != nil {
					return false, err
				}
				missing = missing || !ok
				found = found || ok
			}
			if missing && found {
				return false, failed
			}
		}
		if collection && !found {
			return false, failed
		}
		return found, nil
	}
	_, err := walk(data, 0, true)
	return err
}

// field 按给定顺序查找首个非空字符串或数字，按原文返回以保留大整数精度。
func field(m map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if v != "" {
				return v
			}
		case json.Number:
			return v.String()
		}
	}
	return ""
}

type Door struct {
	Community     string `json:"communityId"`
	ID            string `json:"doorControlId"`
	CommunityName string `json:"communityName"`
	Name          string `json:"doorName"`
}

// doorBatch 并发查询一批小区并按输入顺序返回结果，错误中优先报告会话失效。
func (c *client) doorBatch(ctx context.Context, batch []string) ([]any, error) {
	results := make([]any, len(batch))
	errs := make([]error, len(batch))
	var wg sync.WaitGroup
	for i, id := range batch {
		wg.Add(1)
		// 每个小区只写入自己的结果和错误位置，等待全部完成后再统一读取。
		go func() {
			defer wg.Done()
			results[i], errs[i] = c.post(ctx, "app/user/v2/queryUserDoorByCacheNew", map[string]any{"communityId": id})
		}()
	}
	wg.Wait()
	var err error
	for _, e := range errs {
		if e == expired {
			return nil, expired
		}
		if e != nil {
			err = e
		}
	}
	return results, err
}

// doors 分批查询各小区的门禁，按两项编号去重后生成有序列表。任一批失败时丢弃全部结果。
func (c *client) doors(ctx context.Context) ([]Door, error) {
	data, err := c.post(ctx, "app/user/v2/communityInfo", map[string]any{"method": "communityInfo"})
	if err != nil {
		return nil, err
	}
	communities := map[string]string{}
	// 合并重复的小区编号，保留第一个非空名称。
	err = records(data, "communityId", "", func(m map[string]any) {
		if id := field(m, "communityId"); communities[id] == "" {
			communities[id] = field(m, "communityName", "name")
		}
	})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(communities))
	for id := range communities {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	unique := map[[2]string]Door{}
	// Bound both concurrent requests and buffered responses.
	const parallel = 3
	for len(ids) > 0 {
		batch := ids[:min(parallel, len(ids))]
		ids = ids[len(batch):]
		results, err := c.doorBatch(ctx, batch)
		if err != nil {
			return nil, err
		}
		for i, id := range batch {
			name := communities[id]
			// 补齐缺失的显示名称，并用两个原始编号共同标识一扇门。
			err = records(results[i], "doorControlId", id, func(m map[string]any) {
				door := field(m, "doorControlId")
				cname := field(m, "communityName")
				if cname == "" {
					cname = name
				}
				title := field(m, "doorControlName", "doorName", "name")
				if title == "" {
					title = "门禁 " + door
				}
				unique[[2]string{id, door}] = Door{id, door, cname, title}
			})
			if err != nil {
				return nil, err
			}
		}
	}
	doors := make([]Door, 0, len(unique))
	for _, d := range unique {
		doors = append(doors, d)
	}
	// 先按小区名和门禁名排序，同名时依次使用两个编号确定顺序。
	sort.Slice(doors, func(i, j int) bool {
		a, b := doors[i], doors[j]
		if a.CommunityName != b.CommunityName {
			return a.CommunityName < b.CommunityName
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Community != b.Community {
			return a.Community < b.Community
		}
		return a.ID < b.ID
	})
	return doors, nil
}

// open 提交一次网络开门指令。仅在业务成功且 openDoorState 为数字 1 时返回成功。
func (c *client) open(ctx context.Context, id, door string) error {
	data, err := c.post(ctx, "open/doorcontrol/v2/open", map[string]any{"appChannel": 1, "communityId": id, "doorControlId": door})
	if err == expired {
		c.invalidate()
		return expired
	}
	m, _ := data.(map[string]any)
	if err != nil || m["openDoorState"] != json.Number("1") {
		return uncertain
	}
	return nil
}

// invalidateLocked 将会话标记为失效，清空缓存并取消在途刷新，防止旧结果重新写入。
// 调用方必须持有 c.mu。
func (c *client) invalidateLocked() {
	if c.refreshing != nil {
		c.refreshing.cancel()
	}
	c.invalid = true
	c.cached = nil
	c.validUntil = time.Time{}
}

// refreshDoors 在锁外查询门禁，写入结果前复查会话有效性，最后通知所有等待者。
func (c *client) refreshDoors(ctx context.Context, f *refresh) {
	defer f.cancel()
	doors, err := c.doors(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == expired || c.invalid || c.session.expired() {
		c.invalidateLocked()
		err = expired
	} else if err == nil {
		c.cached = doors
		c.validUntil = time.Now().Add(5 * time.Minute)
	}
	f.err = err
	c.refreshing = nil
	close(f.done)
}

// load 返回有效缓存，未命中时发起或等待同一次刷新。
// 调用方可以独立取消等待，刷新任务保留自己的超时限制。
func (c *client) load(ctx context.Context) ([]Door, string, error) {
	if ctx.Err() != nil {
		return nil, "-", failed
	}
	c.mu.Lock()
	if c.invalid || c.session.expired() {
		c.invalidateLocked()
		c.mu.Unlock()
		return nil, "-", expired
	}
	if time.Now().Before(c.validUntil) {
		doors := c.cached
		c.mu.Unlock()
		return doors, "hit", nil
	}
	cache := "wait"
	f := c.refreshing
	if f == nil {
		cache = "miss"
		// A single waiter may disconnect while other requests still need the list.
		refreshCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		f = &refresh{done: make(chan struct{}), cancel: cancel}
		c.refreshing = f
		go c.refreshDoors(refreshCtx, f)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, cache, failed
	case <-f.done:
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.invalid || c.session.expired() {
			c.invalidateLocked()
			return nil, cache, expired
		}
		return c.cached, cache, f.err
	}
}

// Protocol constants shared with the Android client.
const (
	smsAppID     = "gbDjIZQSOpCMX49P"
	smsAppSecret = "OKFoQ9MmNXQtcyXROo4PnaFkfDPTHuDg"
	mobileAESKey = "FBC213C4C7BEEBD2AA4EDBF0F681C41B"
)

// encryptMobile 按上游协议将 11 位手机号填充为一个 AES 分组，返回大写十六进制密文。
func encryptMobile(phone string) string {
	key, err := hex.DecodeString(mobileAESKey)
	if err != nil || len(key) != 16 || len(phone) != 11 {
		return ""
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return ""
	}
	data := append([]byte(phone), 5, 5, 5, 5, 5)
	block.Encrypt(data, data)
	return fmt.Sprintf("%X", data)
}

// digits 只接受 ASCII 数字，保留手机号和验证码的前导零。
func digits(s string) bool {
	for i := range s {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

var smsWait = errors.New("wait")

// smsFailure 将短信请求及响应读取错误转换为本地日志类别，避免记录原始传输错误中的敏感信息。
func smsFailure(err error) error {
	var networkErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return errors.New("sms_canceled")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &networkErr) && networkErr.Timeout():
		return errors.New("sms_timeout")
	case err == responseTooLarge:
		return errors.New("sms_too_large")
	case err == invalidResponse:
		return errors.New("sms_response")
	default:
		return errors.New("sms_network")
	}
}

// sms 签名并提交一次短信申请，将网关限流映射为 smsWait。成功仅表示网关受理。
func (c *client) sms(ctx context.Context, phone string) error {
	n, err := rand.Int(rand.Reader, big.NewInt(10000))
	if err != nil {
		return failed
	}
	nonce := fmt.Sprintf("%04d", n)
	ts := fmt.Sprint(time.Now().UnixMilli())
	plain := fmt.Sprintf("appid=%s&mobile=%s&nonce=%s&timestamp=%s&version=v2&appsecret=%s", smsAppID, phone, nonce, ts, smsAppSecret)
	body, _ := json.Marshal(map[string]string{"mobile": phone})
	req, err := http.NewRequestWithContext(ctx, "POST", "https://gateway2.qinlinkeji.com/member/sms/sendSecurityCode", bytes.NewReader(body))
	if err != nil {
		return failed
	}
	c.headers(req)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header["appid"] = []string{smsAppID}
	req.Header["version"] = []string{"v2"}
	req.Header["nonce"] = []string{nonce}
	req.Header["timestamp"] = []string{ts}
	req.Header["sign"] = []string{fmt.Sprintf("%X", md5.Sum([]byte(plain)))}
	if err := ctx.Err(); err != nil {
		return smsFailure(err)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return smsFailure(err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusTooManyRequests {
		return smsWait
	}
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("sms_http_%d", res.StatusCode)
	}
	result, err := readResult(res.Body)
	if err != nil {
		return smsFailure(err)
	}
	// Only accept string success codes alongside an explicit SMS success flag.
	if code, ok := result["code"].(string); ok && result["success"] == true && (code == "0" || code == "200") {
		result["code"] = json.Number(code)
	}
	if _, err := checkResult(result); err != nil {
		return errors.New("sms_rejected")
	}
	return nil
}

// loginID 从登录响应中提取会话标识，优先采用 sessionId 或 sessionID，缺失时才使用 token。
// 结构损坏、嵌套过深或所选标识存在冲突时返回空串。
func loginID(data any) string {
	var session, token string
	tokenConflict := false
	var walk func(any, int) bool
	// 遍历所有分支并分别收集会话标识和备用令牌，避免依赖字段遍历顺序。
	walk = func(value any, depth int) bool {
		if depth > 12 {
			return false
		}
		switch v := normalize(value).(type) {
		case nil:
			// Only a literal null is harmless. A failed nested decode may hide an ID.
			return value == nil
		case map[string]any:
			for k, item := range v {
				switch k {
				case "sessionId", "sessionID", "token":
					if k == "token" && (item == nil || item == "") {
						continue
					}
					id := field(v, k)
					if id == "" || id != strings.TrimSpace(id) || strings.HasPrefix(id, "{") || strings.HasPrefix(id, "[") {
						return false
					}
					if k == "token" {
						tokenConflict = tokenConflict || token != "" && token != id
						token = id
						continue
					}
					if session != "" && session != id {
						return false
					}
					session = id
				default:
					if !walk(item, depth+1) {
						return false
					}
				}
			}
		case []any:
			for _, item := range v {
				if !walk(item, depth+1) {
					return false
				}
			}
		}
		return true
	}
	if !walk(data, 0) {
		return ""
	}
	if session != "" {
		return session
	}
	if tokenConflict {
		return ""
	}
	return token
}

// sessionManager 管理当前亲邻会话和待验证的短信凭据，调用方串行处理登录变更。
type sessionManager struct {
	path           string
	current        *client
	phone          string
	challenge      string
	lastSMSAttempt time.Time
	sent           time.Time
	attempts       int
}

// newSessionManager 用启动时读到的会话建立首个客户端。
func newSessionManager(path string, s Session, transport http.RoundTripper) *sessionManager {
	return &sessionManager{path: path, current: newClient(s, transport)}
}

// guestSession 在退出、申请短信和登录时仅保留设备标识。
func (m *sessionManager) guestSession() Session {
	return Session{DeviceID: m.current.session.DeviceID}
}

func (m *sessionManager) guest() *client {
	return &client{session: m.guestSession(), http: m.current.http}
}

// replace 先持久化新会话，成功后取消旧刷新并切换客户端。调用方须独占会话。
func (m *sessionManager) replace(s Session) error {
	if err := s.save(m.path); err != nil {
		return err
	}
	m.current.invalidate()
	m.current = &client{session: s, http: m.current.http}
	m.phone, m.challenge = "", ""
	return nil
}

var (
	smsConfig   = errors.New("sms_config")
	smsNonce    = errors.New("sms nonce")
	invalidCode = errors.New("invalid_code")
)

// requestSMS 限制申请频率，仅在上游受理后替换当前验证凭据。
func (m *sessionManager) requestSMS(ctx context.Context, phone string) error {
	if encryptMobile(phone) == "" {
		return smsConfig
	}
	if time.Since(m.lastSMSAttempt) < time.Minute {
		return smsWait
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return smsNonce
	}
	if err := ctx.Err(); err != nil {
		return smsFailure(err)
	}
	// 失败的重发计入冷却期，同时保留上一次有效的验证码和尝试次数。
	m.lastSMSAttempt = time.Now()
	if err := m.guest().sms(ctx, phone); err != nil {
		return err
	}
	m.sent, m.phone, m.attempts = time.Now(), phone, 0
	m.challenge = hex.EncodeToString(nonce[:])
	return nil
}

// login 核对短信凭据并提交一次登录请求，返回待保存的会话。
func (m *sessionManager) login(ctx context.Context, phone, code, challenge string) (Session, error) {
	encrypted := encryptMobile(phone)
	if encrypted == "" {
		return Session{}, smsConfig
	}
	if m.challenge == "" || !hmac.Equal([]byte(challenge), []byte(m.challenge)) ||
		len(code) < 4 || len(code) > 8 || !digits(code) || phone != m.phone || time.Since(m.sent) >= 5*time.Minute || m.attempts >= 3 {
		return Session{}, invalidCode
	}
	m.attempts++
	c := m.guest()
	data, err := c.post(ctx, "app/v1/login", map[string]any{"mobile": encrypted, "smsCode": code, "appChannel": 1})
	if err != nil {
		return Session{}, err
	}
	// 上游复用会话编号时仍要区分连续两次登录。
	s := c.session
	s.WebID = m.challenge
	m.phone, m.challenge = "", ""
	s.ID = loginID(data)
	if s.ID == "" {
		return Session{}, failed
	}
	return s, nil
}
