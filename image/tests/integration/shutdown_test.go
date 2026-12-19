//go:build linux

package main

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

// TestService 只编译一次服务，分别用临时会话验证命令行选项和进程退出。
func TestService(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "qinlin")
	build := exec.Command("go", "build", "-C", "../../src", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}

	// 默认令牌跟随会话变化，显式令牌优先。两种配置目录写法应读取同一会话。
	t.Run("Token", func(t *testing.T) {
		dir := t.TempDir()
		work := filepath.Join(dir, "work")
		if err := os.Mkdir(work, 0700); err != nil {
			t.Fatal(err)
		}
		// 写入指定测试会话，在独立进程中读取该会话与环境配置对应的令牌。
		read := func(id, env, config string) string {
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
			if config != "" {
				cmd.Dir = work
				cmd.Args = append(cmd.Args, "-config", config)
			}
			cmd.Env = []string{"QINLIN_API_TOKEN=" + env}
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimSuffix(string(out), "\n")
		}
		token := read("session-one", "", "")
		if b, err := hex.DecodeString(token); err != nil || len(b) != 32 {
			t.Fatal("invalid default token format")
		}
		if token != read("session-one", "  ", "") || token == read("session-two", "", "") {
			t.Fatal("default token must follow the session")
		}
		if read("session-one", " custom ", "") != "custom" {
			t.Fatal("explicit token did not take precedence")
		}
		for _, path := range []string{"..", dir} {
			if read("session-one", "", path) != token {
				t.Fatalf("unexpected session for config %q", path)
			}
		}
	})

	// 等待监听后发送 SIGTERM，确认进程在超时前正常退出。
	t.Run("Shutdown", func(t *testing.T) {
		dir := t.TempDir()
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
	})
}
