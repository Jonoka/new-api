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

升级在主库新增 media_dispatches 表。回退前停止接单，处理所有待核订单并排空未终结任务、预留、待结算、缓存和日志事件。保留最新账本和新增表，旧版运行期间关闭专渠。托管验证覆盖模拟提供方、重复请求、超时、失败退款、三库和并发账务、两次启动及上一镜像回退。
