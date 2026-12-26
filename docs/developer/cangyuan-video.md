# 沧元视频专渠

首批支持单条异步视频。通过管理员渠道 API 创建独立的 Sora 渠道，保持禁用，使用隔离分组、单独的视频凭据和经核验的供应商 HTTPS 根地址。分组排除公开路由与自动回退。将以下片段合入渠道配置，使用管理端现有的字符串 JSON 字段。

```json
{
  "models": "sd27-seedance-2.0-fast",
  "settings": "{\"cangyuan_video_enabled\":true}",
  "model_mapping": "{}"
}
```

旧版 VIDEO 直传裸名。新版另建独立渠道、凭据和分组，只有管理员可将同一公开名映射为 `dreamina-seedance-2.0-fast@ID70376`。在本地为公开名设置 ModelPrice 和 ModelPriceUnit 的 request 单位，按最终分组倍率计费。使用明确的按条售价。请先核验专用凭据的授权与具体来源报价。普通 Sora、生图和语音使用原有处理。

## 提交与查询

`POST /v1/videos` 使用 application/json。示例请求如下。

```json
{
  "model": "sd27-seedance-2.0-fast",
  "prompt": "A lighthouse at dusk",
  "duration": 5,
  "resolution": "720p",
  "aspect_ratio": "16:9"
}
```

时长为 4 至 15 整秒，兼容 seconds，二者同时出现须相同。可选 reference_image_urls、reference_videos、reference_audios 分别最多为 9、3、3 个公网 HTTPS 地址。首尾帧、素材上传、尺寸、额外来源字段和多结果请求均不支持。

可选 Idempotency-Key 按用户和令牌隔离。同键重试使用原 JSON 字节，换内容返回冲突。无键每次创建独立订单。提交前把唯一摘要、凭据版本、任务、原始消费事件和账务归属一起持久化。只有创建者发送一次请求。使用本站 id 调用 `GET /v1/videos/{id}`，完成后直接读取 video_url 或 data[0].url 及可用的 usage。结果链接可能过期，及时下载。

## 对账与回退

专渠启用前确认主节点任务轮询已开启。轮询按原渠道、根地址和凭据指纹续查。轮换前先排空任务，版本变化会暂停取片，恢复原配置后继续。限流、超时和未知状态会延后查询。无号订单保留账务归属，禁止重新提交。终态复用任务账务的持久决策和退款流程。

管理员可在主库只读查询以下字段，检查两分钟以上仍无号的订单。按任务、渠道、时间、金额和上游账单核实，每次只处理一单。不能确认时继续保留。

```sql
SELECT t.id, t.task_id, t.channel_id, t.submit_time, t.quota
FROM tasks t JOIN media_dispatches d ON d.task_row_id = t.id
WHERE d.provider_id = '' AND NOT d.rejected AND t.status = 'QUEUED';
```

仅 root 可通过 `POST /api/task/cangyuan/reconcile` 提交 JSON。必填 task_row_id（内部整数）和 task_id（本站公开号），另填已核实的 provider_id，或在已确认上游拒绝且无费用时填 confirmed_rejected 为 true。两者互斥。重复、过早和冲突操作返回 409。系统记录操作人，后台按原渠道查询或执行一次退款。

订阅扣费记录保留预扣账期。已跨期的退款只结清令牌、用量计数和退款日志，当前订阅用量按新账期保留。历史记录缺少账期时沿用原有退款逻辑。额度耗尽后，原用户可用原令牌查询已持久化的专渠订单并重放相同请求，仍须满足有效期、状态、IP、模型和分组权限。新单需要重新准入。

普通 Sora 或 OpenAI 主线提交到 `/v1/videos` 后，如果响应带号但 HTTP 异常，或写出请求后失联，系统按主线的原计价保留订单，由同一派发表跟踪。已获单号则按原渠道续查，无号则按上述流程对账。明确拒绝且无号时仍适用原重试策略。普通成功订单继续走原适配器。专渠的发送前持久化保障仅适用于开启开关的渠道。普通主线按既有流程在收到响应或传输失败后交接，若需要发送前持久化，请为该模型单独配置专渠。

## 交付与旧版回退

升级在主库新增 media_dispatches 表。实际回退目标为 `beb6cdc3` 对应的 `sha256:0fe8e136c7aaf0f89596f39091d7dc2505b0a043aea3693d301c85ada842aae0`。操作步骤如下。

1. 暂停提交，保留原渠道配置、凭据和轮询节点。核实无号订单，排空所有非终态任务、预留、待结算、缓存和日志事件，并核对派发表的 next_poll 已全部清零。
2. 让订单所有者在候选版通过 `GET /v1/videos/{id}` 取片，确认已下载，或确认可通过登录后的任务记录交付。若有未解决的交付问题，继续保留候选版。结果地址可能过期，避免将地址写入日志或工单。
3. 关闭专渠及其能力，排除自动路由，再按已批准的回退流程保留最新账本、任务和派发表。旧镜像不识别新平台。普通历史视频可用 `GET /v1/video/generations/{id}` 读取。新平台订单由原用户登录任务记录，通过 `GET /api/task/self?task_id={id}` 的 `data.items[0].result_url` 与 `data.items[0].data.usage` 取回链接和用量。链接失效需按原单联系提供方核实恢复，禁止重投。

托管回退在排空快照比对后，另用独立副本验证旧镜像的普通历史订单、用户任务记录和普通 Sora 新写入。验证使用合成链接，实际文件可下载性须在正式交付时单独确认。
