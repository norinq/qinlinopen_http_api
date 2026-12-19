//go:build linux

package integration

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// buildService 将服务编译到测试专用临时目录，返回目录和可执行文件路径。
func buildService(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "qinlin")
	build := exec.Command("go", "build", "-o", bin, "../..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	return dir, bin
}

// TestDefaultToken 验证默认令牌随会话变化、同一会话可重复生成，并且显式令牌优先。
func TestDefaultToken(t *testing.T) {
	dir, bin := buildService(t)
	// 写入指定测试会话，在独立进程中读取该会话与环境配置对应的令牌。
	read := func(id, env string) string {
		t.Helper()
		b, err := json.Marshal(map[string]string{"deviceId": "device", "sessionId": id})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "session.json"), b, 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "-print-api-token")
		cmd.Dir = dir
		cmd.Env = []string{"QINLIN_API_TOKEN=" + env}
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(string(out), "\n")
	}
	token := read("session-one", "")
	if b, err := hex.DecodeString(token); err != nil || len(b) != 32 {
		t.Fatal("invalid default token format")
	}
	if token != read("session-one", "  ") || token == read("session-two", "") {
		t.Fatal("default token must follow the session")
	}
	if read("session-one", " custom ") != "custom" {
		t.Fatal("explicit token did not take precedence")
	}
}

// TestConfigDir 验证相对配置路径以进程工作目录为基准，且与指向同一目录的绝对路径等效。
func TestConfigDir(t *testing.T) {
	dir, bin := buildService(t)
	work := filepath.Join(dir, "image")
	config := filepath.Join(dir, "config")
	for _, path := range []string{work, config} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(config, "session.json"), []byte(`{"deviceId":"test","sessionId":"test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../config", config} {
		cmd := exec.Command(bin, "-config", path, "-print-api-token")
		cmd.Dir = work
		cmd.Env = []string{"QINLIN_API_TOKEN=test"}
		if out, err := cmd.Output(); err != nil || string(out) != "test\n" {
			t.Fatalf("config %q: failed to load session: %v", path, err)
		}
	}
}

// TestShutdown 等待临时服务开始监听，发送 SIGTERM 并确认进程在超时前正常退出。
func TestShutdown(t *testing.T) {
	dir, bin := buildService(t)
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(`{"deviceId":"test","sessionId":"test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = dir
	cmd.Env = []string{"QINLIN_API_TOKEN=test", "QINLIN_ADDR=127.0.0.1:0"}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || !strings.Contains(line, "127.0.0.1:") || strings.Contains(line, "127.0.0.1:0") {
		cancel()
		cmd.Wait()
		t.Fatal(line, err)
	}
	if err = cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Error(err)
	}
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}
