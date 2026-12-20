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
	"slices"
	"strconv"
	"syscall"
	"time"
)

const version = "v0.0.3"

// Dockerfile 通过链接参数把镜像内的默认端口设为 80。
var defaultHTTPPort = "8080"

// logListen 在通配监听成功后列出当前网络命名空间的地址，端口取自实际监听器。
func logListen(addr net.Addr) {
	log.Printf("version=%s", version)
	_, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		log.Printf("listen %s", addr)
		return
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		log.Printf("获取网卡地址失败: %v", err)
	}
	var ips []string
	for _, iface := range interfaces {
		addrs, err := iface.Addrs()
		if err != nil {
			log.Printf("获取网卡 %s 地址失败: %v", iface.Name, err)
			continue
		}
		for _, a := range addrs {
			network, ok := a.(*net.IPNet)
			if !ok || network.IP.IsUnspecified() {
				continue
			}
			ip := network.IP.String()
			// 不同链路上可以有相同的 IPv6 链路本地地址。
			if network.IP.To4() == nil && network.IP.IsLinkLocalUnicast() {
				ip += "%" + iface.Name
			}
			ips = append(ips, ip)
		}
	}
	if len(ips) == 0 {
		log.Printf("listen %s", addr)
		return
	}
	slices.Sort(ips)
	for _, ip := range slices.Compact(ips) {
		log.Printf("listen %s", net.JoinHostPort(ip, port))
	}
}

// main 读取本地会话，启动 HTTP 服务并等待退出信号。
func main() {
	log.SetOutput(os.Stdout)
	// 本地未指定 -config 时使用进程工作目录。镜像入口传入 -config /config，
	// docker-compose-web.yml 将宿主机项目下的 config/ 挂载到 /config。
	configDir := flag.String("config", ".", "存放 session.json 的目录")
	flag.Parse()
	port := env("HTTP_PORT", defaultHTTPPort)
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		log.Fatal("HTTP_PORT 必须是 0 到 65535 之间的整数")
	}
	sessionPath, session, err := LoadSession(*configDir)
	if err != nil {
		log.Fatalf("读取 session.json 失败，%v", err)
	}
	addr := ":" + port
	srv := NewHTTPServer(addr, sessionPath, session)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	logListen(listener.Addr())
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
