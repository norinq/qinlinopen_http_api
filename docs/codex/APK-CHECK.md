# 亲邻开门 Android 参数核对

2026-12-19 对照 `origin/ref` 的 `qinlin_open.py` 与当时的 `image/internal/qinlin/login.go`（现已合并到 `image/src/client.go`），确认两处的短信应用 ID、短信签名密钥与手机号加密密钥逐项一致。以下两个 APK 保存在本地 `reference/`，已由现有 Git 忽略规则排除。

| 文件及下载页 | 清单 versionCode | 文件 SHA-256 |
|---|---:|---|
| [com.qinlin.edoor-5.2.4.apk](https://apkpure.net/qin-lin-kai-men/com.qinlin.edoor/download/5.2.4) | 3144 | `c755e0c100b176f446b9856020f022a8d34be4b05381fadf98657517eb3f2d97` |
| [com.qinlin.edoor-5.3.5.apk](https://www.32r.com/app/122433.html) | 3156 | `61be770bd37bbd180f8dacdf00342d3a083e426dabf0eab8bb669d1cbba081c4` |

两个 AndroidManifest.xml 的包名均为 `com.qinlin.edoor`。从两份 APK 的 v2 签名块读取的证书 SHA-256 均为 `03b54703dc8e858f8df75a1a5a87f375b1f6dadd84391a95451a10ad268de9ae`。下载页可能更新，以文件摘要和清单为准。来源均为第三方，未独立验证官方签名或安装运行。

逐项解压读取两个包的全部 ZIP 条目，按现有三个参数的完整字符串进行精确比对。两版均在 `lib/arm64-v8a/libapp.so` 中各命中一次，且均含短信请求和登录接口路径。两个样本之间未观察到参数变化。未核对全部中间版本。

静态匹配仅证明包中包含这些值。运行时选用的配置、服务端是否接受请求、后续版本是否轮换参数仍需分别验证。Go 服务直接使用已核对的三项常量。仅凭本次结果无法确定短信报错原因。
