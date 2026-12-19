package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"qinlinopen_http_api/internal/qinlin"
)

// apiToken 优先使用 QINLIN_API_TOKEN，去除首尾空白后为空时从会话 ID 派生令牌。
func apiToken(sessionID string) string {
	if token := strings.TrimSpace(os.Getenv("QINLIN_API_TOKEN")); token != "" {
		return token
	}
	// Keep the local bearer token separate from the upstream credential.
	mac := hmac.New(sha256.New, []byte(sessionID))
	mac.Write([]byte("qinlinopen_http_api/bearer/v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// main 读取本地会话，按命令行选项输出令牌或启动 HTTP 服务并等待退出信号。
func main() {
	log.SetOutput(os.Stdout)
	configDir := flag.String("config", ".", "存放 session.json 的目录")
	printToken := flag.Bool("print-api-token", false, "输出当前 API 令牌并退出")
	flag.Parse()
	if !*printToken {
		if err := os.MkdirAll(*configDir, 0700); err != nil {
			log.Fatal(err)
		}
	}
	sessionPath := filepath.Join(*configDir, "session.json")
	session, err := qinlin.ReadSession(sessionPath)
	if err != nil {
		log.Fatal(err)
	}
	if *printToken {
		if session.ID == "" {
			log.Fatal("请先登录")
		}
		fmt.Println(apiToken(session.ID))
		return
	}
	addr := os.Getenv("QINLIN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	srv := &http.Server{
		Addr:           addr,
		Handler:        qinlin.NewWeb(sessionPath, session, apiToken, nil),
		ReadTimeout:    5 * time.Second,
		WriteTimeout:   30 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 16384,
		ErrorLog:       log.Default(),
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("亲邻 HTTP API 监听 %s", listener.Addr())
	// 在后台处理请求，让主协程收到退出信号后可以等待在途请求结束。
	go func() {
		if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		log.Print("服务关闭超时，请核实门状态")
	}
}
