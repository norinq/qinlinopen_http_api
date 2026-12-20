## 架构要求
- api.go负责全部的api服务
- client.go负责服务器通讯和session管理等全部原app功能
- web.go负责静态网页相关的功能，静态网页只作为API的图形化调用接口，不要有额外的保护逻辑
- 每次登录之前，都随机生成更新deviceId防止被服务器识别到特征
## API接口

## GET /api/status

## GET /api/doors
### 描述
    获取门禁信息

## GET /api/open
### 描述
    开门
### 参数:
 - communityId
 - doorControlId

## POST /api/sms
获取验证码

## POST /api/login
登录

## POST /api/logout
注销

## POST /api/open
开门
