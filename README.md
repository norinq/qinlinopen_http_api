# 亲邻开门 HTTP API

使用本人账号的已有会话查询门禁和开门。将包含 `deviceId` 和 `sessionId` 的普通文件 `session.json` 放在仓库根目录，建议权限为 `0600`。以下命令在根目录执行，任选一种启动方式。

## Docker Compose（Linux）

```sh
export QINLIN_UID="$(stat -c %u session.json)" QINLIN_GID="$(stat -c %g session.json)"
export QINLIN_PORT=18080
qinlin_compose() {
  sudo --preserve-env=QINLIN_UID,QINLIN_GID,QINLIN_PORT,QINLIN_API_TOKEN \
    docker compose -p qinlin-local -f docker/docker-compose-testing.yml "$@"
}
qinlin_compose up -d --build
token="$(qinlin_compose exec -T qinlin /qinlin -print-api-token)"
```

查看日志用 `qinlin_compose logs -f`，停止用 `qinlin_compose down`。

## 本机 Go（1.22+）

```sh
go build -C image -o ../qinlinopen_http_api .
token="$(./qinlinopen_http_api -print-api-token)"
QINLIN_ADDR=127.0.0.1:18080 ./qinlinopen_http_api &
```

## 调用

服务默认从会话派生令牌，也可在启动前设置 `QINLIN_API_TOKEN`。在同一终端查询门禁：

```sh
curl -sS -H "Authorization: Bearer $token" http://127.0.0.1:18080/doors
```

若返回 `session_expired`，请更新 `session.json`，执行 `qinlin_compose up -d --force-recreate` 或重启本机进程，再重新获取令牌。本服务不提供登录功能。

**以下请求会实际开门。** 请将两个 ID 替换为列表中同一扇门的值。超时或结果不明时先核实门状态，避免重复发送。

```sh
curl -sS -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
  -d '{"communityId":"42","doorControlId":"7"}' http://127.0.0.1:18080/open
```

对外提供服务时请使用 HTTPS 反向代理。[部署与接口说明](docs/codex/DESIGN.md) · [离线测试](image/tests/integration/readme.md) · [旧版功能归档](docs/codex/CLIENT.md)

协议参考 [QinlinOpen](https://github.com/rponeawa/QinlinOpen)、[qinlin-remote-open](https://github.com/ship-it-th1/qinlin-remote-open) 和 [QinlinClient](https://github.com/shacha086/QinlinClient)。
