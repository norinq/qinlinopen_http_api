# 亲邻开门 HTTP API

通过网页或 HTTP API 查询本人账号已授权的门禁并开门。亲邻会话由服务端保存。

**服务不校验 API Token。** 任何能直连后端的人都能操作门禁，请勿公开后端端口。

## 快速启动

在仓库根目录任选一种方式启动。

**本机 Go 1.22+**

```sh
go run -C image/src . -config ../../config
```

**Docker Compose（Linux，使用已发布的 latest 镜像）**

```sh
mkdir -p -m 700 config
export QINLIN_UID="$(id -u)" QINLIN_GID="$(id -g)"
docker compose -f docker/docker-compose-web.yml up -d --pull always
```

本机直接运行时打开 [门禁网页（8080）](http://127.0.0.1:8080/)，使用 Docker Compose 时打开 [门禁网页（80）](http://127.0.0.1:80/)。两种方式都可在启动前设置 `HTTP_PORT` 覆盖默认端口，例如 `export HTTP_PORT=18081`。

首次使用手机号和短信验证码登录。服务自动复用 `config/session.json`，会话过期后在网页重新登录。

## 反向代理

远程访问请用 [HTTPS 反向代理限制访问](docs/codex/DESIGN.md#反向代理与访问控制)。例如，将 `/home/entry/` 映射到后端 `/`，保留两端末尾的 `/`。网页资源、API 和 Cookie 自动跟随入口路径，无需配置 `proxy_cookie_path`。此时门禁列表地址为 `/home/entry/api/doors`。

## 调用 API

以下示例使用本机默认端口 `8080`。使用 Docker Compose 时将端口改为 `80`，已设置 `HTTP_PORT` 时使用对应端口。

先查询门禁列表。

```sh
curl -sS http://127.0.0.1:8080/api/doors
```

**GET 和 POST 都会发送实际开门指令，任选一种即可。** 从 `doors` 列表中找到目标门禁，用同一条记录的 `communityId` 和 `doorControlId` 替换示例中的 `42` 和 `7`。

| 方法 | 路径 | 请求体 |
| --- | --- | --- |
| GET | `/api/open?communityId=42&doorControlId=7` | 无 |
| POST | `/api/open` | `{"communityId":"42","doorControlId":"7"}` |

在 Bash 中使用 GET 时，用单引号包住完整 URL，避免 `&` 被解释为后台执行符。

```sh
curl -sS 'http://127.0.0.1:8080/api/open?communityId=42&doorControlId=7'
```

成功返回 `{"opened":true}`。超时或结果不明时先核实门状态，避免重复发送。

## 离线测试

无需真实会话，不会发送短信或操作门禁。

- 运行默认测试套件　`go test -C image ./...`
- 仅回放[脱敏门禁查询记录](image/tests/integration/testdata/doors.json)　`go test -C image -run '^TestRecordedDoors$' -count=1 ./tests/integration`

[部署与接口说明](docs/codex/DESIGN.md) · [测试说明](image/tests/integration/readme.md)

协议参考 [QinlinOpen](https://github.com/rponeawa/QinlinOpen)、[qinlin-remote-open](https://github.com/ship-it-th1/qinlin-remote-open) 和 [QinlinClient](https://github.com/shacha086/QinlinClient)。
