# 亲邻 HTTP 服务设计

Go 模块根目录为 `image/`，运行入口为 `image/main.go`。Go 服务使用已有的亲邻会话，提供授权门禁查询和单次网络开门。旧客户端的完整交互流程、会话创建、短信登录协议及回归用例见[交互客户端功能归档](CLIENT.md)。

## 启动与部署

在项目根目录使用 Go 1.22 或更高版本构建。运行时只需要可执行文件、系统根证书、有效会话文件。

```sh
CGO_ENABLED=0 go build -C image -trimpath -ldflags="-s -w" -o ../qinlinopen_http_api .
token="$(./qinlinopen_http_api -print-api-token)"
export QINLIN_ADDR=127.0.0.1:8080
./qinlinopen_http_api
```

未设置 `QINLIN_API_TOKEN` 或其值仅含空白时，服务使用 `sessionId` 作为 HMAC-SHA256 密钥，以 `qinlinopen_http_api/bearer/v1` 为消息，生成 64 位十六进制默认令牌。相同会话重启后令牌不变，更换会话 ID 后客户端需重新获取令牌。显式配置非空的 `QINLIN_API_TOKEN` 优先，生产环境建议使用独立随机令牌。

`-print-api-token` 读取当前环境和会话文件，向标准输出写入有效配置的令牌后退出。只在可信终端使用。上例将令牌保存到调用方的 shell 变量 `token` 中。正常启动不会打印令牌，也不会写入文件。

服务默认监听回环地址，向标准输出写日志。入站 HTTP 由反向代理终止 TLS，向亲邻发出的请求使用 HTTPS。代理应禁用开门请求重试，避免记录授权头和会话信息。

程序启动时读取工作目录的普通文件 `session.json` 一次，拒绝符号链接。文件包含非空字符串 `deviceId`、`sessionId` 和可选的毫秒时间戳 `expireTime_ms`。建议文件权限为 0600。服务不创建、改写、自动续期或重新加载会话。首次使用需自行提供本人账号的有效会话。失效后更换会话并重启进程。若使用单文件绑定挂载，原子替换宿主机文件后应重建容器以使用新文件。

容器构建固定使用 `golang:1.27.5`，先运行离线测试与 go vet，再静态编译。镜像使用多阶段构建，运行层基于 `scratch`，仅包含程序和 CA 根证书。镜像不包含会话文件。下例可选传入环境变量，并以会话文件所有者的身份运行。

```sh
docker build -t qinlin-api ./image
docker run --rm --name qinlin-api \
  --user "$(id -u):$(id -g)" -p 127.0.0.1:8080:8080 \
  -e QINLIN_API_TOKEN -v "$PWD/session.json:/app/session.json:ro" qinlin-api
```

## 目录与 Compose

- `image/` 包含 Go 模块、入口、`internal/`、`tests/`、Dockerfile 和 `.dockerignore`。本地构建、Compose 和 GitHub Actions 均以此目录为构建上下文。根目录的 `session.json` 仅在运行时使用。
- `image/Dockerfile` 在构建机原生平台执行测试和静态检查，再交叉编译到目标平台。运行阶段使用非 root 用户。
- `docker/docker-compose-testing.yml` 使用只读根文件系统，并将项目根目录已有的普通文件 `session.json` 只读挂载到容器。没有该文件时不会自动创建目录。宿主机绑定 127.0.0.1，端口由 `QINLIN_PORT` 指定，默认 8080。默认 UID 和 GID 均为 65532。对于权限为 0600 的文件，使用其所有者的 UID 和 GID。

在 Linux 项目根目录中执行以下命令，令牌环境变量可选。Compose 测试服务使用实际会话，启动本身不会发送开门请求。

```sh
export QINLIN_UID="$(stat -c %u session.json)"
export QINLIN_GID="$(stat -c %g session.json)"
docker compose -f docker/docker-compose-testing.yml up -d --build
token="$(docker compose -f docker/docker-compose-testing.yml run --rm -T qinlin -print-api-token)"
docker compose -f docker/docker-compose-testing.yml down
```

## GitHub Actions 与 GHCR

