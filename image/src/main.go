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
	"strconv"
	"syscall"
	"time"
)

// main 读取本地会话，启动 HTTP 服务并等待退出信号。
func main() {
	log.SetOutput(os.Stdout)
	configDir := flag.String("config", ".", "存放 session.json 的目录")
	flag.Parse()
	port := os.Getenv("HTTP_PORT")
	if port == "" {
		port = "8080"
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		log.Fatal("HTTP_PORT 必须是 0 到 65535 之间的整数")
	}
	sessionPath, session, err := LoadSession(*configDir)
	if err != nil {
		log.Fatal(err)
	}
	addr := ":" + port
	srv := NewHTTPServer(addr, sessionPath, session)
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
