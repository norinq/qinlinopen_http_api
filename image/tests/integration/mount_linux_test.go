package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestSessionAccessOnDemand 检查启动、状态查询和申请短信都不会以写方式打开会话。
func TestSessionAccessOnDemand(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.json")
	if err := os.WriteFile(path, []byte(`{"deviceId":"device"}`), 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Skipf("inotify unavailable: %v", err)
	}
	defer syscall.Close(fd)
	if _, err := syscall.InotifyAddWatch(fd, path, syscall.IN_CLOSE_WRITE); err != nil {
		t.Fatal(err)
	}
	_, s, err := LoadSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	h := NewWeb(path, s, loginTransport{&fake{t: t}})
	if w := webRequest(h, ctx, "status", "", nil, ""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	sms := webRequest(h, ctx, "sms", smsBody, nil, "")
	if sms.Code != 200 || len(sms.Result().Cookies()) != 1 {
		t.Fatal(sms.Body)
	}
	var event [syscall.SizeofInotifyEvent]byte
	if n, err := syscall.Read(fd, event[:]); err != syscall.EAGAIN {
		t.Fatalf("unexpected write access before saving: n=%d err=%v", n, err)
	}
	// 用实际保存验证监听有效，避免没有捕获任何事件时误判为通过。
	if w := webRequest(h, ctx, "login", loginBody, sms.Result().Cookies()[0], ""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if n, err := syscall.Read(fd, event[:]); err != nil || n != len(event) {
		t.Fatalf("missing write event after login: n=%d err=%v", n, err)
	}
}

// TestSessionBindMounts 验证读写目录、单独挂载的可写文件，以及重新挂载为只读的文件。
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
	// 用户命名空间中重新挂载时必须保留受限标志。
	const readOnlyMount = syscall.MS_REMOUNT | syscall.MS_BIND | syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC
	for _, target := range []string{dir, path} {
		if err := syscall.Mount(target, target, "", syscall.MS_BIND, ""); err != nil {
			if err == syscall.EPERM || err == syscall.EACCES {
				t.Skipf("bind mounts unavailable: %v", err)
			}
			t.Fatal(err)
		}
		if target == path {
			// 将父目录重新挂载为只读，保留单文件的读写挂载。
			if err := syscall.Mount("", dir, "", readOnlyMount, ""); err != nil {
				t.Fatal(err)
			}
		}
		checkWritableSession(t, path)
	}
	if err := syscall.Mount("", path, "", readOnlyMount, ""); err != nil {
		t.Fatal(err)
	}
	checkReadOnlyLogin(t, path, syscall.EROFS.Error())
}
