# 账号邮箱验证与防重放

移植 QuantumNous/new-api 的 5fc35e28、00056f5d 和 1e7d0932。两个主题都使用以下规则。

- GET /api/verification 仅在开放注册、密码注册和邮箱验证时接受请求。关闭邮箱验证时密码注册忽略提交的邮箱。POST /api/user/register 允许先修正冲突的用户名，再一次性核销验证码。
- GET /api/oauth/email/bind/start 和 POST /api/oauth/email/bind 要求有效登录会话。发码与注册共用地址策略、IP 限流与投递队列，绑定码按用户 ID 隔离，个人设置可在关闭注册时使用。
- GET /api/reset_password 和 POST /api/user/reset 要求开启密码登录。按存量邮箱原拼写投递，链接中的邮箱和令牌使用查询参数编码。用户名优先，邮箱登录和重置只接受唯一、精确匹配的有效账号。无密码账号通过找回流程设置密码。
- 合法发码请求统一返回受理结果。每个 IP 每 30 秒最多两次，所有账号邮件共享 32 个并发名额。SMTP 投递超时为 20 秒，隐式 TLS 需要受信任的服务器证书，远程 LOGIN 要求 TLS。投递失败仅撤销对应验证码。验证码保存在进程内，重启后需重新获取，多副本需要会话亲和。
- TurnstileCheckEnabled 开启后，配置匹配的 TurnstileSiteKey 和 TurnstileSecretKey。每次发码、密码注册、登录和签到都需要新令牌，请求失败或过期后刷新组件。关闭时直接按原业务流程提交。
- 邮箱去除首尾空白并转小写，注册、OAuth 新建和绑定在数据库事务内查重，软删除地址保留。旧数据按需匹配，历史重复地址需管理员核实。无需表结构迁移。回退旧版本会恢复旧的查重和会话验证行为。

## 验证

通过 GitHub 托管的 Hermes Build Docker image 工作流运行三库并发写入、验证码竞争和重放、模拟邮件及 Siteverify、开关组合和双主题交互回归。所有测试使用合成数据。
