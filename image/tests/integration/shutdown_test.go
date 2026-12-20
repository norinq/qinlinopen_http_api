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

	// 读取失败时在标准输出说明原因，不能把已有文件当作首次登录或输出文件内容。
	t.Run("SessionReadError", func(t *testing.T) {
		for _, tc := range []struct {
			name, data, cause string
			mode              os.FileMode
		}{
			{"invalid", `{"deviceId":"private-device","sessionId":`, "格式", 0600},
			{"unreadable", `{"deviceId":"private-device"}`, "permission denied", 0000},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, "session.json")
				if err := os.WriteFile(path, []byte(tc.data), tc.mode); err != nil {
					t.Fatal(err)
				}
				if tc.mode == 0 {
					if f, err := os.Open(path); err == nil {
						f.Close()
						t.Skip("process can read files without permission bits")
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, bin)
				cmd.Dir = dir
				cmd.Env = []string{"HTTP_PORT=0"}
				out, err := cmd.Output()
				line := string(out)
				if err == nil || ctx.Err() != nil || !strings.Contains(line, "读取 session.json 失败") ||
					!strings.Contains(line, tc.cause) || strings.Contains(line, "private-device") || strings.Contains(line, " listen ") {
					t.Fatalf("unexpected startup result: %v %q", err, line)
				}
				if err := os.Chmod(path, 0600); err != nil {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(path); err != nil || string(data) != tc.data {
					t.Fatal("read failure changed session")
				}
			})
		}
	})

	// 保留当前用户身份，在独立网络中验证本机编译的默认端口。
	t.Run("DefaultPort", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin)
		cmd.Dir = t.TempDir()
		cmd.Env = []string{}
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			if os.IsPermission(err) {
				t.Skipf("isolated network unavailable: %v", err)
			}
			t.Fatal(err)
		}
		reader := bufio.NewScanner(stdout)
		if !reader.Scan() || !strings.Contains(reader.Text(), " version=") || !reader.Scan() ||
			!strings.Contains(reader.Text(), " listen ") || !strings.HasSuffix(reader.Text(), ":8080") {
			t.Errorf("expected default HTTP port 8080, got %s", reader.Text())
		}
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Error(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	})

	// HTTP_PORT 只接收端口号。
	t.Run("InvalidPort", func(t *testing.T) {
		for _, value := range []string{"127.0.0.1:80", ":80", "http", "-1", "65536"} {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			cmd := exec.CommandContext(ctx, bin)
			cmd.Dir = t.TempDir()
			cmd.Env = []string{"HTTP_PORT=" + value}
			out, err := cmd.CombinedOutput()
			cancel()
			if err == nil || !strings.Contains(string(out), "HTTP_PORT") {
				t.Fatalf("unexpected result for HTTP_PORT=%q: %v %s", value, err, out)
			}
		}
	})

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
