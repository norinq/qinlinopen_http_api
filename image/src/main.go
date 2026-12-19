package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// main 读取本地会话，启动 HTTP 服务并等待退出信号。
func main() {
	log.SetOutput(os.Stdout)
	configDir := flag.String("config", ".", "存放 session.json 的目录")
	flag.Parse()
	sessionPath, session, err := LoadSession(*configDir)
	if err != nil {
		log.Fatal(err)
	}
	addr := os.Getenv("QINLIN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	srv := NewHTTPServer(addr, sessionPath, session)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("亲邻 HTTP API 监听 %s，未启用本地访问认证，请限制访问范围", listener.Addr())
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
