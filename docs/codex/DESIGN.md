# 亲邻 HTTP 服务设计

应用和集成测试共用 `image/go.mod`，运行入口为 `image/src/main.go`。Go 服务支持手机号和验证码直接登录、复用亲邻会话、查询授权门禁、单次网络开门和退出本地登录。旧客户端的完整交互流程、会话创建、短信登录协议及回归用例见[交互客户端功能归档](CLIENT.md)。

## 启动与部署

在项目根目录使用 Go 1.22 或更高版本直接运行服务。

```sh
go run -C image/src . -config ../../config
```

`-config` 指定会话目录，默认使用当前工作目录。相对路径以程序工作目录为准，`-C image/src` 后的 `../../config` 指向项目根目录下的 `config/`。启动时自动创建缺失的目录，登录和退出均在这里保存会话。短信和登录接口使用原客户端内置的协议参数。也可以在项目根目录编译后运行。

```sh
CGO_ENABLED=0 go build -C image/src -trimpath -ldflags="-s -w" -o ../../qinlinopen_http_api .
./qinlinopen_http_api -config config
```

直接使用 `go run` 或上述 `go build` 命令时，默认访问 [本机服务（8080）](http://127.0.0.1:8080/)。`image/Dockerfile` 通过 [Go 链接参数](https://pkg.go.dev/cmd/link) `-X main.defaultHTTPPort=80` 将镜像中程序的默认端口设为 80，运行层保留 `ENV HTTP_PORT=80` 和 `EXPOSE 80`。即使清空环境变量，镜像内的程序仍默认监听 80。

非空的 `HTTP_PORT` 覆盖编译时默认值，只接收十进制端口号，不含 IP、冒号或协议。本机和容器都监听所有网卡。直接运行程序时，设为 0 可由系统分配空闲端口。两份 Compose 配置默认使用 80，通过同一个 `HTTP_PORT` 设置应用监听端口和宿主机回环地址上的发布端口，使用 1 到 65535 的固定端口。例如设置 `HTTP_PORT=18081` 后访问 `http://127.0.0.1:18081/`。使用 Kubernetes 自定义端口时同步调整 Service 的 `targetPort`，HTTPRoute 引用 Service 的 `port`。

镜像使用非 root 用户。若容器监听 80 时提示权限不足，请核对该网络命名空间的 [Linux 非特权端口起点](https://docs.kernel.org/networking/ip-sysctl.html#ip-variables)，可用 `HTTP_PORT` 指定允许监听的端口。

## 反向代理与访问控制

Go 服务不验证本地 API Token，已移除 `-print-api-token`、`QINLIN_API_TOKEN` 和 `/api/unlock`。任何可直连后端的调用方都能使用当前账号的门禁。两份 Compose 配置仅向宿主机回环地址发布端口。请限制容器网络访问，并在反向代理上保护网页、静态资源和全部 API。亲邻会话只由服务端保存和使用。

以下示例放在独立 HTTPS 站点的 Nginx server 中。将 `REPLACE_WITH_RANDOM_TOKEN` 换成高熵随机值，也可使用多级路径。访问入口以 `/` 结尾，例如 `/home/entry/`。代理把入口前缀去掉再转发，后端始终从 `/` 提供服务。网页使用相对地址，脚本和接口自动解析为 `/home/entry/assets/login.js` 和 `/home/entry/api/doors` 等路径。未传递入口前缀时，代理应将缺少末尾斜杠的入口重定向到带斜杠的地址。

网页仅负责展示和调用 API。服务端不再签发或读取网页和短信 Cookie，也不要求 `X-Qinlin-Web` 或 `X-Qinlin-View`。代理无需改写 Cookie 路径。所有入口共享同一个服务端会话，旧标签页的操作也会作用于当前账号。切换账号后请刷新其他页面。

以下 `proxy_pass` 使用 Compose 默认端口 80。代理本机直接运行的 Go 服务时请将后端地址改为 `http://127.0.0.1:8080/`。

```nginx
location ^~ /REPLACE_WITH_RANDOM_TOKEN/ {
    access_log off;
    proxy_pass http://127.0.0.1:80/;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header X-Forwarded-Prefix "";
    proxy_cache off;
    proxy_next_upstream off;
}
location / { return 404; }
```

脚本直接请求前缀下的 `api/doors` 或 `api/open?communityId=42&doorControlId=7`，无需 Authorization 头。后者会真实开门。路径凭据可能出现在浏览器历史、访问日志和监控中，勿公开链接，检查各层日志脱敏，泄露后更换前缀。网页响应使用 `Referrer-Policy: no-referrer`。避免其他站点或代理规则直接转发到后端。连接亲邻服务器仍使用 HTTPS。

### 可选的 X-Forwarded-Prefix

当网关把 `/gate` 和 `/gate/` 都转发为 `/` 时，可用 `X-Forwarded-Prefix: /gate` 告知服务外部目录。只有首页使用这个头。服务在 `<head>` 后插入 [同源 base 元素](https://developer.mozilla.org/en-US/docs/Web/HTML/Reference/Elements/base)，例如 `<base href="/gate/">`。浏览器据此解析 CSS、JS 和 fetch，地址栏无需重定向。仅动态首页使用 `base-uri 'self'`，保留其余 CSP 和 `no-referrer`。不改变 API 路由。无此头时保留原始静态首页。

只接受单个以斜杠开头的值，允许根路径、单级或多级目录以及一个末尾斜杠。目录段仅允许英文字母、数字、下划线、短横线和波浪号。空值、重复请求头、空段、点、百分号转义、查询串等均使首页返回 400。该限制只适用于使用此头的入口。

无需 Helm 时可使用 [HTTPRoute 示例](httproute.yaml)。示例只绑定 HTTPS 监听器，显式设置 `X-Forwarded-Proto: https`。Go 服务不依赖该请求头。示例未限制主机名，需在网关保护整个入口，避免直接暴露门禁 API。

以下 Helm 模板沿用两个 HTTPS 监听器和同命名空间 Service，假定 Service 端口为 80。将 `httpRoute.prefix` 设为带前导斜杠、不带末尾斜杠的路径字符串，如 `/home/REPLACE_WITH_RANDOM_TOKEN`。已有路由只需合并匹配条件和过滤器，保留已有的访问控制。使用 [RequestHeaderModifier.set](https://gateway-api.sigs.k8s.io/guides/user-guides/http-header-modifier/) 覆盖客户端值，结合 [URLRewrite](https://gateway-api.sigs.k8s.io/guides/user-guides/http-redirect-rewrite/) 去掉相同前缀。

```yaml
{{- $prefix := required "httpRoute.prefix is required" .Values.httpRoute.prefix }}
{{- if not (regexMatch "^(/[A-Za-z0-9_~-]+)+$" $prefix) }}
{{- fail "invalid httpRoute.prefix" }}
{{- end }}
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: {{ .Release.Name }}
spec:
  parentRefs:
    - name: main-gateway
      sectionName: https
    - name: main-gateway
      sectionName: https-ip
  rules:
    - matches:
        - path:
            type: PathPrefix
            value: {{ $prefix | quote }}
      filters:
        - type: RequestHeaderModifier
          requestHeaderModifier:
            set:
              - name: X-Forwarded-Prefix
                value: {{ $prefix | quote }}
              - name: X-Forwarded-Proto
                value: https
        - type: URLRewrite
          urlRewrite:
            path:
              type: ReplacePrefixMatch
              replacePrefixMatch: /
      backendRefs:
        - name: {{ .Release.Name }}
          port: 80
```

仅允许可信代理连接后端。不使用此功能的代理应删除客户端传来的同名头，以上 Nginx 示例用 [proxy_set_header 的空值](https://nginx.org/en/docs/http/ngx_http_proxy_module.html#proxy_set_header) 实现。前缀会出现在 HTTPRoute、请求头和动态首页正文中，限制资源读取权限，避免记录敏感信息。动态首页设置 `Cache-Control: no-store`，不返回 ETag 或 Last-Modified，首页按前缀声明 Vary。动态首页使用零修改时间调用 `http.ServeContent`，静态页的验证器不会触发 304。按 [RFC 9110 第 13.1 节](https://www.rfc-editor.org/rfc/rfc9110.html#section-13.1)，动态首页的 GET 和 HEAD 请求带 `If-None-Match: *` 时返回 304，带不匹配的 `If-Match` 时返回 412。关闭外层代理对首页的强制缓存，上线时清除旧缓存。旧网页中的根绝对路径不受 base 影响，需同时更新镜像及挂载的网页文件。

运行 `go test -C image -count=1 -run '^(TestForwardedPrefix|TestDirectLogin)$' ./tests/integration` 检查前缀、条件请求和直接登录。安装 google-chrome 后运行 `go test -C image -tags browser -count=1 -run '^TestBrowserSession$' ./tests/integration`，用模拟会话检查根路径、带末尾斜杠的子目录和使用前缀头且无末尾斜杠的入口。部署后分别检查两个监听器的 Accepted 和 ResolvedRefs，确认带或不带末尾斜杠都返回正确的 base，伪造同名头不会改变它，CSS、JS 和状态请求均带前缀。不要用开门接口探测。

## 网页与登录

访问根路径打开网页。Go 按需读取静态文件，编译时不内嵌网页。启动时优先使用可执行文件同级的 `web/` 目录，目录不存在时依次查找工作目录下的 `image/src/web/`、`src/web/` 和 `web/`。从仓库根目录、`image/` 或 `image/src/` 启动均可直接访问。单独部署二进制时，请将 [image/src/web/](../../image/src/web/) 整个目录复制到可执行文件旁，或由反向代理直接提供这些资源。文件缺失时相应页面返回 404，API 仍可独立使用。

| 访问路径 | 文件 | 浏览器与反向代理的缓存时间 |
| --- | --- | --- |
| `/` | `index.html` | 无前缀头时 `no-cache`，有前缀头时 `no-store` |
| `/assets/login.css?v=1` | `login.css` | 7 天 |
| `/assets/login.js?v=19` | `login.js` | 7 天 |

静态响应不含账号信息。服务只提供上述三个指定文件，使用 `Last-Modified` 和弱 `ETag` 支持条件请求，文件未修改时返回 304。弱 `ETag` 根据文件修改时间的纳秒值和字节数生成，浏览器回传时可区分同一秒内元数据不同的版本。替换等长文件时应更新修改时间。修改样式或脚本时同步更新 HTML 中对应的版本参数。反向代理缓存键应包含版本参数。静态资源压缩交给反向代理，Go 服务直接返回原始文件。

业务接口统一位于 `/api/`，响应使用 `Cache-Control: no-store`。Nginx 应保留完整的 `/api/` 前缀，关闭这些接口的代理缓存和自动重试。使用 HTTPS 和独立可信域名。单实例只管理一个亲邻账号，无会话时可申请短信并绑定账号，请通过反向代理或网络策略限定访问范围。具备访问权限的客户端可以申请短信、切换登录状态或使用当前账号操作门禁。

升级时将原来的 `/doors`、`/open` 和 `/web/*`（含过渡版本的 `/api/web/*`）分别改为 `/api/doors`、`/api/open` 和 `/api/*`。旧接口返回 404，不重定向。请刷新已打开的网页，必要时清理代理中的旧首页缓存。服务端可继续复用原 `session.json`，读取时忽略未使用的字段，登录或退出成功后只保存 `deviceId`、`sessionId` 和 `expireTime_ms`。

程序读取配置目录的 `session.json`。兼容原有的单行 JSON，登录和退出时保存为两空格缩进的多行 JSON，文件末尾保留一个换行。拒绝超过 1 MiB 的文件、重复字段、空白设备标识、`deviceId` 或 `sessionId` 首尾空白及符号链接。顶层字段按 Go JSON 结构体解码使用的 Unicode 大小写折叠规则查重，避免同一字段被覆盖。保存时重新校验目标文件，格式化后的内容含末尾换行不得超过 1 MiB。缺少 sessionId、已过期或已知失效时显示手机号登录。有效性首先依据本地状态，门禁列表或操作返回明确失效时切换到登录页。无主动探测、续期或外部文件热加载。

启动时以只读方式打开已有的 `session.json` 一次。文件不存在时仅在内存随机生成 `deviceId`，使用去掉连字符的 [UUID v4](https://www.rfc-editor.org/rfc/rfc9562.html#section-5.4)，首次保存时以 0600 权限独占创建文件。已有文件缺少 `deviceId` 时启动失败。打开、读取或解析已有文件失败时向标准输出记录原因并停止启动，保留原文件。服务不检查读写权限位，不试写，也不缓存文件是否可写。状态查询、申请短信、查询门禁和开门均不读写会话文件。

每次通过本地校验、准备向亲邻提交登录时，`sessionManager.login` 用 [crypto/rand.Read](https://pkg.go.dev/crypto/rand#Read) 生成新的 UUID v4，把 32 位小写十六进制设备号放入该次请求的 `openid` 头。直接登录和验证码被拒后的再次提交均独立生成。申请短信沿用当前设备号。登录成功后，`replace` 先把该次登录使用的 `deviceId` 和亲邻返回的 `sessionId` 一起保存，再切换内存会话。登录被拒或保存失败不会切换内存会话。重启、查询和开门沿用已保存的设备号，升级程序不会改写历史登录记录。

登录和退出时在[系统临时目录](https://pkg.go.dev/os#CreateTemp)以 0600 权限创建暂存文件。Linux 默认使用 `/tmp`，未指定 `TMPDIR` 且无法在 `/tmp` 创建文件时尝试 [`/dev/shm`](https://man7.org/linux/man-pages/man7/shm_overview.7.html)。Linux 进程在写入凭据前移除临时文件名，保留打开的文件描述符，进程退出后不会留下具名会话副本。临时目录不可用时返回 `save_failed`，原文件保持不变。

暂存成功后，服务以读写方式打开已有文件，读取旧内容用于失败时恢复，随后原地写回。完整复制后截去旧尾部并同步，保留文件属主、权限和单文件挂载，避免[跨挂载重命名](https://man7.org/linux/man-pages/man2/rename.2.html)失败。写入、截断或同步失败时尝试恢复原内容。若[关闭文件时才报告写入错误](https://man7.org/linux/man-pages/man2/close.2.html)，重新打开并核对文件身份后再尝试恢复。首次创建失败时只清理本次创建的文件。原地更新无法保证原子性，写回期间进程异常终止、存储故障或多个实例同时写入仍可能损坏文件。请只交给一个实例管理，并用独立副本备份，避免原地更新同步修改[硬链接](https://man7.org/linux/man-pages/man2/link.2.html)指向的内容。

保存失败返回 HTTP 500 和 `{"error":"save_failed"}`，保留当前内存会话。日志记录具体原因，网页提示检查写入权限和服务日志。登录或退出收到 HTTP 500 且缺少错误码时，网页提示检查服务日志及会话写入权限，退出时提示刷新确认状态。登录保存失败后需重新获取验证码。退出保存失败后仍可使用原会话。恢复文件或挂载的写入权限后可直接重试，无需因权限变化重启服务。

浏览器从历史记录恢复页面时重新查询登录状态。网络故障时保留门禁选择并禁用开门，点击“重新加载”后再次查询。刷新时按小区和门禁编号恢复原选择，进入登录页时清除选择。页面恢复不会触发开门。

网页和脚本请求相同的 API。页面只将布尔值 `true` 视为短信申请、登录和退出成功。进入门禁面板或收到会话切换提示时清空登录表单。页面以相对地址发起请求，提交 JSON 时设置 `Content-Type: application/json`。服务端按精确字段名读取请求体。所有客户端共享登录状态、列表缓存和并发控制，短信、登录和退出相互冲突时返回 409 `busy`。等待亲邻响应时仍可查询登录状态。

网页调用 API 时使用 [`redirect: "error"`](https://developer.mozilla.org/en-US/docs/Web/API/Response/redirected#disallowing_redirects)。代理返回 [307](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Status/307) 等重定向时，浏览器停止请求，不向目标地址重发正文。开门遇到重定向时提示先核实现场状态。各入口应直接转发 API 请求。

- `GET /api/status` 返回 `active`、`authorized` 和 `readOnly`。兼容字段 `authorized` 等于 `active`，`readOnly` 固定为 `false`，不表示会话文件一定可写。查询只读内存，亲邻会话是否已被上游撤销要等业务请求确认。
- `POST /api/sms` 提交 `phone`，仅在需要新验证码时调用。每个有效申请只发送一次，亲邻网关决定发送频率。页面在请求结束后立即恢复“获取验证码”按钮，不设倒计时。取消的请求在发送前停止。响应 `true` 表示网关受理，不能确认短信是否已送达。
- `POST /api/login` 直接提交 `phone` 和 `code`。手机号为以 1 开头的 11 位数字，验证码为 4 至 8 位数字，均使用字符串保留前导零。无需先请求短信、使用同一浏览器或保留申请记录。验证码的正确性、有效期和可用次数由亲邻判定。亲邻返回有效会话且本地保存成功后才切换登录状态。手机号和验证码不写入会话文件或请求日志。
- `GET /api/doors`、`POST /api/open` 供网页和外部客户端共同使用。列表默认选中第一扇门，不显示占位项。列表为空时禁用开门按钮。网页显示名称和编号时去除首尾空白并将连续空白合并为一个空格。重名或名称与其他门禁带编号的标签相同时，附上实际的小区和门禁编号。带编号的标签仍有重名时，全列表加上序号。点击开门后直接提交一次请求，不弹出确认框。请求期间禁用开门按钮，结果在页面内显示。刷新和提交均使用原始的两个 ID，刷新时优先保留原选择，原门禁消失且仍有可用门禁时选中第一项并提示。只有点击开门才会发出指令。网页只在 opened 为布尔真时提示请求成功，结果不明时先核实门状态。刷新列表仍使用服务端的五分钟缓存。
- `POST /api/logout` 提交空对象，直接清除本服务共享的 sessionId 和过期时间，仅保留设备标识。所有浏览器和 API 随即失去当前会话，不撤销亲邻上游会话。更换会话后重建门禁处理器和列表缓存。

网页渲染前先校验整份门禁列表。任一编号缺失、类型错误或仅含空白，或任一非空名称字段的类型不是字符串时，列表和开门按钮保持禁用。刷新取得有效数据后恢复控件。判空不会改写原始编号。

登录响应必须完整解析。优先采用 `sessionId` 或 `sessionID`，仅在两者都缺失时才使用 `token`。以 `data` 为第 0 层，遍历超过 12 层、嵌套 JSON 损坏、显式会话标识无效或所选优先级存在不同值时，返回 `login_failed`，保留原会话文件。沿用[归档协议](CLIENT.md)，短信应用 ID、签名密钥和手机号加密密钥固定为 `image/src/client.go` 中的 Go 常量，不读取环境变量。

会话标识按上游返回的完整值保存、签名和发送。2026-12-20 成功登录并开门的会话以 `app:` 开头。客户端不增加、删除或强制要求该前缀。[第三方协议记录](https://github.com/ship-it-th1/qinlin-remote-open/blob/main/docs/PROTOCOL.md#32-field-rules) 也要求使用完整的会话字符串。不要手工更改有效会话的前缀或设备号。

两份 Compose 配置均使用 `ghcr.io/norinq/qinlinopen_http_api:latest`。推送 `v*` 标签后，等 BuildImage 发布成功即可拉取新镜像。默认分支上的手动和定时发布也会更新 `latest`。普通分支推送只触发检查。

镜像和两份 Compose 配置均默认以 `1000:1000` 运行。Compose 可通过 `QINLIN_UID` 和 `QINLIN_GID` 分别覆盖用户和组。升级时，若已有挂载文件仍归 `65532:65532` 所有，请显式设置这两个变量以沿用原身份。

### 网页版容器部署

在项目根目录创建专用目录。如需复用现有会话，首次启动前将其安全复制为 `config/session.json`，权限 0600。内置参数随源码和镜像分发。如需更新这三项参数，请修改 Go 常量并重新构建。

```sh
mkdir -p -m 700 config
export QINLIN_UID="$(id -u)" QINLIN_GID="$(id -g)"
docker compose -f docker/docker-compose-web.yml up -d --pull always
```

打开 [门禁网页](http://127.0.0.1:80/)。网页配置将项目根目录的 `config/` 读写挂载到容器配置目录 `/config`，根文件系统保持只读。单独挂载已有的 `session.json` 时，读写挂载支持登录和退出，只读挂载可复用有效会话。

### Kubernetes PVC 的会话权限

镜像保留工作目录 `/app`，入口命令 `/qinlin -config /config` 独立指定会话目录。两份 Compose 均显式设置同一入口，兼容默认从工作目录读取配置且支持 `-config` 的旧镜像。更改工作目录不影响会话路径。升级时将原先挂到 `/app` 的卷改挂到 `/config`，单文件挂载目标改为 `/config/session.json`。若会话仅存在于旧容器的可写层，请在删除容器前备份并迁移。镜像保留 `1000:1000`，启动时不会尝试修改 PVC 属主或权限。

- 已有有效格式的 `session.json` 时，目录只需允许进程访问文件。例如目录为 `root:root 0755`，文件为 `1000:1000 0600`，或专用组可访问的 `root:1000 0660`。请在存储侧限制访问。已有文件的权限保持不变，预置 `0644` 的文件可能使其他用户也能读取会话。
- 没有文件且目录不允许创建文件时，首次登录将无法保存。可由存储管理员预置服务用户可读写的有效会话文件，或在存储侧授予专用目录创建文件的权限。空文件不符合会话格式。
- 只读挂载可复用有效会话。挂载只读时仍可请求短信，也能提交验证码或请求退出。需要保存时才会收到 `save_failed`，可从标准输出区分权限不足、只读文件系统和临时目录异常。

### 只读会话部署

容器构建固定使用 `golang:1.27.5`，先对应用源码运行 `go vet ./src`，再静态编译。镜像使用多阶段构建，运行层基于 `scratch`，包含程序、CA 根证书、权限为 1777 的 `/tmp` 和 `/web/` 下的三个静态文件。程序 `/qinlin` 自动定位同级的 `/web/`，挂载 `/config` 不影响网页。镜像内的空目录 `/config` 属于 `1000:1000`，权限为 0755，挂载后以卷的实际权限为准。镜像不包含会话文件。下例以当前用户身份运行，请确保该用户能读取会话文件。

```sh
docker build -t qinlin-api ./image
docker run --rm --name qinlin-api \
  --user "$(id -u):$(id -g)" -p 127.0.0.1:80:80 \
  -v "$PWD/session.json:/config/session.json:ro" qinlin-api
```

## 目录与 Compose

- `image/src/` 下的 `main.go`、`api.go`、`client.go` 和 `web.go` 同属 `main` 包，静态文件位于 `web/`。Go 无法直接导入可执行程序的 `main` 包，`image/tests/integration/` 通过三个相对符号链接 `source_*_test.go` 编译同一份业务源码。检出仓库时需保留符号链接。
- `image/` 是 Go 模块根目录，也是本地构建和 GitHub Actions 使用的 Docker 构建上下文。根目录的 `session.json` 仅在运行时使用。
- `image/.dockerignore` 从构建上下文排除 `tests/` 和 `src/*_test.go`。Dockerfile 只需要 `go.mod`、应用源码及网页资源，集成测试由 CI 的 Go 任务独立执行。最终阶段直接从构建上下文复制 `src/web/` 到 `/web/`，仅修改网页资源时可复用 Go 检查和编译缓存。运行阶段使用非 root 用户。
- `docker/docker-compose-testing.yml` 使用只读根文件系统，并将项目根目录已有的普通文件 `session.json` 只读挂载到容器。没有该文件时不会自动创建目录。宿主机绑定 127.0.0.1，端口由 `HTTP_PORT` 指定，默认 80。对于权限为 0600 的文件，使用其所有者的 UID 和 GID。

在 Linux 项目根目录中执行以下命令。Compose 测试服务使用实际会话，启动本身不会发送开门请求。

```sh
export QINLIN_UID="$(stat -c %u session.json)"
export QINLIN_GID="$(stat -c %g session.json)"
docker compose -f docker/docker-compose-testing.yml up -d --pull always
docker compose -f docker/docker-compose-testing.yml down
```

## GitHub Actions 与 GHCR

- `.github/workflows/check_go.yaml` 在推送分支、创建或更新 PR 以及发布前执行。使用 `-tags browser` 在竞态检测中运行浏览器和其他集成测试，检查 Go 代码格式、静态分析、Dockerfile、两份 Compose 配置和多架构构建。使用只读挂载的临时过期会话启动 AMD64 容器，验证静态资源、登录状态和兼容字段、旧列表入口的 404 和新列表接口的会话失效响应。无需配置真实会话。
- `.github/workflows/review_pr.yaml` 在 PR 中用 actionlint 检查工作流，并检查合并结果中的空白错误。
- `.github/workflows/build.yaml` 每天 UTC 00:00（北京时间 08:00）从默认分支运行，也可手动运行或推送 `v*` 标签触发。只有默认分支和 `v*` 标签可在检查通过后发布。发布复用 `norinq/workflow-docker` 的 `build_image.yaml`，固定工作流版本并检出经过检查的提交 SHA。普通分支推送和 PR 不发布。
- 镜像发布到 `ghcr.io/norinq/qinlinopen_http_api`，支持 `linux/amd64`、`linux/arm64`、`linux/arm/v7`。每次发布都为同一镜像推送 `sha-<完整提交哈希>` 和 `latest`。从 `v*` 标签发布时还会推送同名镜像标签，例如 `v1.0.0`。`latest` 随最后一次发布更新，包括重新发布旧版本或发布预览版。发布任务使用 GitHub 自动提供的 `GITHUB_TOKEN`，仓库需启用 Actions 并允许写入目标 GHCR 包。流程仅发布镜像，不连接部署主机。

## 接口约定

共有 6 个路径、7 种调用方式。所有响应使用 `Cache-Control: no-store`。POST 请求体为单个 JSON 对象，字段名区分大小写，拒绝重复、多余、缺失或空白字段。已有活动会话时，申请短信或再次登录会返回 409 `already_active`。

| 方法与路径 | 输入 | 成功响应示例 |
| --- | --- | --- |
| GET /api/status | 无 | `{"active":true,"authorized":true,"readOnly":false}` |
| POST /api/sms | `{"phone":"13000000000"}` | `true` |
| POST /api/login | `{"phone":"13000000000","code":"012345"}` | `true` |
| POST /api/logout | `{}` | `true` |
| GET /api/doors | 无 | `{"doors":[{"communityId":"42","doorControlId":"7","communityName":"示例小区","doorName":"南门"}]}` |
| GET /api/open?communityId=42&doorControlId=7 | 原始小区 ID 和门禁 ID，无请求体 | `{"opened":true}` |
| POST /api/open | JSON 对象 `{"communityId":"42","doorControlId":"7"}` | `{"opened":true}` |

`HEAD /api/status` 和 `HEAD /api/doors` 支持读取响应头。开门接口拒绝 HEAD。已识别路径使用不支持的方法时，按 [RFC 9110 第 15.5.6 节](https://www.rfc-editor.org/rfc/rfc9110.html#section-15.5.6) 返回 405，并在 `Allow` 中列出允许的方法。旧路径仍返回 404。

**GET 和 POST 开门均会发送真实指令。** 页面只在点击开门时调用 POST，不提供 GET 开门链接。后端不按浏览器来源、预取标记、Cookie 或标签页区分客户端。请在网关为全部路径设置[访问控制](https://cheatsheetseries.owasp.org/cheatsheets/REST_Security_Cheat_Sheet.html#access-control)，防止[跨站请求](https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html)。不要将开门 URL 用于健康检查、资源加载或链接预览。

GET 开门使用同一条 `GET /api/doors` 记录的 `communityId` 和 `doorControlId`。两个查询参数各传一次，顺序不限，按 URL 解码后的字符串精确匹配。缺少、空白、重复或多余参数、旧版 `door` 下标以及携带请求体均返回 400。两个 ID 未匹配同一扇授权门禁时返回 404。列表顺序变化不影响开门目标。HEAD 探测返回 405。GET 也会实际开门，客户端和代理应禁用预取、缓存和自动重试。

POST 的两个 ID 使用字符串以保留整数精度。开门请求体上限为 4096 字节，拒绝重复字段、大小写不符的字段、未知字段、空白 ID 和多个 JSON 值。服务按小区和门禁 ID 的组合核对账号列表。每个进程同时只处理一次开门，完成后再次调用会产生新指令。

| HTTP 状态 | error | 调用方处理 |
| --- | --- | --- |
| 400 | invalid_input | 检查 POST 的 JSON 字段和字符串类型 |
| 400 | invalid_phone | 检查手机号格式 |
| 400 | invalid_code | 检查验证码是否为 4 至 8 位数字 |
| 400 | invalid_door | 检查 `communityId` 和 `doorControlId`，GET 用查询参数，POST 用 JSON 字符串字段 |
| 401 | unauthorized | 当前实例没有可用的会话标识，请登录 |
| 404 | door_not_found | 核对账号门禁列表及缓存时间 |
| 405 | method_not_allowed | 按响应头 `Allow` 选择方法，HEAD 响应没有正文 |
| 409 | already_active | 已有活动会话，切换账号前先退出 |
| 409 | busy | 正在处理其他会话请求或退出时仍有门禁请求在执行 |
| 409 | open_in_progress | 已有开门请求执行中，先确认门状态 |
| 429 | wait | 短信网关限流，稍后按需重试 |
| 500 | save_failed | 检查服务日志和会话文件的写入权限 |
| 502 | sms_failed | 申请短信失败，查看日志中的上游错误分类 |
| 502 | login_failed | 亲邻登录失败或响应无有效会话，核对验证码和上游状态 |
| 502 | session_expired | 网页重新登录，或更换有效亲邻会话并重启 |
| 502 | upstream_error | 获取列表失败，检查网络和上游服务 |
| 502 | open_unconfirmed | 未确认开门成功，先核实现场状态，避免重复发送 |
| 503 | sms_config | 检查登录所用的内置手机号加密参数 |

## 请求生命周期

- `image/src/main.go` 解析启动参数，调用会话加载和服务构造函数，负责监听端口和优雅退出。监听成功后先输出 `version=v0.0.3`，再按 IP 字符串排序去重，逐行输出 `listen IP:端口`，IPv6 地址使用方括号。[IPv6 链路本地地址](https://www.rfc-editor.org/rfc/rfc4007.html#section-11) 保留网卡名，例如 `[fe80::1%eth0]:8080`，避免不同链路上的同一地址被合并。地址取自进程所在网络命名空间的全部网卡，含回环地址。容器中通常显示 Pod 或容器地址。端口取自实际监听器，本机编译默认 8080，镜像编译默认 80。无法枚举地址时回退到监听器地址。仅在启动时采集一次，不改变通配监听行为。
- `image/src/api.go` 配置 HTTP 服务，注册本地 API 路由，负责会话状态、输入检查、并发控制、日志和响应。登录或退出成功后，按新会话更新门禁处理器。
- `image/src/web.go` 定位外置网页目录，注册首页、样式、脚本和图标路由，设置静态资源缓存和内容安全策略。
- `image/src/client.go` 负责上游签名、HTTP 请求及响应解析，管理短信验证、登录、会话文件读写、会话切换和门禁缓存。首次查询或开门按需获取门禁列表，成功后缓存 5 分钟，最长不超过本地会话到期时间。授权变化可能延迟反映到列表，最终授权由上游判断。缓存命中时开门只调用一次上游开门接口。未单独探测会话。只有上游业务成功、状态为数字 1 且回传的目标编号均匹配才返回成功，实际门状态仍需现场确认。
- 上游单次请求超时 15 秒，每次入站处理的上下文超时 20 秒。收到 SIGTERM 或中断信号后最多等待 25 秒以结束在途请求。真实时延受缓存和上游网络影响。

### 依赖与常驻内存

服务只使用 Go 标准库。用 `CGO_ENABLED=0 go list -C image -deps ./src` 检查生产构建的依赖。手机号和验证码按长度及 ASCII 数字校验。上游提示按中英文关键词、分隔符和单词边界匹配，区分已失效和临期提醒。网页入口使用预编译的正则表达式校验转发前缀。

- 启动时只解析一次会话 JSON，复用查重时读取的字段，校验标识和过期时间的类型。申请短信不保留手机号、临时凭据、计时器或验证次数。
- 状态、门禁列表、开门结果和错误响应使用固定结构编码，避免每次创建响应映射。上游请求直接写入协议要求的小写请求头。
- 三个静态文件明确指定 UTF-8 的 HTML、CSS 和 JavaScript 类型。[ServeContent](https://pkg.go.dev/net/http#ServeContent) 无需再按扩展名查询[系统 MIME 类型表](https://pkg.go.dev/mime#TypeByExtension)。镜像的 `scratch` 运行层没有该系统表，这项优化在装有类型表的主机上更明显。

## 上游响应和缓存

- HTTP 401、业务码 401 或任一消息字段中的明确失效提示（如“会话已到期”、“登录令牌已失效”、“登录授权已过期”、`session ID expired` 和 `session token expired`）优先于业务成功和开门状态。进程清空门禁列表并保持会话失效状态，直到网页重新登录或外部更换会话并重启。正在进行的刷新无法恢复已失效的缓存。“请重新登录”“您需要重新登陆”等明确指令会使会话失效。仅收到“无需重新登录”“已重新登录成功”等说明、“登录态即将过期，请重新登录”等临期提醒、“登录过期时间已更新”等时间说明时保留当前会话。英文未登录提示匹配完整的 `not logged in`，忽略大小写，`Activity not logged` 不触发失效。英文匹配接受 `user_session_expired`，排除 `possession expired` 等其他单词中的片段。
- 至少需要一个业务状态字段。存在 `success` 时必须为布尔真，存在 `code` 时必须为整数 0 或 200 至 299。仅短信发送接口在 `success` 明确为布尔真时也接受字符串 `"0"` 和 `"200"`。开门结果还要求 `openDoorState` 为数字 1。上游 JSON 和嵌套 JSON 字符串中的同名重复字段会导致相应对象解析失败。开门响应的 `data` 可以省略 `communityId` 或 `doorControlId`。存在时只接受字符串或数字，按原文与请求逐项比较。编号类型错误、编号不匹配或业务状态冲突时返回 `open_unconfirmed`，不自动重试。
- 小区按 ID 排序，每批最多并发查询 3 个。顶层数组和 `rows`、`list`、`items`、`records`、`data`、`groups` 及门禁查询的 `doors` 列表允许显式空数组和嵌套空分组。名称和编号按普通字段读取。列表中的嵌套 JSON 字符串解析失败或含重复字段时，整次刷新失败。
- 门禁记录和各级所属分组中的 `communityId` 必须是与查询编号一致的字符串或数字。缺少该字段时沿用查询编号。小区编号冲突、列表中混有无法识别的记录或任一小区查询失败时，不缓存部分结果。
- 并发请求共享一次刷新。网络查询期间不持有缓存锁，等待方可独立取消。刷新任务有独立的 20 秒超时，即使调用方断开也可继续完成列表查询。会话失效、退出或替换时取消该会话的后台刷新。已取消的请求不再启动新查询，发送上游请求前再次检查取消状态。开门指令仍绑定原始请求，不会自动重试，已发出的请求无法撤回。
- 请求日志写入标准输出，记录方法、已知路径、状态码、耗时和适用的缓存状态。仅在有本地或上游错误时记录 `error` 字段。缓存状态包括命中、发起刷新、等待刷新和未使用。日志不记录请求头、查询串、请求体、会话内容或上游响应正文。`/api/sms`、`/api/login`、`/api/logout` 均记录成功和失败。登录保存成功后附带 `device_changed=true` 或 `false`，表示新旧设备号是否不同。会话保存失败的日志包含 `error=save_failed`、`file=session.json` 和经转义的 `cause`，具体文件系统错误仅供服务端排查。
- 短信请求在等待响应头或读取正文期间超时均记为 `sms_timeout`，另区分取消 `sms_canceled`、网络中断 `sms_network`、响应超过 1 MiB `sms_too_large`、格式异常 `sms_response`、上游 HTTP 错误和业务拒绝 `sms_rejected`。网关返回 HTTP 429，或业务失败时返回码 429、消息字段包含“频繁”或“限流”，本地均返回 429 `wait`。其余业务拒绝保留 502 `sms_failed`。`GET /favicon.ico` 直接返回 204。

[网页集成测试](../../image/tests/integration/web_test.go) 的 `recordedSMSSuccess` 记录 2026-12-19 短信网关 HTTP 200 响应中观察到的四个字段。`TestSMSResponse` 和 `TestWebLifecycle` 回放短信响应。`TestDirectLogin` 使用旧会话实测的 `code=401`、`success=false`，检查直接登录受拒后再次提交使用新设备号且只保存成功的那一对标识。`TestWebLifecycle` 核对首次登录、重启恢复和重新登录时的设备号，登录成功响应使用实测的数字 `code=0` 和虚构会话。`TestSMSResend` 覆盖取消、连续申请及网关限流后的重发和登录。所有上游请求均通过模拟传输完成。

从仓库根目录运行 `go test -C image -race ./tests/...` 和 `go vet -C image ./...` 检查实现。详见[离线集成测试](../../image/tests/integration/readme.md)。Linux 上的 `TestService` 只编译一次服务，使用临时会话检查文件不可读或格式无效时的启动日志、隔离网络中的默认 8080 端口、非法端口输入、端口冲突、动态端口和 SIGTERM 退出。CI 先检查镜像的 `HTTP_PORT=80`，再显式清空容器的 `HTTP_PORT` 并访问容器 80 端口，验证镜像编译时设置的默认值。

[路由与静态文件测试](../../image/tests/integration/routes_test.go) 覆盖旧入口停用、网页和脚本使用相同接口、静态缓存和 304、同秒更新及按需读取。`TestAPIMethods` 核对 405、Allow 和 HEAD 探测，`TestDoorClients` 检查网页和直接调用是否共用门禁缓存，`TestLogRedaction` 统一检查门禁、登录和退出日志，`TestInvalidListNotCached` 检查损坏的小区和门禁列表及恢复后的缓存。可单独运行 `go test -C image -count=1 -run '^(TestAPIMethods|TestDoorClients|TestLogRedaction|TestInvalidListNotCached|TestStaticAssets|TestStaticFilesOnDemand|TestWebLifecycle)$' ./tests/integration`。

在 Linux 上运行 `go test -C image -count=1 -v -run '^(TestSessionAccessOnDemand|TestSessionBindMounts|TestReadOnlySession|TestSessionTempDir|TestSessionWriteFailure|TestRestoreSessionFile)$' ./tests/integration`。`TestSessionAccessOnDemand` 用 [inotify](https://man7.org/linux/man-pages/man7/inotify.7.html) 检查启动、状态查询和申请短信阶段没有写方式打开文件。其余用例覆盖只读父目录、单文件挂载、保存失败和日志脱敏、恢复写权限后重试、临时目录不可用、首次保存清理及旧内容恢复。环境禁止创建命名空间或绑定挂载时，挂载测试会跳过。

已安装 `google-chrome` 时，可在仓库根目录运行 `go test -C image -tags browser -count=1 -run '^(TestDoorLabels|TestSessionSaveErrorPage|TestSessionPageResponses|TestSMSButton|TestBrowserSession)$' ./tests/integration`。`TestSessionSaveErrorPage` 验证登录和退出保存失败时的提示及界面状态。测试模拟代理延迟 20 毫秒返回 HTTP 500，和 `TestBrowserSession` 共用 `ready()`，等页面的 `busy` 恢复为 false 后再检查控件和提示。`TestSessionPageResponses` 检查异常响应、无效门禁列表和刷新恢复。`TestDoorLabels` 检查重名门禁、原始编号、防重复提交、页面恢复和退出后清空原选择。`TestSMSButton` 检查申请结束后立即重发和网关限流提示。`TestBrowserSession` 使用浏览器原生请求，验证直接登录、门禁加载、重定向不重发和退出，检查页面未自动申请短信或发送专用请求头。所有上游请求均由测试模拟。

### 门禁列表实测与离线回放

2026-12-19，使用已有会话执行一次 `GET /api/doors`，缓存未命中。Go 客户端向 `https://mobileapi3.qinlinkeji.com` 依次发送以下两次 POST。均返回 HTTP 200、`code=0`、`message=success`，本地接口返回两扇门，全程未调用开门接口。

| 上游路径 | 请求体 | 响应结构 |
| --- | --- | --- |
| `/api/app/user/v2/communityInfo` | JSON，`method=communityInfo` | `data` 数组包含一个小区 |
| `/api/app/user/v2/queryUserDoorByCacheNew` | multipart/form-data，使用上一步的 `communityId` | `data.commonlyUsedDoor` 为单个对象，`data.userDoorDTOS` 为数组，各有一扇不同的门 |

[脱敏通信记录](../../image/tests/integration/testdata/doors.json) 保留应用层请求头、查询和表单字段、响应状态、内容类型和 JSON 结构。账号、房屋、位置、设备、门禁和状态明细使用示例值，签名、随机数和时间戳使用占位符，省略 multipart 随机分隔符。示例 ID 不用于真实开门。

[回放测试](../../image/tests/integration/doors_replay_test.go) 使用模拟传输和虚构会话，检查两次请求的格式、两个分支的门禁合并、小区信息补全、名称排序和再次查询时的缓存命中。运行时无需联网或本地会话文件。

```sh
go test -C image -count=1 -v -run '^TestRecordedDoors$' ./tests/integration
```

### 开门实测与离线回放

2026-12-19 23:04:06（北京时间），按用户选择重新核对会话与目标门禁后，调用一次本地 `POST /api/open`。列表缓存命中，向亲邻 `POST /api/open/doorcontrol/v2/open` 发送一次空正文请求，参数位于查询串中。上游约 73 毫秒后返回 HTTP 200、`code=0`、`message=success` 和 `data.openDoorState=1`，本地返回 `{"opened":true}`。没有重试，未独立核实门锁物理状态。

[开门通信记录](../../image/tests/integration/testdata/open.json) 保存脱敏请求和响应。设备、会话、小区、门禁、物业电话和其他业务明细使用示例值，动态参数使用占位符。编号与离线列表中的第一扇示例门对应。

2026-12-20 21:09:53（北京时间），用户在网页选择门禁并提交，随后现场确认门锁已打开。[脱敏实测日志](../../image/tests/reports/2026-12-20-open.log) 记录了以下六次上游请求。耗时为该轮实测值。

| 上游序号 | 操作 | HTTP 状态 | 业务结果 | 上游耗时 |
| --- | --- | --- | --- | --- |
| 1 | 用旧会话查询小区 | 200 | `code=401`，本地返回 `session_expired` | 521.76 ms |
| 2 | 申请短信 | 200 | `code=0`，`success=true` | 559.58 ms |
| 3 | 验证码登录 | 200 | `code=0`，会话保存成功 | 171.96 ms |
| 4 | 查询小区 | 200 | `code=0`，1 个小区 | 60.02 ms |
| 5 | 查询授权门禁 | 200 | `code=0`，2 扇门 | 66.17 ms |
| 6 | 开门 | 200 | `code=0`，`openDoorState=1` | 78.28 ms |

本地 `POST /api/open` 命中列表缓存，耗时 78.47 ms。临时采集器只允许一次上游开门，随后两次本地提交均记录 `blocked=already_sent` 并返回 502，没有发出新指令。正式服务只限制并发，完成后再次调用会发送新指令。该次实测发生在修复登录设备号复用之前，设备号更新另用隔离的模拟登录验证。

`TestRecordedOpen` 使用脱敏通信样本，GET 从空缓存开始，POST 先查询列表再开门。两种方式各核对两次列表请求和一次开门请求的顺序、参数、请求头、空正文和响应。下列命令从仓库根目录运行，覆盖旧会话失效、登录、设备号保存、列表和开门回放及日志脱敏。无需真实会话，不会发送短信或操作门禁。

```sh
go test -C image -count=1 -v -run '^(TestDirectLogin|TestWebLifecycle|TestRecordedDoors|TestRecordedOpen|TestLogRedaction)$' ./tests/integration
```
