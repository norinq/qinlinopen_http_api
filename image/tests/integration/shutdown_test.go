//go:build linux

package main

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestService 只编译一次服务，验证配置目录和进程退出。
func TestService(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "qinlin")
	build := exec.Command("go", "build", "-C", "../../src", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}

	// 等待监听后发送 SIGTERM，确认进程在超时前正常退出。
	t.Run("Shutdown", func(t *testing.T) {
		dir := t.TempDir()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "-config", "config")
		cmd.Dir = dir
		cmd.Env = []string{"QINLIN_ADDR=127.0.0.1:0"}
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
		if info, err := os.Stat(filepath.Join(dir, "config")); err != nil || !info.IsDir() {
			t.Error("missing configured session directory")
		}
		if err = cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Error(err)
		}
		if err = cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	})
}
