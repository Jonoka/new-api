# 沧元旧版 AUDIO 的 Muse 协议

这是基于共享媒体派单和 Muse 协议的整合候选。新建独立的 OpenAI 单凭据渠道，使用管理员确认的 HTTPS 根地址。保持渠道和能力禁用，准备非公开、非自动分组。`settings` 为 JSON 字符串，内容示例如下。

```json
{
  "cangyuan_audio_enabled": true,
  "cangyuan_audio_result_hosts": "files.example"
}
```

逗号分隔的精确下载域名需要按供应商确认值配置。默认关闭音频适配。旧版 AUDIO 直接配置 `muse-tts` 和 `muse-asr`，已有公开名可通过 `model_mapping` 映射至上述裸名。在公开名上配置经核价的 ModelPrice、ModelPriceUnit=request 及最终组倍率。专渠仅接收语音合成和转写，禁用参数覆盖、请求头覆盖及代理。主节点开启任务轮询。

## 请求与响应

- 在已明确选用的独立渠道上完成本站模型映射，向 Parse 传入已经鉴权的公开名及映射后的裸名。旧版 AUDIO 可直接使用 muse-tts 或 muse-asr。
- POST /v1/audio/speech 使用 JSON，保留 input、voice、response_format。缺省 mp3，另支持 wav、opus、pcm。POST /v1/audio/transcriptions 使用 multipart，保留 file、language、prompt、temperature、response_format，缺省 json，另支持 text、verbose_json。两个入口均接受布尔 async。
- 上游统一请求异步交付。一次 Submit 只发送一次 POST。把回执 ID 交给派单记录后，按建议间隔 5 到 10 秒或上游 Retry-After 调用 GET /v1/audio/tasks/{id}。504 中的有效任务号可以继续查询。网络中断、无效回包、结果不可用等不确定状态需要继续查询或对账。
- 同步客户在完成后取得二进制或转写，显式异步客户及同步等待超时的客户取得本地任务号。投影只使用经所属用户与令牌核验的本地任务号。失败只公开固定错误，保留合法分段和逐词时间戳。
- 结果仅从管理员明确许可的 HTTPS 主机取回。禁用重定向和代理，连接时校验目标 IP，只向渠道源站发送授权头。语音 JSON 上限 1 MiB，转写 multipart 总上限 33 MiB，任务回包上限 4 MiB，音频上限 32 MiB。按请求格式检查 MIME 及音频结构。裸 PCM 仅能检查媒体类型、长度和已知错误特征。
- 异步语音成功时将已校验的字节编码成 `data[].url` 内的 data URI，避免泄露带签名的下载地址。语音只接受单个结果，转写按数组顺序拼接原文并保留空白。

## 受理与结算边界

504 先独立核对 `X-Cangyuan-Task-Id`、`id` 和 `task_id`。数字状态及异构结果不参与身份判断。编号冲突、身份无效、截断和超限回包保持待核，同键只读取原单。纯文本超时可用唯一的合法响应头编号续查。

WAV 支持整数 PCM 的 8、16、24、32 位，IEEE 浮点的 32、64 位及相应的 WAVE_FORMAT_EXTENSIBLE 封装。核对采样率、位深、通道、字节率、块和帧长度，完整读取所有数据块。损坏音频禁止交付，已知任务按退避策略重查。

`Submit` 与 `Poll` 返回内部快照。先保存已校验的 ProviderID，即使 `ErrArtifact` 也要保留该编号以便重查。`ErrRejected` 只用于有结构化拒绝证据且无受理编号的提交。`ErrUncertain` 保持待查。轮询出错不能推断任务失败。`Render` 在终态执行结果校验，只有成功取得有效响应后才能按 completed 或 failed 提交对应账务决策。等待超时的 504 回执保持原任务待查。

## 接线条件与验证

受理先按最终分组和公开名完成按次预扣，再在共享派单事务内绑定渠道、凭据版本、格式和任务类型。一个受理只派单一次。`Idempotency-Key` 按路由、用户和令牌隔离。语音按原 JSON 字节核对，转写按字段、扩展名及文件字节核对。冲突返回 409。省略该头表示独立新单。

`GET /v1/audio/tasks/{id}` 限原用户及原令牌，仍需满足有效期、分组、模型与 IP 权限。额度用尽后仍可查询和同键读取。同步请求在收到受理后最多等待约 65 秒，未知受理可提前返回 504 和本地任务号。客户端应继续查单。需要呈现给客户的错误采用固定内容。

`media_dispatches` 与账务共用受理和恢复。轮询按渠道原凭据指纹校验，凭据变化后暂停，恢复原配置可续查。退役前先撤能力并保留该渠道的密钥、地址和专用设置，直到全部结清。受理不明禁止自动重发。核实原单后满 120 秒由 root 使用 `POST /api/task/cangyuan/reconcile`，传 `audio=true`、内部 `task_row_id`、本地 `task_id` 及经核实的 `provider_id`，或仅以 `confirmed_rejected=true` 确认拒单。两种操作互斥。查询失败或无法校验结果时保留订单，继续查询或人工对账。

新增 `audio_task_results`，用内部任务行号关联单份通过校验的结果。该表保存转写或带 data URI 的语音任务响应，与胜出的终态决策同事务持久化。任务提交的文件和原文不进入该表。只在账务成功发布后交付，避免通过任务历史、图片、视频和音乐接口读取。该表随数据库备份保留，当前没有自动清理。

已绑号后，只有 root 确认上游失败且未收费，才可在派单满 120 秒后向同一对账入口提交 `audio=true`、`task_row_id`、`task_id`、原 `provider_id`、`confirmed_failed=true` 和 `confirmed_unbilled=true`。核对时使用可信的原单记录。凭据丢失、结果过期、超时或校验失败本身只触发退避。账务事务会锁定任务与派单，按原始身份核验，首个终态生效。相同操作人重复提交同一失败决定可继续未完成的结算。已发布的成功结果和相反终态拒绝覆盖。

降级前撤回专渠和能力，确认没有未交付的客户结果，排空任务、账务、缓存和日志工作。保留新表。旧版 beb6cdc3 可读历史状态和继续普通音频，但不能通过新查单入口交付音频。需恢复候选版本再取历史结果。托管演练使用当前生产镜像摘要的独立数据库副本。

GitHub 托管运行 `go test -race ./relay/channel/cangyuanaudio -count=1`、三库具名测试和双实例 Redis 真实路由演练。合成 TLS 源站使用管理员配置的 HTTPS 地址及一次性测试证书。下载域名只允许公开地址和 443 端口。上游授权、结果域名和付费行为仍待单独验证。

复核用例 `TestMuseIsolatedHTTPS` 由托管脚本 `scripts/ci/muse-isolated-https.sh` 在独立 Linux 网络和挂载命名空间运行。它只有回环接口，本地模拟公开 IP 并单独签发测试证书，测试进程以普通用户运行。合成下载经过正式域名、IP、TLS 和 443 端口校验。Gin 认证、选渠、语音 POST、任务 GET、SQLite 账务、WAV 解码、重放及轮询与人工失败的竞争均需具名 PASS。容器重启与永久失钥后对账由 `MuseBoundFailureAfterRestart` 核对。
