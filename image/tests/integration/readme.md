# Go 开门接口离线测试

在项目根目录使用 Go 1.22 或更高版本运行 `go test -C image -v ./tests/integration`。
支持竞态检测的环境可运行 `go test -C image -race ./...`。

测试通过模拟 HTTP 传输验证鉴权、门禁列表缓存、大整数 ID、开门签名、并发冲突、会话失效和结果不明时不重试。无需本地会话，不会访问真实门禁。

在 Linux 上使用 Go 1.27.5 可运行与镜像构建相同的完整测试。推荐在项目根目录执行 `go test -C image -race -shuffle=on -count=5 ./...`，然后执行 `go vet -C image ./...`。

- `review_test.go` 检查业务字段冲突、会话失效、损坏列表恢复、空列表缓存和日志脱敏。
- `timing_test.go` 使用 Go 1.25 起提供的模拟时钟，验证缓存过期、等待取消、超时、多小区并发和刷新期间会话失效。旧版本 Go 自动跳过该文件。
- `shutdown_test.go` 仅在 Linux 运行。测试构建临时服务，使用模拟会话和本机随机端口，检查所有网卡监听、指定端口冲突及 SIGTERM 退出状态。

浏览器回归测试需要 PATH 中有 `google-chrome`。在项目根目录执行 `go test -C image -tags browser -run "^TestSessionPageResponses$" -count=1 ./tests/integration`，可检查异常 API 响应、共享会话切换和退出失败的页面提示。测试使用本地模拟接口。
