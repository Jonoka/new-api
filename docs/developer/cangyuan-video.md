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

## 普通视频主线与混合备线

普通 Sora 和 OpenAI 视频主线保留原生任务协议。适用入口为 `POST /v1/videos`、`POST /v1/video/generations` 和原生任务的 `POST /v1/videos/{id}/remix`。专渠只接受第一个入口。不同入口各自按用户、令牌和幂等键隔离。相同入口重放须使用相同请求体字节和查询串。普通未带键的正常提交沿用原适配器，响应异常时在收到回执或传输失败后交接；无键新请求之间没有去重保障。

带键的令牌请求先预扣，发送前将本站任务、唯一键摘要、原生协议、路由指纹和日志事实绑定到预扣记录。普通主线发送中为 SUBMITTED，对外显示 queued。同键同体返回原订单，异体返回 409。明确拒绝且没有回执时，原请求可在同一订单下依既有策略切线。普通规格档位只用于该次普通尝试，专渠用冻结的公开基础单价及最终组倍率。存在受理可能时禁止跟随重定向或转投。进程失联后租约恢复会为可能受理的订单保留原扣款并交接，已确认未受理的预扣可释放。该保障适用于上述原生视频和专渠，其他提供方协议独立处理。

带号的 202、504 等回执使用原渠道、地址、代理和匹配原指纹的有效凭据轮询。多凭据按指纹定位，变更后禁止换用其他凭据。普通 HTTP 主线沿用已配置的原地址，专渠要求 HTTPS 单凭据。普通主线的 completed、succeeded 和 success 可直接使用本站 `GET /v1/videos/{id}/content` 取片。取片仍校验用户、令牌权限、原路由和服务端抓取策略。failed 和 cancelled 触发一次退款。专渠仍以有效 HTTPS 结果链接为成功条件。

已绑号但凭据丢失或持续无法续查时，先核实原单和提供方账单。优先恢复原路由。两分钟后 root 可在上述对账入口同时提交 task_row_id、task_id 和原 provider_id。确认失败且无费用时增加 `confirmed_failed: true`，确认成功且已取到有效交付地址时增加 `confirmed_result_url`（HTTPS）。二选一。系统在同一终态决策中记录操作人 video_operator。同一操作人重复同一结论不会重复扣费或退款。冲突、过早和错误身份返回 409。无法确认时继续保留订单。

## 交付与旧版回退

升级在主库新增 media_dispatches 表。实际回退目标为 `beb6cdc3` 对应的 `sha256:0fe8e136c7aaf0f89596f39091d7dc2505b0a043aea3693d301c85ada842aae0`。操作步骤如下。

1. 暂停提交，保留原渠道配置、凭据和轮询节点。核实无号和失联的已绑号订单，排空所有非终态任务、预留、待结算、缓存和日志事件，并核对派发表的 next_poll 已全部清零。原生协议由本站代理取片的托管订单必须在回退前下载交付，旧镜像缺少读取派发表和恢复原凭据的能力。
2. 让订单所有者在候选版通过 `GET /v1/videos/{id}` 取片，确认已下载，或确认可通过登录后的任务记录交付。若有未解决的交付问题，继续保留候选版。结果地址可能过期，避免将地址写入日志或工单。
3. 关闭专渠及其能力，排除自动路由，再按已批准的回退流程保留最新账本、任务和派发表。旧镜像不识别新平台。普通历史视频可用 `GET /v1/video/generations/{id}` 读取。新平台订单由原用户登录任务记录，通过 `GET /api/task/self?task_id={id}` 的 `data.items[0].result_url` 与 `data.items[0].data.usage` 取回链接和用量。链接失效需按原单联系提供方核实恢复，禁止重投。

托管回退在排空快照比对后，另用独立副本验证旧镜像的普通历史订单、用户任务记录和普通 Sora 新写入。验证使用合成链接，实际文件可下载性须在正式交付时单独确认。
