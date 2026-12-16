package qinlin

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

const maxSessionSize = 1 << 20

// Match encoding/json's case folding, including aliases such as ſ and S.
func foldSessionRune(r rune) rune {
	first := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		first = min(first, next)
	}
	return first
}

func ReadSession(path string) (Session, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		var id [16]byte
		if _, err = rand.Read(id[:]); err != nil {
			return Session{}, err
		}
		id[6] = id[6]&15 | 64
		id[8] = id[8]&63 | 128
		return Session{DeviceID: hex.EncodeToString(id[:])}, nil
	}
	invalid := errors.New("无法读取有效的普通会话文件")
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSessionSize {
		return Session{}, invalid
	}
	f, err := os.Open(path)
	if err != nil {
		return Session{}, invalid
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return Session{}, invalid
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSessionSize+1))
	if err != nil || len(b) > maxSessionSize {
		return Session{}, invalid
	}
	fields, ok := decode(b).(map[string]any)
	if !ok {
		return Session{}, invalid
	}
	// Struct unmarshalling also accepts case variants of the same key.
	seen := map[string]bool{}
	for key := range fields {
		name := strings.Map(foldSessionRune, key)
		if seen[name] {
			return Session{}, invalid
		}
		seen[name] = true
	}
	var s Session
	if json.Unmarshal(b, &s) != nil || strings.TrimSpace(s.DeviceID) == "" ||
		strings.TrimSpace(s.DeviceID) != s.DeviceID || strings.TrimSpace(s.ID) != s.ID {
		return Session{}, invalid
	}
	return s, nil
}

func (s Session) save(path string) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("会话路径不是普通文件")
		}
		if info.Size() > maxSessionSize {
			return errors.New("会话文件过大")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(data)+1 > maxSessionSize {
		return errors.New("会话文件过大")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".session-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// The upstream login protocol encrypts one padded block for an 11-digit mobile.
func encryptMobile(phone string) string {
	key, err := hex.DecodeString(os.Getenv("QINLIN_AES_KEY"))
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

func (c *client) sms(ctx context.Context, phone string) error {
	id, secret := os.Getenv("QINLIN_SMS_APP_ID"), os.Getenv("QINLIN_SMS_APP_SECRET")
	n, err := rand.Int(rand.Reader, big.NewInt(10000))
	if err != nil {
		return failed
	}
	nonce := fmt.Sprintf("%04d", n)
	ts := fmt.Sprint(time.Now().UnixMilli())
	plain := fmt.Sprintf("appid=%s&mobile=%s&nonce=%s&timestamp=%s&version=v2&appsecret=%s", id, phone, nonce, ts, secret)
	body, _ := json.Marshal(map[string]string{"mobile": phone})
	req, err := http.NewRequestWithContext(ctx, "POST", "https://gateway2.qinlinkeji.com/member/sms/sendSecurityCode", bytes.NewReader(body))
	if err != nil {
		return failed
	}
	c.headers(req)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	for k, v := range map[string]string{"appid": id, "version": "v2", "nonce": nonce, "timestamp": ts, "sign": fmt.Sprintf("%X", md5.Sum([]byte(plain)))} {
		req.Header[k] = []string{v}
	}
	_, err = c.send(req)
	return err
}

// Prefer explicit session IDs over generic tokens, regardless of map order.
// Never save an arbitrary account when the response contains conflicting IDs.
func loginID(data any) string {
	var session, token string
	tokenConflict := false
	var walk func(any, int) bool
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
