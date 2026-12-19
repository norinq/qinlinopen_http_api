package qinlin

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const base = "https://mobileapi3.qinlinkeji.com/api/"

var (
	expired          = errors.New("session_expired")
	failed           = errors.New("upstream_error")
	uncertain        = errors.New("open_unconfirmed")
	invalidResponse  = errors.New("invalid response")
	responseTooLarge = errors.New("response too large")
	loginError       = regexp.MustCompile(`(?i)未登[录陆]|(登[录陆]|会话)\s*(状态|态|信息|凭证|时间|令牌|授权)?\s*(已|已经)?\s*(过期|失效|超时)` +
		`|not logged|session([ _-]*(id|token))?[ _-]+((has|is)[ _-]+)?(expired|invalid)\b`)
	relogin       = regexp.MustCompile(`重新登[录陆]`)
	expiryWarning = regexp.MustCompile(`(将|快要|未|还没)[^，。,\n]{0,12}(过期|到期|失效|超时)`)
)

// sessionExpired 检查两个消息字段中的会话失效提示，避免将临期提醒当成已过期。
func sessionExpired(message, msg string) bool {
	if loginError.MatchString(message) || loginError.MatchString(msg) {
		return true
	}
	// An expiry reminder may also ask the user to log in again.
	return (relogin.MatchString(message) || relogin.MatchString(msg)) &&
		!expiryWarning.MatchString(message) && !expiryWarning.MatchString(msg)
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

type client struct {
	session Session
	http    *http.Client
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

// headers 为上游请求设置设备标识、客户端版本和渠道等公共请求头。
func (c *client) headers(req *http.Request) {
	s := c.session
	req.Header.Set("User-Agent", "Dart/3.8 (dart:io)")
	for key, val := range map[string]string{
		"openid":       s.DeviceID,
		"qplatform":    "0",
		"qversioncode": env("QINLIN_VERSION_CODE", "3146"),
		"qchannel":     env("QINLIN_CHANNEL", "google"),
		"qvendor":      env("QINLIN_VENDOR", "linux"),
	} {
		req.Header[key] = []string{val}
	}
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
		return expired
	}
	m, _ := data.(map[string]any)
	if err != nil || m["openDoorState"] != json.Number("1") {
		return uncertain
	}
	return nil
}
