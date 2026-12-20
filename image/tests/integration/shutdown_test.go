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
		reader := bufio.NewScanner(stdout)
		if !reader.Scan() || !strings.HasSuffix(reader.Text(), " version=v0.0.3") {
			t.Errorf("unexpected version line: %s", reader.Text())
		}
		if err = cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Error(err)
		}
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			t.Error(err)
		}
		addresses := make(map[netip.Addr]bool)
		for _, a := range addrs {
			if prefix, err := netip.ParsePrefix(a.String()); err == nil && !prefix.Addr().IsUnspecified() {
				addresses[prefix.Addr().Unmap()] = false
			}
		}
		var port uint16
		var previous string
		for reader.Scan() {
			_, addr, _ := strings.Cut(reader.Text(), " listen ")
			endpoint, err := netip.ParseAddrPort(addr)
			ip := endpoint.Addr()
			if ip.Is6() && ip.IsLinkLocalUnicast() && ip.Zone() == "" {
				t.Errorf("missing IPv6 zone: %s", addr)
			}
			_, known := addresses[ip.WithZone("")]
			if err != nil || !known || ip.String() <= previous || endpoint.Port() == 0 || (port != 0 && port != endpoint.Port()) {
				t.Errorf("unexpected listen line: %s", reader.Text())
				break
			}
			port = endpoint.Port()
			previous = ip.String()
			addresses[ip.WithZone("")] = true
		}
		for ip, seen := range addresses {
			if !seen {
				t.Errorf("missing listen address: %s", ip)
			}
		}
		if info, err := os.Stat(filepath.Join(dir, "config")); err != nil || !info.IsDir() {
			t.Error("missing configured session directory")
		}
		if err = reader.Err(); err != nil {
			t.Error(err)
		}
		if err = cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	})
}
