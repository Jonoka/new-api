# 沧元旧版 AUDIO 的 Muse 协议

`relay/channel/cangyuanaudio` 是独立协议包。当前批次只供开发和合成验证。生产接线依赖共享媒体任务派单、凭据绑定、恢复和对账机制。

## 请求与响应

- 在已明确选用的独立渠道上完成本站模型映射，向 Parse 传入已经鉴权的公开名及映射后的裸名。旧版 AUDIO 可直接使用 muse-tts 或 muse-asr。
- POST /v1/audio/speech 使用 JSON，保留 input、voice、response_format。缺省 mp3，另支持 wav、opus、pcm。POST /v1/audio/transcriptions 使用 multipart，保留 file、language、prompt、temperature、response_format，缺省 json，另支持 text、verbose_json。两个入口均接受布尔 async。
- 上游统一请求异步交付。一次 Submit 只发送一次 POST。把回执 ID 交给派单记录后，按建议间隔 5 到 10 秒或上游 Retry-After 调用 GET /v1/audio/tasks/{id}。504 中的有效任务号可以继续查询。网络中断、无效回包、结果不可用等不确定状态需要继续查询或对账。
- 同步客户在完成后取得二进制或转写，显式异步客户及同步等待超时的客户取得本地任务号。投影只使用经所属用户与令牌核验的本地任务号。失败只公开固定错误，保留合法分段和逐词时间戳。
- 结果仅从管理员明确许可的 HTTPS 主机取回。禁用重定向和代理，连接时校验目标 IP，只向渠道源站发送授权头。语音 JSON 上限 1 MiB，转写 multipart 总上限 33 MiB，任务回包上限 4 MiB，音频上限 32 MiB。按请求格式检查 MIME 及音频结构。裸 PCM 仅能检查媒体类型、长度和已知错误特征。
- 异步语音成功时将已校验的字节编码成 `data[].url` 内的 data URI，避免泄露带签名的下载地址。语音只接受单个结果，转写按数组顺序拼接原文并保留空白。

## 受理与结算边界

`Submit` 与 `Poll` 返回内部快照。先保存已校验的 ProviderID，即使 `ErrArtifact` 也要保留该编号以便重查。`ErrRejected` 只用于有结构化拒绝证据且无受理编号的提交。`ErrUncertain` 保持待查。轮询出错不能推断任务失败。`Render` 在终态执行结果校验，只有成功取得有效响应后才能按 completed 或 failed 提交对应账务决策。等待超时的 504 回执保持原任务待查。

## 接线条件与验证

共享派单事务必须先按最终分组和公开名的 ModelPrice、ModelPriceUnit=request 完成唯一受理。选定的渠道、凭据版本、格式和任务类型随任务绑定。拒绝跨用户访问，复用终态决策、退款和日志投递，提交结果后再交付。异常提交禁止自动重发。启用前需通过真实路由、跨用户、重启恢复、并发扣退和老渠道回归。本批次没有数据库迁移，回退仅需撤回源码。

GitHub 托管运行 `go test -race ./relay/channel/cangyuanaudio -count=1`，使用测试进程内的 TLS 服务和合成音频。上游授权、结果域名和付费行为仍待单独验证。
