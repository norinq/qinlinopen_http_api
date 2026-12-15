package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"qinlinopen_http_api/internal/qinlin"
)

func apiToken(sessionID string) string {
	if token := strings.TrimSpace(os.Getenv("QINLIN_API_TOKEN")); token != "" {
		return token
	}
	// Keep the local bearer token separate from the upstream credential.
	mac := hmac.New(sha256.New, []byte(sessionID))
	mac.Write([]byte("qinlinopen_http_api/bearer/v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func main() {
	log.SetOutput(os.Stdout)
	printToken := flag.Bool("print-api-token", false, "输出当前 API 令牌并退出")
	flag.Parse()
	info, err := os.Lstat("session.json")
	if err != nil || !info.Mode().IsRegular() {
		log.Fatal("工作目录需要普通文件 session.json")
	}
	b, err := os.ReadFile("session.json")
	var session qinlin.Session
	if err != nil || json.Unmarshal(b, &session) != nil || session.ID == "" || session.DeviceID == "" {
		log.Fatal("session.json 无效，请提供包含 deviceId 和 sessionId 的有效会话文件")
	}
	token := apiToken(session.ID)
	if *printToken {
		fmt.Println(token)
		return
	}
	addr := os.Getenv("QINLIN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	srv := &http.Server{
		Addr:           addr,
		Handler:        qinlin.NewHandler(session, token, nil),
		ReadTimeout:    5 * time.Second,
		WriteTimeout:   30 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 16384,
		ErrorLog:       log.Default(),
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		log.Printf("亲邻 HTTP API 监听 %s", addr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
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
