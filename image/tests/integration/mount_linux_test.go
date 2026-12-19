package integration

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"qinlinopen_http_api/internal/qinlin"
)

// TestSessionBindMounts 验证读写挂载整个目录时可以申请短信，单独挂载会话文件时须在本地拒绝申请。
func TestSessionBindMounts(t *testing.T) {
	// Keep the mounts in a child namespace. They disappear before the parent
	// cleans up the temporary directory, including when an assertion fails.
	root := os.Getenv("QINLIN_TEST_MOUNT_DIR")
	if root == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSessionBindMounts$", "-test.v")
		cmd.Env = append(os.Environ(), "QINLIN_TEST_MOUNT_DIR="+t.TempDir())
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		}
		out, err := cmd.CombinedOutput()
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSPC) {
			t.Skipf("isolated mounts unavailable: %v", err)
		}
		if err != nil {
			t.Fatalf("mount checks: %v\n%s", err, out)
		}
		if strings.Contains(string(out), "--- SKIP:") {
			t.Skip(string(out))
		}
		return
	}

	dir, err := os.MkdirTemp(root, "config-")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session.json")
	if err := os.WriteFile(path, []byte(`{"deviceId":"test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, target := range []string{dir, path} {
		if err := syscall.Mount(target, target, "", syscall.MS_BIND, ""); err != nil {
			if err == syscall.EPERM || err == syscall.EACCES {
				t.Skipf("bind mounts unavailable: %v", err)
			}
			t.Fatal(err)
		}
		s, err := qinlin.ReadSession(path)
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		// 固定测试令牌并统计模拟网关调用，确认只读模式不会发出短信请求。
		h := qinlin.NewWeb(path, s, func(string) string { return "test" }, transportFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return response("null")
		}))
		status := webRequest(h, ctx, "status", "", nil, "")
		sms := webRequest(h, ctx, "sms", smsBody, nil, "")
		if target == dir {
			if !strings.Contains(status.Body.String(), `"readOnly":false`) || sms.Code != 200 || calls != 1 {
				t.Errorf("directory mount: %s sms=%d calls=%d", status.Body, sms.Code, calls)
			}
		} else if !strings.Contains(status.Body.String(), `"readOnly":true`) || sms.Code != 403 || calls != 0 {
			t.Errorf("file mount: %s sms=%d calls=%d", status.Body, sms.Code, calls)
		}
	}
}
