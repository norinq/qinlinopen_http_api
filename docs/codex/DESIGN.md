# 亲邻 HTTP 服务设计

Go 模块根目录为 `image/`，运行入口为 `image/main.go`。Go 服务支持网页短信登录、复用亲邻会话、查询授权门禁、单次网络开门和退出本地登录。旧客户端的完整交互流程、会话创建、短信登录协议及回归用例见[交互客户端功能归档](CLIENT.md)。

## 启动与部署

在项目根目录使用 Go 1.22 或更高版本直接运行服务。

```sh
go run -C image . -config ../config
```

`-config` 指定会话目录，默认使用当前工作目录。相对路径以程序工作目录为准，`-C image` 后的 `../config` 指向项目根目录下的 `config/`。启动时自动创建缺失的目录，登录和退出均在这里保存会话。首次网页登录使用原客户端内置的短信参数。也可以在项目根目录编译后运行。

```sh
CGO_ENABLED=0 go build -C image -trimpath -ldflags="-s -w" -o ../qinlinopen_http_api .
# 已登录后可在可信终端运行 ./qinlinopen_http_api -config config -print-api-token
export QINLIN_ADDR=127.0.0.1:8080
./qinlinopen_http_api -config config
```

未设置 `QINLIN_API_TOKEN` 或其值仅含空白时，服务使用 `sessionId` 作为 HMAC-SHA256 密钥，以 `qinlinopen_http_api/bearer/v1` 为消息，生成 64 位十六进制默认令牌。相同会话重启后令牌不变，更换会话 ID 后客户端需重新获取令牌。显式配置非空的 `QINLIN_API_TOKEN` 优先，生产环境建议使用独立随机令牌。

`-print-api-token` 读取当前环境和会话文件，向标准输出写入有效配置的令牌后退出。只在可信终端使用。正常启动不会打印令牌，也不会写入文件。

服务默认监听回环地址，绑定成功后向标准输出记录实际监听地址。入站 HTTP 由反向代理终止 TLS，向亲邻发出的请求使用 HTTPS。代理应禁用开门请求重试，避免记录授权头和会话信息。

## 网页与登录

访问根路径。Go 通过 `go:embed` 内嵌 HTML、CSS 和 JavaScript。入口和 `/assets/` 无账号数据，允许共享缓存 300 秒。Nginx 应对 `/web/`、`/doors`、`/open` 关闭代理缓存及自动重试，保留 no-store，覆盖设置 `X-Forwarded-Proto $scheme`。使用 HTTPS 和独立可信域名。单实例只管理一个亲邻账号，无会话时可申请短信并绑定账号，务必通过代理限制可信访问范围并限流，不要直接暴露给公众。

程序读取配置目录的 `session.json`。缺少文件时在内存生成设备标识，拒绝超过 1 MiB 的文件、重复字段、空白设备标识、标识首尾空白及符号链接。顶层字段按 Go JSON 结构体解码使用的 Unicode 大小写折叠规则查重，避免同一字段被覆盖。保存时拒绝覆盖非普通文件、无写权限位的文件或超过 1 MiB 的已有文件，新写入的内容也不得超过 1 MiB，临时文件同步成功后再原子替换。可写模式下，缺少 sessionId、已过期或已知失效时显示手机号登录。有效性首先依据本地状态，门禁列表或操作返回明确失效时切换到登录页。无主动探测、续期或外部文件热加载。

