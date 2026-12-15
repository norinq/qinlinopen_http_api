# 亲邻开门 Linux 交互客户端

运行后检查本地会话，缺失或失效时提示手机号和短信验证码登录，然后查询账号已有门禁，输入序号发送一次开门请求。输入 `q` 退出。

## 环境

- Linux，Python 3.9 或更新版本。
- `openssl` 命令，用于登录时按参考协议加密手机号。
- 能访问亲邻 HTTPS 服务的网络环境。
- 本人已获得门禁授权的亲邻账号。

没有第三方 Python 包依赖，不需要 Android SDK、模拟器或原目录文件。

```bash
python3 --version
openssl version
```

## 运行

```bash
cd /home/user1/codex/py_qinlinopen
python3 qinlin_open.py
```

也可以从任意工作目录执行脚本的完整路径，或复制整个文件夹到其他可写目录后运行。

会话固定保存在主脚本旁边的 `session.json`，权限为 `600`。不保存手机号或短信验证码。会话保存使用同目录临时文件加原子替换；拒绝将会话文件设为符号链接。不接受外部会话路径参数，也不向用户配置目录写入内容。

本机不做验证码发送间隔限制，也不复用上一次验证码请求。需要登录时，输入手机号即请求发送验证码；发送频率限制以服务端返回为准。

首次成功登录前，文件中可能只有自动生成的设备标识，这不代表已有有效会话。重新登录可移走或删除本文件夹内的 `session.json`。会话属于登录凭据，不要分享或提交到版本库。

## 离线测试

```bash
python3 -B test_qinlin.py -v
```

测试模拟所有亲邻网络响应，不发送短信、不登录真实账号、不发送实际开门请求。临时测试目录位于本文件夹内，结束后清理；测试不会覆盖真实 `session.json`。

## 参考来源与验证范围

本项目的 HTTP 请求主要根据公开客户端和协议资料移植，再与本地 5.3.3 APK 静态分析交叉核对，并对短信发送接口做了实际测试。它不是从当前 App 完整抓包后恢复的客户端，也不是亲邻官方 SDK。

### 参考项目

