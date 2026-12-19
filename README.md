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

打开 [门禁网页](http://127.0.0.1:8080/)，首次使用手机号和短信验证码登录。服务自动复用 `config/session.json`，会话过期后在网页重新登录。

## 反向代理

远程访问请用 [HTTPS 反向代理限制访问](docs/codex/DESIGN.md#反向代理与访问控制)。例如，将 `/home/entry/` 映射到后端 `/`，保留两端末尾的 `/`。网页资源、API 和 Cookie 自动跟随入口路径，无需配置 `proxy_cookie_path`。此时门禁列表地址为 `/home/entry/api/doors`。

## 调用 API

先查询门禁列表。

```sh
curl -sS http://127.0.0.1:8080/api/doors
```

**调用下列任一接口都会实际开门。** GET 按当前 `doors` 数组从 0 编号，`door=0` 为第一扇门，`door=1` 为第二扇门。列表顺序可能变化，固定目标建议用 POST，两个 ID 取自同一条记录。

| 方法 | 路径 | 请求体 |
| --- | --- | --- |
| GET | `/api/open?door=0` | 无 |
| POST | `/api/open` | `{"communityId":"42","doorControlId":"7"}` |

成功返回 `{"opened":true}`。超时或结果不明时先核实门状态，避免重复发送。

## 离线测试

无需真实会话，不会发送短信或操作门禁。

- 运行默认测试套件　`go test -C image ./...`
- 仅回放[脱敏门禁查询记录](image/tests/integration/testdata/doors.json)　`go test -C image -run '^TestRecordedDoors$' -count=1 ./tests/integration`

[部署与接口说明](docs/codex/DESIGN.md) · [测试说明](image/tests/integration/readme.md)

协议参考 [QinlinOpen](https://github.com/rponeawa/QinlinOpen)、[qinlin-remote-open](https://github.com/ship-it-th1/qinlin-remote-open) 和 [QinlinClient](https://github.com/shacha086/QinlinClient)。