启动时检查会话文件和目录的写权限。对已有文件以写模式打开，不截断、不写入。通过在同目录创建并删除空临时文件检查目录能否写入。在 Linux 上，已有会话文件还需与临时文件位于同一挂载下。服务从 [`/proc/self/fdinfo`](https://man7.org/linux/man-pages/man5/proc_pid_fdinfo.5.html) 读取两者的 `mnt_id`。单独挂载的文件即使可写也无法通过重命名原子替换，因此挂载 ID 不同、无法读取或写权限检查失败时进入只读模式。普通请求不重复探测。调整挂载或权限后需重启服务。运行中若失去写权限，保存仍可能返回 `save_failed`。

网页请求携带 `X-Qinlin-Web: 1`。写请求只接受指定的 JSON 字段，字段名区分大小写且不能重复。授权成功的状态查询、登录和浏览器验证响应通过 `X-Qinlin-View` 返回本次登录的标识。每个标签页在内存中保存该值，调用 `/web/doors`、`/web/open` 和 `/web/logout` 时通过同名请求头传回。浏览器共享 Cookie 变更后，旧标签页缺少匹配的标识会收到 409 session_changed，需重新加载，不自动重放操作。原有 Bearer API 无此要求。

- `GET /web/status` 返回 `active`、`authorized` 和 `readOnly`。只读时隐藏短信登录和退出入口，禁止申请短信、提交验证码和退出本地会话，返回 403 `session_read_only`。退出前仍先校验授权和当前视图。有效会话仍可解锁、查询门禁及开门。已有会话的新浏览器在 `POST /web/unlock` 提交 token，通过后加载门禁。短信登录成功的浏览器自动获得权限。签名 Cookie 限定 /web/，有效期 30 天，启用 HttpOnly、SameSite=Strict，HTTPS 下启用 Secure。
- `POST /web/sms` 提交 phone，服务端每分钟最多申请一次。已取消的请求在更新限流时间前停止，调用短信网关前再次检查取消状态。网关请求失败仍计入一分钟限流，保留上一次成功申请的手机号、浏览器凭据、到期时间和已用验证次数。仅在网关确认受理后替换凭据并开始新的验证周期。
- `POST /web/login` 在申请短信的浏览器中提交相同 phone 和 4 至 8 位 code。服务端检查临时 HttpOnly Cookie，5 分钟内最多提交 3 次。等待短信网关响应时仍可查询登录状态。登录响应必须完整解析。优先采用 sessionId 或 sessionID，仅在两者都缺失时才使用 token。以 data 为第 0 层，遍历超过 12 层、嵌套 JSON 损坏、显式会话标识无效或所选优先级存在不同值时，返回 `login_failed`，保留原会话文件。每次网页登录将新的随机 webId 保存到会话文件并用于 Cookie 签名，防止上游会话 ID 复用时旧浏览器权限恢复。沿用[归档协议](CLIENT.md)，短信应用 ID、签名密钥和手机号加密密钥固定为 `image/internal/qinlin/login.go` 中的 Go 常量，不读取环境变量。手机号和验证码不写入会话文件。
- `GET /web/doors`、`POST /web/open` 校验浏览器权限后复用下方原有 API。首次加载多扇门时需手动选择。网页显示名称和编号时去除首尾空白并将连续空白合并为一个空格。重名或名称与其他门禁带编号的标签相同时，附上实际的小区和门禁编号。带编号的标签仍有重名时，全列表加上序号。确认框使用选项的完整文字。刷新和提交均使用原始的两个 ID，原门禁消失时要求重新选择。网页只在 opened 为布尔真时提示请求成功，结果不明时先核实门状态。刷新列表仍使用服务端的五分钟缓存。
- `POST /web/logout` 提交空对象，清除本服务共享的 sessionId 和过期时间，仅保留设备标识。所有浏览器和 API 随即失去当前会话，不撤销亲邻上游会话。登录或退出使用同目录 0600 临时文件原子替换，保存失败时保留原内存状态。更换会话后重建列表缓存和令牌。显式配置的 API 令牌在下次登录后仍生效。

两份 Compose 配置均使用 `ghcr.io/norinq/qinlinopen_http_api:latest`。首次部署前需在默认分支手动运行 BuildImage 或等待定时发布成功。普通分支推送只触发检查，推送版本标签不会更新 `latest`。

### 网页版容器部署

在项目根目录创建专用目录。如需复用现有会话，首次启动前将其安全复制为 `config/session.json`，权限 0600。内置参数随源码和镜像分发。如需更新这三项参数，请修改 Go 常量并重新构建。

```sh
mkdir -p -m 700 config
export QINLIN_UID="$(id -u)" QINLIN_GID="$(id -g)"
docker compose -f docker/docker-compose-web.yml up -d --pull always
# 已有会话时可在可信终端获取令牌
docker compose -f docker/docker-compose-web.yml exec qinlin /qinlin -print-api-token
```

打开 http://127.0.0.1:8080/ 。网页配置将项目根目录的 `config/` 读写挂载到容器工作目录 `/config`，容器根文件系统保持只读。登录和退出会原子替换 `/config/session.json`。如需短信登录，请读写挂载整个配置目录，确保运行用户对目录和已有的会话文件均有写权限。单独挂载 `session.json` 时，`:ro` 和 `:rw` 均只支持复用已有会话。

### 只读会话部署

容器构建固定使用 `golang:1.27.5`，先运行离线测试与 go vet，再静态编译。镜像使用多阶段构建，运行层基于 `scratch`，仅包含程序和 CA 根证书。镜像不包含会话文件。下例可选传入环境变量，并以会话文件所有者的身份运行。

```sh
docker build -t qinlin-api ./image
docker run --rm --name qinlin-api \
  --user "$(id -u):$(id -g)" -p 127.0.0.1:8080:8080 \
  -e QINLIN_API_TOKEN -v "$PWD/session.json:/app/session.json:ro" qinlin-api
```

## 目录与 Compose

- `image/` 包含 Go 模块、入口、`internal/`、`tests/`、Dockerfile 和 `.dockerignore`。本地构建和 GitHub Actions 均以此目录为构建上下文。根目录的 `session.json` 仅在运行时使用。
- `image/Dockerfile` 在构建机原生平台执行测试和静态检查，再交叉编译到目标平台。运行阶段使用非 root 用户。
- `docker/docker-compose-testing.yml` 使用只读根文件系统，并将项目根目录已有的普通文件 `session.json` 只读挂载到容器。没有该文件时不会自动创建目录。宿主机绑定 127.0.0.1，端口由 `QINLIN_PORT` 指定，默认 8080。默认 UID 和 GID 均为 65532。对于权限为 0600 的文件，使用其所有者的 UID 和 GID。

在 Linux 项目根目录中执行以下命令，令牌环境变量可选。Compose 测试服务使用实际会话，启动本身不会发送开门请求。

```sh
export QINLIN_UID="$(stat -c %u session.json)"
export QINLIN_GID="$(stat -c %g session.json)"
docker compose -f docker/docker-compose-testing.yml up -d --pull always
token="$(docker compose -f docker/docker-compose-testing.yml run --rm -T qinlin -print-api-token)"
docker compose -f docker/docker-compose-testing.yml down
```

## GitHub Actions 与 GHCR

- `.github/workflows/check_go.yaml` 在推送分支、创建或更新 PR 以及发布前执行。检查 Go 代码格式、静态分析、竞态、Dockerfile、Compose 和多架构构建。使用临时过期会话启动 AMD64 容器，验证会话失效响应。无需配置真实会话和业务令牌。
- `.github/workflows/review_pr.yaml` 在 PR 中用 actionlint 检查工作流，并检查合并结果中的空白错误。
- `.github/workflows/build.yaml` 每天 UTC 00:00（北京时间 08:00）从默认分支运行，也可手动运行或推送 `v*` 标签触发。只有默认分支和 `v*` 标签可在检查通过后发布。发布复用 `norinq/workflow-docker` 的 `build_image.yaml`，固定工作流版本并检出经过检查的提交 SHA。普通分支推送和 PR 不发布。
- 镜像发布到 `ghcr.io/norinq/qinlinopen_http_api`，支持 `linux/amd64`、`linux/arm64`、`linux/arm/v7`。每次发布生成 `sha-<完整提交哈希>`，默认分支更新 `latest`，版本标签保留原名，例如 `v1.0.0`。发布任务使用 GitHub 自动提供的 `GITHUB_TOKEN`，仓库需启用 Actions 并允许写入目标 GHCR 包。流程仅发布镜像，不连接部署主机。

## 接口约定

两个接口均要求 `Authorization: Bearer <有效令牌>`。访问令牌与亲邻的 `sessionId` 分开管理。响应禁止缓存。

| 方法与路径 | 输入 | 成功响应示例 |
| --- | --- | --- |
| GET /doors | 无 | `{"doors":[{"communityId":"42","doorControlId":"7","communityName":"示例小区","doorName":"南门"}]}` |
| POST /open | JSON 对象 `{"communityId":"42","doorControlId":"7"}` | `{"opened":true}` |

ID 使用字符串以保留整数精度。开门请求体上限为 4096 字节，拒绝重复字段、大小写不符的字段、未知字段、空白 ID 和多个 JSON 值。服务按小区和门禁 ID 的组合核对账号列表。每个进程同时只处理一次开门，完成后再次调用会产生新指令。

| HTTP 状态 | error | 调用方处理 |
| --- | --- | --- |
| 401 | unauthorized | 检查本地 API 令牌 |
| 400 | invalid_door | 检查 JSON 和两个字符串 ID |
| 404 | door_not_found | 核对账号门禁列表及缓存时间 |
| 409 | open_in_progress | 已有开门请求执行中，先确认门状态 |
| 502 | session_expired | 网页重新登录，或更换有效亲邻会话并重启 |
| 502 | upstream_error | 获取列表失败，检查网络和上游服务 |
| 502 | open_unconfirmed | 未确认开门成功，先核实现场状态，避免重复发送 |

## 请求生命周期

- `image/internal/qinlin/api.go` 负责鉴权、输入检查和并发控制。首次查询或开门按需获取门禁列表，成功后缓存 5 分钟，最长不超过本地会话到期时间。授权变化可能延迟反映到列表，最终授权由上游判断。
- `image/internal/qinlin/client.go` 负责上游签名、HTTP 请求及响应解析。缓存命中时开门只调用一次上游开门接口。未单独探测会话。只有上游业务成功且状态为数字 1 才返回成功，实际门状态仍需现场确认。
- 上游单次请求超时 15 秒，每次入站处理的上下文超时 20 秒。收到 SIGTERM 或中断信号后最多等待 25 秒以结束在途请求。真实时延受缓存和上游网络影响。

## 上游响应和缓存

- HTTP 401、业务码 401 或任一消息字段中的明确失效提示（如“登录令牌已失效”、“登录授权已过期”、`session ID expired` 和 `session token expired`）优先于业务成功和开门状态。进程清空门禁列表并保持会话失效状态，直到网页重新登录或外部更换会话并重启。正在进行的刷新无法恢复已失效的缓存。仅收到“登录态即将过期，请重新登录”等临期提醒时保留当前会话。
- 至少需要一个业务状态字段。存在 `success` 时必须为布尔真，存在 `code` 时必须为整数 0 或 200 至 299。仅短信发送接口在 `success` 明确为布尔真时也接受字符串 `"0"` 和 `"200"`。开门结果还要求 `openDoorState` 为数字 1。上游 JSON 和嵌套 JSON 字符串中的同名重复字段会导致相应对象解析失败。开门响应含冲突状态时返回 open_unconfirmed，不自动重试。
- 小区按 ID 排序，每批最多并发查询 3 个。顶层数组和 `rows`、`list`、`items`、`records`、`data`、`groups` 及门禁查询的 `doors` 列表允许显式空数组和嵌套空分组。名称和编号按普通字段读取。列表中的嵌套 JSON 字符串解析失败或含重复字段时，整次刷新失败。
- 门禁记录和各级所属分组中的 `communityId` 必须是与查询编号一致的字符串或数字。缺少该字段时沿用查询编号。小区编号冲突、列表中混有无法识别的记录或任一小区查询失败时，不缓存部分结果。
- 并发请求共享一次刷新。网络查询期间不持有缓存锁，等待方可独立取消。刷新任务有独立的 20 秒超时，即使调用方断开也可继续完成列表查询。会话失效、退出或替换时取消该会话的后台刷新。已取消的请求不再启动新查询，发送上游请求前再次检查取消状态。开门指令仍绑定原始请求，不会自动重试，已发出的请求无法撤回。
- 请求日志写入标准输出，记录方法、已知路径、状态码、耗时、缓存状态和上游错误类别。缓存状态包括命中、发起刷新、等待刷新和未使用。日志不记录请求头、查询串、请求体或上游响应正文。`/web/sms` 记录每次请求，`/web/login`、`/web/logout` 和 `/web/unlock` 记录失败请求。这些网页接口的日志仅包含方法、固定路径、状态码、耗时和本地错误类别。
- 短信请求在等待响应头或读取正文期间超时均记为 `sms_timeout`，另区分取消 `sms_canceled`、网络中断 `sms_network`、响应超过 1 MiB `sms_too_large`、格式异常 `sms_response`、上游 HTTP 错误和业务拒绝 `sms_rejected`。上游 HTTP 429 与本地限流均返回 429 `wait`。`GET /favicon.ico` 直接返回 204。

[网页集成测试](../../image/tests/integration/web_test.go) 的 `recordedSMSSuccess` 记录 2026-12-19 短信网关 HTTP 200 响应中观察到的四个字段。`TestSMSResponse` 和 `TestWebLifecycle` 通过模拟 HTTP 传输回放该响应，验证 `data: null` 时申请成功、登录 Cookie 和后续模拟登录流程。仅短信申请响应来自实测，登录与门禁响应仍为模拟数据。测试不请求真实网关。

从仓库根目录运行 `go test -C image -race ./...` 和 `go vet -C image ./...` 检查实现。详见[离线集成测试](../../image/tests/integration/readme.md)。

在 Linux 上运行 `go test -C image -count=1 -v -run '^TestSessionBindMounts$' ./tests/integration`，可在隔离的用户和挂载命名空间中验证读写目录和读写单文件挂载下的状态及模拟短信请求。环境禁止创建命名空间或绑定挂载时，该测试会跳过。

已安装 `google-chrome` 时，可在仓库根目录运行 `go test -C image -tags browser -count=1 -run '^(TestDoorLabels|TestReadOnlyPage)$' ./tests/integration`，使用模拟数据验证只读页面的登录和退出入口、有效会话的门禁面板，以及重名、名称含编号后缀及编号显示相同时的选择列表和确认框。测试自动取消确认。
