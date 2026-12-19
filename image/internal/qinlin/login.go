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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
)

const maxSessionSize = 1 << 20

// foldSessionRune 按 encoding/json 的大小写折叠规则为等价字符选取统一值，例如 ſ 和 S。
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

// linuxMountID 读取已打开文件的 Linux 挂载 ID，用于区分设备号相同的绑定挂载。读取失败时返回空串。
func linuxMountID(f *os.File) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if id, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			return strings.TrimSpace(id)
		}
	}
	return ""
}

// sessionReadOnly 在启动时检查会话文件的写权限，并尝试在同目录创建和删除临时文件。
// Linux 无法原子替换单独挂载的文件。已有文件与临时文件的挂载 ID 不同或无法读取时按只读处理。
func sessionReadOnly(path string) bool {
	dir := filepath.Dir(path)
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm()&0222 == 0 {
		return true
	}
	var sessionMount string
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0222 == 0 {
			return true
		}
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return true
		}
		if runtime.GOOS == "linux" {
			sessionMount = linuxMountID(f)
		}
		if f.Close() != nil || (runtime.GOOS == "linux" && sessionMount == "") {
			return true
		}
	} else if !os.IsNotExist(err) {
		return true
	}
	f, err := os.CreateTemp(dir, ".session-*")
	if err != nil {
		return true
	}
	differentMount := sessionMount != "" && linuxMountID(f) != sessionMount
	err = f.Close()
	return os.Remove(f.Name()) != nil || err != nil || differentMount
}

// save 检查目标文件及写入大小，将新会话写入同目录临时文件，同步并关闭后再原子替换。
func (s Session) save(path string) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("会话路径不是普通文件")
		}
		if info.Mode().Perm()&0222 == 0 {
			return errors.New("会话文件只读")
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
	for k, v := range map[string]string{"appid": smsAppID, "version": "v2", "nonce": nonce, "timestamp": ts, "sign": fmt.Sprintf("%X", md5.Sum([]byte(plain)))} {
		req.Header[k] = []string{v}
	}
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
