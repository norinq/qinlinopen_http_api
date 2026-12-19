package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// main 读取本地会话，按命令行选项输出令牌或启动 HTTP 服务并等待退出信号。
func main() {
	log.SetOutput(os.Stdout)
	configDir := flag.String("config", ".", "存放 session.json 的目录")
	printToken := flag.Bool("print-api-token", false, "输出当前 API 令牌并退出")
	flag.Parse()
	sessionPath, session, err := LoadSession(*configDir, !*printToken)
	if err != nil {
		log.Fatal(err)
	}
	if *printToken {
		if session.ID == "" {
			log.Fatal("请先登录")
		}
		fmt.Println(APIToken(session.ID))
		return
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