| 来源 | 本项目参考的内容 | 限制 |
| --- | --- | --- |
| [QinlinOpen / QinlinApi.kt](https://github.com/rponeawa/QinlinOpen/blob/969d2dd6e90085cd83c2aa74944e723e686dee5a/app/src/main/java/top/rpone/qinlinopen/data/QinlinApi.kt) | 短信验证码、手机号加密、验证码登录、小区和门禁列表、请求签名、网络开门 | 参考客户端版本为 5.2.6，versionCode 为 3146 |
| [qinlin-remote-open / PROTOCOL.md](https://github.com/ship-it-th1/qinlin-remote-open/blob/main/docs/PROTOCOL.md) | 网络开门的地址、字段、签名说明、成功响应及 session 探测接口 | 记录的是 5.2.6 协议，不保证新版服务端完全兼容 |
| [qinlin-remote-open / RESEARCH.md](https://github.com/ship-it-th1/qinlin-remote-open/blob/main/docs/RESEARCH.md) | Flutter 网络栈、静态字符串分析与动态抓包的区别 | 属于该项目作者的研究记录，不等于本项目复现了其中全部步骤 |
| [QinlinClient / CommonClient.py](https://github.com/shacha086/QinlinClient/blob/91ae82e7af1150280348c0dabda0c1735e8fabd6/CommonClient.py) | 排查 403 时再次核对短信签名字段与请求头位置 | 本地修复仍以实际请求对照结果为依据 |

### 本地 APK 静态证据

分析对象为包名 `com.qinlin.edoor` 的 5.3.3 APK，SHA-256 为：

```text
0769fdc23948ccfb5ef683493bdb8192e5520411878a15c58989da0b4b9c751b
```

Java 层使用 JADX 反编译，Flutter 层从 `lib/arm64-v8a/libapp.so` 提取字符串。主要发现：

| 字符串 | `libapp.so` 文件字节偏移 | 说明 |
| --- | --- | --- |
| `open/doorcontrol/v2/open` | `0xd7231` | 网络开门接口路径 |
| `interfaceOnOpenDoor` | `0x17ed7e` | 开门相关方法标识 |
| `_OpenDoorNetwork` | `0x16071a` | 网络开门相关实现标识 |
| `ParamSignUtil` | `0xc20df` | 参数签名工具标识 |
| `&key=qiAnlPinP` | `0x1b128d` | 与公开实现吻合的签名尾部常量 |

此外还存在 `member/sms/sendSecurityCode`、`app/v1/login`、`app/user/v2/communityInfo`、`app/user/v2/queryUserDoorByCacheNew` 以及 `sessionId`、`doorControlId`、`communityId` 等字段。

这些偏移是字符串的文件位置，不是函数地址或已恢复的调用关系。字符串吻合不能证明新版完整参数、签名算法和服务端行为均与旧版相同。官方 App 在模拟器中启动崩溃，因此没有取得其登录后业务请求的完整动态抓包；也没有完整恢复 Flutter AOT 的 Dart 源码。

静态分析产物保留在项目外的原分析目录中，但本文件夹运行和测试不依赖 APK、反编译工具或那些产物。

### 实际验证状态

截至 2026-11-23：

| 功能 | 来源和验证情况 |
| --- | --- |
| 发送短信验证码 | 已使用本人授权号码测试，服务端成功受理；这不等于证明短信实际送达 |
| 验证码登录 | 根据公开实现移植，尚未用真实验证码验证 |
| 检查 session | 根据公开协议中的探测接口实现，尚未用有效真实会话验证 |
| 获取小区、门禁列表 | 公开实现与 APK 路径吻合，尚未用真实账号验证 |
| 网络开门 | 公开协议与 APK 字符串吻合，尚未验证实际开门 |

离线测试使用模拟响应验证程序行为，不代表上述服务端接口已全部可用。

## 实现说明

### 交互流程与会话

```text
启动 → 读取同目录 session.json → 检查 session
    ├─ 无会话或会话失效 → 手机号 → 请求验证码 → 输入验证码 → 登录并保存
    └─ 会话有效 → 直接继续
→ 查询账号已有小区 → 查询各小区门禁 → 展示去重后的列表
→ 用户选择序号 → 构造一次新请求 → 开门并显示结果
```

对应实现为 `run()`、`Client.check_session()`、`Client.login()`、`Client.doors()` 和 `Client.open_door()`。会话文件还保存首次生成的设备标识 `deviceId`。手机号与验证码只用于本次交互，不写入会话文件。

会话探测失败时，仅明确的会话失效响应触发重新登录；网络故障或其他业务错误不会被直接当作登录过期。查询门禁时若服务端明确报告失效，会重新登录并再次查询；开门请求失败不会自动重发。

### 接口与参数位置

业务接口基址为 `https://mobileapi3.qinlinkeji.com/api`。

| 操作 | 方法与地址 | 参数放置 |
| --- | --- | --- |
| 短信验证码 | `POST https://gateway2.qinlinkeji.com/member/sms/sendSecurityCode` | JSON body 为 `mobile`；签名字段放在请求头 |
| 登录 | `POST /app/v1/login` | `sessionId` 放查询串，首次为空；签名后的 `mobile`、`smsCode`、`appChannel` 等放 JSON body |
| 会话检查 | `GET https://qapp2.qinlinkeji.com/app/v1/userConfig/getSysUserConfig` | `sessionId` 放查询串 |
| 小区列表 | `POST /app/user/v2/communityInfo` | `sessionId` 放查询串；`method=communityInfo` 等签名字段放 JSON body |
| 门禁列表 | `POST /app/user/v2/queryUserDoorByCacheNew` | `sessionId` 放查询串；`communityId` 等签名字段放 multipart 表单 |
| 网络开门 | `POST /open/doorcontrol/v2/open` | 所有业务参数放查询串，请求体为空 |

`Client.request()` 负责 TLS 请求、超时、JSON 解析和脱敏错误信息，禁止自动跟随重定向，也不自动重试。Python 标准库负责网络与 JSON；手机号 AES 加密通过 OpenSSL 子进程完成，手机号从标准输入传入，不放在命令行参数中。

### 短信签名与登录加密

短信请求头包括 `appid`、`version`、`timestamp`、`nonce` 和 `sign`。签名原文格式为：

```text
appid={SMS_APP_ID}&mobile={手机号}&nonce={四位随机数}&timestamp={毫秒时间戳}&version=v2&appsecret={SMS_APP_SECRET}
```

对原文做 UTF-8 编码，计算 MD5，并输出大写十六进制作为 `sign`。协议常量见主脚本中的 `SMS_APP_ID` 和 `SMS_APP_SECRET`。

验证码登录时，手机号采用 AES-128-ECB、PKCS#7 填充，加密结果转为大写十六进制。AES 密钥见 `AES_KEY`；OpenSSL 的 `enc -aes-128-ecb` 默认块填充满足这一处理方式。短信发送接口使用原手机号，登录接口使用加密后的手机号。

### 业务请求签名与开门

`Client.signed_fields()` 为每次业务请求生成当前毫秒时间戳、五位随机 `nonce` 和客户端版本号。签名时加入 `token={sessionId}`，按字段名排序，通过 `urlencode(..., safe=':')` 编码，再追加 `&key=qiAnlPinP`，最后计算 UTF-8 原文的 MD5 大写十六进制。

这里遵循参考 Kotlin 实现的编码规则，不是将任意 JSON 字符串直接求 MD5。实际请求携带的会话字段叫 `sessionId`；只有签名原文中使用 `token`。

开门请求的查询字段为：

```text
sessionId, appChannel, communityId, doorControlId,
timestamp, version, nonce, sign
```

接口地址和已有权限的门禁 ID 可以复用，但每次调用都会重新生成时间戳、随机数和签名。没有验证服务端是否允许完整旧请求重放，不能把同一个固定 URL 视为永久有效的开门链接。

通用业务成功判定由 `require_success()` 完成；开门还要求响应 `data.openDoorState == 1` 才显示服务端报告成功。该结果仍需与实际门状态核对，HTTP 200 本身不等于门已打开。

### HTTP 403 修复依据

短信请求曾收到 HTTP 403，JSON 内容为：

```json
{"code":1,"message":"验签失败，缺少必须的签名字段!","success":false}
```

对照测试中，原 Python 请求失败，curl 请求通过；进一步将 Python 实际发出的请求头统一为小写后，也进入了服务端业务处理。最终使用本人号码的请求获得成功受理。因此实现 `LowercaseHTTPSConnection.putheader()` 和 `LowercaseHTTPSHandler`，让请求头在发送时保持小写。

这是当前网关或链路的实际兼容性处理，并不表示 HTTP 标准要求字段名区分大小写，也没有证明具体是哪一层造成差异。修复没有关闭 TLS 证书校验，也没有绕过服务端验签。

### 版本配置与已知限制

默认使用 5.2.6 / 3146 的版本信息。支持 `QINLIN_VERSION`、`QINLIN_VERSION_CODE`、`QINLIN_CHANNEL`、`QINLIN_VENDOR` 环境变量；不建议仅凭猜测修改版本号。默认请求头还包括设备标识 `openid`、`qplatform=0` 和 Dart 风格 User-Agent，具体见 `Client.request()`。

接口升级、验证码风控或响应格式变化可能导致失败。脚本只处理账号已有门禁权限，不包含小区授权申请、蓝牙开门、session 自动续期、HTTP 服务封装或手机 AI 接听联动。

## 文件

```text
py_qinlinopen/
├── qinlin_open.py     # 交互客户端
├── test_qinlin.py     # 离线测试
├── README.md         # 本说明
├── .gitignore        # 排除会话、缓存和临时文件
└── session.json      # 运行时生成，不随项目分发
```