- `.github/workflows/check_go.yaml` 在推送分支、创建或更新 PR 以及发布前执行。检查 Go 代码格式、静态分析、竞态、Dockerfile、Compose 和多架构构建。使用临时过期会话启动 AMD64 容器，验证会话失效响应。无需配置真实会话和业务令牌。
- `.github/workflows/review_pr.yaml` 在 PR 中用 actionlint 检查工作流，并检查合并结果中的空白错误。
- `.github/workflows/build.yaml` 每天 UTC 00:00（北京时间 08:00）从默认分支运行，也可手动运行或推送 `v*` 标签触发。只有默认分支和 `v*` 标签可在检查通过后发布。发布复用 `norinq/workflow-docker` 的 `build_image.yaml`，固定工作流版本并检出经过检查的提交 SHA。普通分支推送和 PR 不发布。
- 镜像发布到 `ghcr.io/<owner>/<repository>`，支持 `linux/amd64`、`linux/arm64`、`linux/arm/v7`。每次发布生成 `sha-<完整提交哈希>`，默认分支更新 `latest`，版本标签保留原名，例如 `v1.0.0`。发布任务使用 GitHub 自动提供的 `GITHUB_TOKEN`，仓库需启用 Actions 并允许写入目标 GHCR 包。流程仅发布镜像，不连接部署主机。

## 接口约定

两个接口均要求 `Authorization: Bearer <有效令牌>`。访问令牌与亲邻的 `sessionId` 分开管理。响应禁止缓存。

| 方法与路径 | 输入 | 成功响应示例 |
| --- | --- | --- |
| GET /doors | 无 | `{"doors":[{"communityId":"42","doorControlId":"7","communityName":"示例小区","doorName":"南门"}]}` |
| POST /open | JSON 对象 `{"communityId":"42","doorControlId":"7"}` | `{"opened":true}` |

ID 使用字符串以保留整数精度。开门请求体上限为 4096 字节，拒绝未知字段、空 ID 和多个 JSON 值。服务按小区和门禁 ID 的组合核对账号列表。每个进程同时只处理一次开门，完成后再次调用会产生新指令。

| HTTP 状态 | error | 调用方处理 |
| --- | --- | --- |
| 401 | unauthorized | 检查本地 API 令牌 |
| 400 | invalid_door | 检查 JSON 和两个字符串 ID |
| 404 | door_not_found | 核对账号门禁列表及缓存时间 |
| 409 | open_in_progress | 已有开门请求执行中，先确认门状态 |
| 502 | session_expired | 更换有效亲邻会话并重启 |
| 502 | upstream_error | 获取列表失败，检查网络和上游服务 |
| 502 | open_unconfirmed | 未确认开门成功，先核实现场状态，避免重复发送 |

## 请求生命周期

- `image/internal/qinlin/api.go` 负责鉴权、输入检查和并发控制。首次查询或开门按需获取门禁列表，成功后缓存 5 分钟，最长不超过本地会话到期时间。授权变化可能延迟反映到列表，最终授权由上游判断。
- `image/internal/qinlin/client.go` 负责上游签名、HTTP 请求及响应解析。缓存命中时开门只调用一次上游开门接口。未单独探测会话。只有上游业务成功且状态为数字 1 才返回成功，实际门状态仍需现场确认。
- 上游单次请求超时 15 秒，每次入站处理的上下文超时 20 秒。收到 SIGTERM 或中断信号后最多等待 25 秒以结束在途请求。真实时延受缓存和上游网络影响。

## 上游响应和缓存

- HTTP 401、业务码 401 或明确的会话失效消息优先处理。进程清空门禁列表并保持会话失效状态，直到更换会话并重启。正在进行的刷新无法恢复已失效的缓存。
- 至少需要一个业务状态字段。存在 `success` 时必须为布尔真，存在 `code` 时必须为整数 0 或 200 至 299。开门结果还要求 `openDoorState` 为数字 1。状态矛盾时不会报告成功。
- 小区按 ID 排序，每批最多并发查询 3 个。顶层数组和 `rows`、`list`、`items`、`records`、`data` 中的显式空数组可缓存。列表损坏、列表项无法识别或任一小区查询失败时，整次刷新失败，不缓存部分结果。
- 并发请求共享一次刷新。网络查询期间不持有缓存锁，等待方可独立取消。刷新任务有独立的 20 秒超时，即使调用方断开也可继续完成列表查询。开门指令仍绑定原始请求，不会自动重试。
- 请求日志写入标准输出，记录方法、已知路径、状态码、耗时、缓存状态和上游错误类别。缓存状态包括命中、发起刷新、等待刷新和未使用。日志不记录请求头、查询串、请求体或上游响应。

从仓库根目录运行 `go test -C image -race ./...` 和 `go vet -C image ./...` 检查实现。详见[离线集成测试](../../image/tests/integration/readme.md)。
