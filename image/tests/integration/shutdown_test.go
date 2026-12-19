//go:build linux

package main

import (
	"bufio"
	"context"
	"net"
	"net/netip"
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

	// 占用一个随机端口，确认服务确实尝试绑定 HTTP_PORT 指定的端口。
	t.Run("PortInUse", func(t *testing.T) {
		ln, err := net.Listen("tcp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		_, port, err := net.SplitHostPort(ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin)
		cmd.Dir = t.TempDir()
		cmd.Env = []string{"HTTP_PORT=" + port}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), ":"+port+": bind: address already in use") {
			t.Fatalf("expected bind failure on port %s, got %v %s", port, err, out)
		}
	})

	// 等待监听后发送 SIGTERM，确认进程在超时前正常退出。
	t.Run("Shutdown", func(t *testing.T) {
		dir := t.TempDir()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "-config", "config")
		cmd.Dir = dir
		cmd.Env = []string{"HTTP_PORT=0"}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(stdout).ReadString('\n')
		_, addr, _ := strings.Cut(line, "监听 ")
		endpoint, parseErr := netip.ParseAddrPort(strings.TrimSpace(addr))
		if err != nil || parseErr != nil || !endpoint.Addr().IsUnspecified() || endpoint.Port() == 0 {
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
