# 交互客户端功能归档

本文记录移除前的 `qinlin_open.py` 与 `test_qinlin.py`。历史基线为本仓库提交 `24ee3bdfa8094c80a856e1a6c0cde49580470fcb`。旧客户端使用 Python 3.9 及以上版本的标准库，短信登录另外调用系统 OpenSSL。当前可调用的功能以 [Go 服务设计](DESIGN.md) 为准。

| 能力 | 旧客户端 | 当前 Go 服务 |
| --- | --- | --- |
| 设备标识与会话 | 自动初始化、检查、登录、原子写入 | 启动时直接读取已有会话，缺少文件时生成设备标识。登录和退出时暂存后原地写回，读写失败记录原因 |
| 手机号与验证码 | 终端交互、短信发送、验证码登录 | 网页申请短信和验证码登录，保存失败返回 `save_failed` |
| 会话失效 | 按发生阶段清理或重新登录 | 门禁接口返回 `session_expired`，网页显示重新登录入口 |
| 小区与门禁 | 每次查询、排序、按序号选择 | 缓存列表、按两个 ID 选择 |
| 网络开门 | 单次发送、终端提示、退出码 | 单次发送、HTTP 状态与 JSON |
| 授权范围 | 账号已有门禁 | 账号已有门禁 |

两者均不处理物业授权申请、蓝牙开门或后台自动续期。以下各节描述旧版行为。

## 启动与会话管理

1. 固定使用脚本所在目录的 `session.json`，与进程工作目录无关。读写前拒绝符号链接及解析后不等于默认路径的文件。没有外部会话路径参数。
2. 缺文件时生成 UUID v4 的 32 位无连字符十六进制字符串作为 `deviceId`。已有 JSON 对象缺少该字段时补齐。文件不可读、JSON 损坏、根节点非对象或设备标识非字符串时停止，避免覆盖原文件。
3. 缺少或为空的 `sessionId` 进入登录流程。非空值必须是字符串。数值型 `expireTime_ms` 小于等于当前 Unix 毫秒时跳过在线探测，直接登录。
4. 否则用 GET 请求 `https://qapp2.qinlinkeji.com/app/v1/userConfig/getSysUserConfig`，查询参数为 `sessionId`。成功则复用原会话。明确失效才触发登录。网络异常、权限不足和其他业务错误保留原会话并退出。
5. 需要登录时先移除 `sessionId` 和 `expireTime_ms`，保留设备标识并保存。登录成功后写入新会话。保存时在同目录创建前缀为 `.session-` 的临时文件，设权限 0600，以 UTF-8 写入缩进 JSON 和末尾换行，原子替换目标，最后清理临时文件。程序不写入手机号和验证码。
6. 枚举门禁时若会话失效，清除旧会话并保存，重新登录后从小区查询开始再尝试一次。再次失效或开门阶段失效时，顶层尝试删除文件中的 `sessionId`，提示下次运行登录，不重发开门指令。

## 手机号、短信与登录

- 先检查 OpenSSL 是否可用。手机号去除首尾空白后须以 1 开头且共 11 位数字。格式错误即结束。发送短信前先完成本地加密，避免加密失败时消耗一次短信。
- 手机号通过标准输入交给 OpenSSL。使用 AES-128-ECB、无盐、PKCS#7 填充，密钥为十六进制编码的 `AES_KEY`。密文转大写十六进制，11 位 ASCII 手机号对应 32 个十六进制字符。
- 短信发送使用 POST 请求 `https://gateway2.qinlinkeji.com/member/sms/sendSecurityCode`。JSON 的 `mobile` 为原手机号。额外请求头为 `appid`、`version`、`timestamp`、`nonce` 和 `sign`。版本固定为 `v2`，时间为 Unix 毫秒，随机数为补零至四位的安全随机十进制数。下列原文按 UTF-8 编码，MD5 结果转大写十六进制。

```text
appid={SMS_APP_ID}&mobile={手机号}&nonce={四位随机数}&timestamp={时间戳}&version=v2&appsecret={SMS_APP_SECRET}
```

协议常量名称对应历史基线的模块级定义。归档不复制密钥、应用密文凭据或个人会话值。每次登录都重新申请短信，忽略旧版短信时间和手机号哈希字段。由服务端限制发送频率。受理短信请求不能证明送达。

- 验证码通过不回显输入读取，去除首尾空白，允许 4 至 8 位数字。最多三次格式输入机会。格式通过后只提交一次登录请求，服务端拒绝即结束。
- 向业务基址 `https://mobileapi3.qinlinkeji.com/api` 下的 `/app/v1/login` 发送 POST。查询串保留空的 `sessionId=`。业务签名使用空 token。JSON 包含加密后的 `mobile`、字符串 `smsCode`、数字 `appChannel=1` 和公共签名字段。
- 在成功响应的 `data` 中递归查找非空标量。每个对象按 `sessionId`、`sessionID`、`token` 的顺序取值。未找到时不保存新会话。找到后转字符串，移除旧过期时间，不推算有效期。

## 传输与响应约定

