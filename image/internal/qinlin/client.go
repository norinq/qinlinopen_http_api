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
	expired    = errors.New("session_expired")
	failed     = errors.New("upstream_error")
	uncertain  = errors.New("open_unconfirmed")
	loginError = regexp.MustCompile(`(?i)未登[录陆]|(登[录陆]|会话)\s*(状态|态|信息|凭证|时间|令牌|授权)?\s*(已|已经)?\s*(过期|失效|超时)` +
		`|not logged|session([ _-]*(id|token))?[ _-]+((has|is)[ _-]+)?(expired|invalid)\b`)
	relogin       = regexp.MustCompile(`重新登[录陆]`)
	expiryWarning = regexp.MustCompile(`(将|快要|未|还没)[^，。,\n]{0,12}(过期|到期|失效|超时)`)
)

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

func (s Session) expired() bool {
	return s.Expiry != nil && *s.Expiry <= float64(time.Now().UnixMilli())
}

type client struct {
	session Session
	http    *http.Client
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func query(v url.Values) string {
	return strings.ReplaceAll(v.Encode(), "%3A", ":")
}

// The protocol signs sorted form fields and uses an uppercase digest.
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
	const limit = 1 << 20
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(b) > limit {
		return nil, failed
	}
	result, ok := decode(b).(map[string]any)
	if !ok {
		return nil, failed
	}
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

// Decoder.Decode would silently keep the last occurrence of a status or ID.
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

func normalize(v any) any {
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
			return decode([]byte(s))
		}
	}
	return v
}

// A valid list must contain recognized records or an explicit empty collection.
func records(data any, key, communityID string, visit func(map[string]any)) error {
	var walk func(any, int, bool) (bool, error)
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

func (c *client) doorBatch(ctx context.Context, batch []string) ([]any, error) {
	results := make([]any, len(batch))
	errs := make([]error, len(batch))
	var wg sync.WaitGroup
	for i, id := range batch {
		wg.Add(1)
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

func (c *client) doors(ctx context.Context) ([]Door, error) {
	data, err := c.post(ctx, "app/user/v2/communityInfo", map[string]any{"method": "communityInfo"})
	if err != nil {
		return nil, err
	}
	communities := map[string]string{}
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
