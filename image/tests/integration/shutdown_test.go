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

func TestDefaultToken(t *testing.T) {
	dir, bin := buildService(t)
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