所有上游请求使用 HTTPS，保留证书验证，超时 15 秒，禁止自动跳转和自动重试。请求头实际发送时转为小写，旧短信网关曾在首字母大写时返回 403 缺少签名字段。默认类型为 `application/json; charset=utf-8`。

| 字段 | 默认值或来源 |
| --- | --- |
| openid | deviceId |
| user-agent | Dart/3.8 (dart:io) |
| qplatform | 0 |
| qversioncode | QINLIN_VERSION_CODE，默认 3146 |
| qchannel | QINLIN_CHANNEL，默认 google |
| qvendor | QINLIN_VENDOR，默认 linux |
| 业务字段 version | QINLIN_VERSION，默认 5.2.6 |

业务签名把 Unix 毫秒整数 `timestamp`、五位补零安全随机字符串 `nonce`、`version` 加入业务参数。签名副本追加 `token=sessionId`，按键名排序，进行表单 URL 编码，空格转加号并保留冒号。末尾拼接 `&key=qiAnlPinP`，计算 UTF-8 字节的 MD5 大写十六进制作为 `sign`。传输时移除签名专用的 token，查询串使用 sessionId。每次请求重新签名。

- 正常响应最多读取 1 MiB，按 UTF-8 JSON 对象解析。遇到以对象或数组开头的字符串时尝试再解析一层，失败则保留原值。遍历时递归处理字典与列表。
- `success` 为布尔真，或 `code` 为整数 0、200 至 299 时取出 data。布尔值和数字字符串不能作为成功码。
- HTTP 401、业务码 401 或失败消息中包含未登录、重新登录、登录过期或失效或超时、会话过期或失效等语义时判定会话失效。兼容“登陆”、英文 not logged、session expired 和 session invalid。其他失败按普通错误处理。
- 其他 HTTP 错误最多读取 8192 字节，尝试提取 message 或 msg。隐藏 URL、app 前缀会话、sessionId、token、sign、smsCode 值和连续七位以上数字，过滤不可打印字符并截取前 240 个字符。网络异常仅说明异常类型。开门后遇到异常时提示先核实门状态。

## 门禁查询、选择与开门

下列路径均相对于业务基址，均使用 POST。

1. `/app/user/v2/communityInfo` 使用 JSON，业务字段为 `method=communityInfo`，查询串带 sessionId。遍历 data，以字符串 communityId 去重，首次出现的 communityName 或 name 作为小区名，缺省为空。
2. 每个小区调用一次 `/app/user/v2/queryUserDoorByCacheNew`。查询串带 sessionId，业务字段和签名字段使用 multipart/form-data。纯十进制 communityId 先转整数，其余保留字符串。边界为 qinlin- 加 12 个随机字节的十六进制。
3. 跳过缺少 doorControlId 的记录。优先使用记录自身的小区 ID 和名称，否则使用当前小区信息。门名依次取 doorControlName、doorName、name，最后回退为“门禁 ID”。按字符串小区 ID 与门禁 ID 的组合去重，后者覆盖前者，按小区名、门名升序排列。
4. 空列表提示核对官方应用绑定、物业授权或响应格式，退出码为 1。非空列表从 1 编号，只接受有效序号，错误序号重新输入。选择阶段输入 q 以 0 退出，不开门。
5. `/open/doorcontrol/v2/open` 使用空请求体。查询串包含 sessionId、数字 appChannel=1、communityId、doorControlId、timestamp、version、nonce、sign。只发送一次。业务成功且 data 为对象并满足 openDoorState 等于 1 时报告服务端成功，退出码 0。其余状态提示核实并以 1 退出。
6. 手机号或验证码阶段输入 q、键盘中断或输入结束统一按取消处理，退出码 130。各阶段的 q 均忽略大小写。若指令可能已发送，取消无法撤销开门。客户端异常和本地文件或进程错误退出码为 1。

## 原有 13 项离线回归条件

原测试使用临时目录、模拟输入和模拟上游响应。以下条件供将来恢复会话管理功能时验收。

| 序号 | 场景 | 预期 |
| --- | --- | --- |
| 1 | 首次登录并选择门禁 | 一次短信、一次开门、保存权限 0600，不保存手机号或验证码 |
| 2 | 有效会话 | 跳过短信和登录 |
| 3 | 输入越界序号后取消 | 无开门请求 |
| 4 | 本地过期 | 跳过探测，进入短信登录 |
| 5 | 登录过期与无权限 | 只将前者识别为会话失效 |
| 6 | 探测网络异常 | 不提示登录，不发送短信，保留会话 |
| 7 | 存在旧短信元数据 | 每次登录仍单独请求短信 |
| 8 | 检查实际线上请求头格式 | appid、timestamp、sign 使用小写 |
| 9 | HTTP 403 返回业务说明 | 保留状态码与脱敏原因 |
| 10 | 错误包含手机号或令牌 | 不泄露原值 |
| 11 | 默认路径 | 固定在脚本目录 |
| 12 | 目标位于其他目录 | 创建临时文件前拒绝 |
| 13 | 会话文件为符号链接 | 读取前拒绝 |

旧版记录仅确认短信发送请求曾获服务端受理。其余流程的离线结果不能证明当前线上兼容性。原协议参考来源及 APK 静态分析记录保留在[项目 README](../../README.md)。
