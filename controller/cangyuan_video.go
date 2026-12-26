package controller

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/task/sora"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
)

func videoKeyHash(c *gin.Context) string {
	key := c.GetHeader("Idempotency-Key")
	if key == "" {
		return ""
	}
	scope := fmt.Sprintf("videos:%d:%d:%s", c.GetInt("id"), c.GetInt("token_id"), key)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))
}

func videoError(status int, code string) *dto.TaskError {
	return service.TaskErrorWrapperLocal(errors.New(code), code, status)
}

// Authenticate first. A replay still works after a channel is withdrawn or
// distribution now chooses a different source.
func ReplayVideo(c *gin.Context) {
	if c.Request.Method == http.MethodGet {
		task, found, err := model.GetByTaskId(c.GetInt("id"), c.Param("task_id"))
		if err == nil && found && task.Platform == constant.TaskPlatformCangyuanVideo && service.CanReadVideo(c, task) {
			c.Data(http.StatusOK, "application/json", service.CangyuanVideoResponse(task))
			c.Abort()
		}
		return
	}
	if c.Request.Method != http.MethodPost || c.Request.URL.Path != "/v1/videos" {
		return
	}
	task, taskErr := existingVideo(c)
	if taskErr != nil {
		respondTaskError(c, taskErr)
		c.Abort()
	} else if task != nil {
		c.Data(http.StatusOK, "application/json", service.CangyuanVideoResponse(task))
		c.Abort()
	}
}

func existingVideo(c *gin.Context) (*model.Task, *dto.TaskError) {
	keys := c.Request.Header.Values("Idempotency-Key")
	if len(keys) > 1 || (len(keys) == 1 && (strings.TrimSpace(keys[0]) == "" || len(keys[0]) > 255)) {
		return nil, videoError(400, "invalid_idempotency_key")
	}
	keyHash := videoKeyHash(c)
	if keyHash == "" {
		return nil, nil
	}
	row, err := model.FindMediaDispatch(keyHash)
	if err != nil {
		return nil, videoError(503, "video_lookup_failed")
	}
	if row == nil {
		return nil, nil
	}
	if c.ContentType() != "application/json" || c.Request.URL.RawQuery != "" {
		return nil, videoError(400, "unsupported_video_request")
	}
	task, err := model.GetTaskByRowID(row.TaskRowID)
	if err != nil || task.Platform != constant.TaskPlatformCangyuanVideo || !service.CanReadVideo(c, task) {
		return nil, videoError(409, "video_owner_conflict")
	}
	store, err := common.GetBodyStorage(c)
	if err != nil {
		return nil, videoError(400, "invalid_video_body")
	}
	raw, err := store.Bytes()
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != row.BodyHash {
		return nil, videoError(409, "idempotency_key_conflict")
	}
	return task, nil
}

func submitCangyuanVideo(c *gin.Context, info *relaycommon.RelayInfo, store common.BodyStorage) (*model.Task, *dto.TaskError) {
	info.InitChannelMeta(c)
	if c.Request.URL.Path != "/v1/videos" || c.ContentType() != "application/json" || c.Request.URL.RawQuery != "" ||
		info.ChannelIsMultiKey || info.TokenId <= 0 || info.SkipTokenQuota || info.IsPlayground {
		return nil, videoError(400, "unsupported_video_request")
	}
	if task, taskErr := existingVideo(c); task != nil || taskErr != nil {
		if info.Billing != nil {
			info.Billing.Refund(c)
		}
		return task, taskErr
	}
	info.UpstreamModelName = info.OriginModelName
	if err := helper.ModelMappedHelper(c, info, nil); err != nil {
		return nil, videoError(400, "invalid_video_mapping")
	}
	route := service.NewCangyuanRoute(info.ChannelBaseUrl, info.ApiKey, info.ChannelSetting.Proxy)
	if route == nil || len(info.ParamOverride) > 0 || len(info.HeadersOverride) > 0 {
		return nil, videoError(400, "invalid_video_route")
	}
	raw, err := store.Bytes()
	if err != nil {
		return nil, videoError(400, "invalid_video_body")
	}
	body, err := sora.CangyuanBody(c.Request.Context(), raw, info.OriginModelName, info.UpstreamModelName)
	if err != nil {
		return nil, service.TaskErrorWrapperLocal(err, "invalid_video_request", http.StatusBadRequest)
	}
	info.Action = constant.TaskActionGenerate
	price, err := helper.ModelPriceHelperPerCall(c, info)
	if err != nil || !price.UsePrice || price.ModelPriceUnit != types.ModelPriceUnitRequest || info.TieredBillingSnapshot != nil {
		return nil, videoError(400, "video_request_price_required")
	}
	info.PriceData = price
	info.ForcePreConsume = true
	if apiErr := service.ReconcileBillingReservation(c, price.Quota, info); apiErr != nil {
		if task, taskErr := existingVideo(c); task != nil || taskErr != nil {
			if info.Billing != nil {
				info.Billing.Refund(c)
			}
			return task, taskErr
		}
		return nil, service.TaskErrorFromAPIError(apiErr)
	}
	info.PublicTaskID = model.GenerateTaskID()
	task := model.InitTask(constant.TaskPlatformCangyuanVideo, info)
	task.Action = info.Action
	task.Status = model.TaskStatusQueued
	task.Properties.UpstreamModelName = ""
	task.PrivateData.RequestPath = "/v1/videos"
	task.PrivateData.BillingContext = &model.TaskBillingContext{
		OriginModelName: info.OriginModelName, ModelPrice: price.ModelPrice, ModelPriceUnit: price.ModelPriceUnit,
		GroupRatio: price.GroupRatioInfo.GroupRatio, PerCallBilling: true,
	}
	task.Dispatch = route.NewDispatch(videoKeyHash(c), raw, "")
	dispatch := task.Dispatch
	if err := service.HandoffTaskBilling(c, info, task, "", price.Quota); err != nil {
		// Concurrent claim losers must release only their own reservation.
		if info.Billing != nil {
			info.Billing.Refund(c)
		}
		if winner, taskErr := existingVideo(c); winner != nil || taskErr != nil {
			return winner, taskErr
		}
		return nil, videoError(503, "video_handoff_failed")
	}
	service.AttachChannelMetricUsageAfterSettlement(c, service.ChannelMetricUsage{}, price.Quota, nil)
	// Commit-error reconciliation reloads the Task without transient fields.
	task.Dispatch = dispatch
	route.Submit(task, body)
	saved, err := model.GetTaskByRowID(task.ID)
	if err != nil {
		// Never expose a speculative terminal state on a failed readback.
		task.Status = model.TaskStatusQueued
		task.Progress = "0%"
		return task, nil
	}
	return saved, nil
}

func ReconcileCangyuanVideo(c *gin.Context) {
	var input struct {
		RowID      int64  `json:"task_row_id"`
		LocalID    string `json:"task_id"`
		ProviderID string `json:"provider_id"`
		Rejected   bool   `json:"confirmed_rejected"`
	}
	if common.DecodeJson(c.Request.Body, &input) != nil ||
		service.ReconcileVideo(input.RowID, input.LocalID, input.ProviderID, input.Rejected, c.GetInt("id")) != nil {
		c.JSON(http.StatusConflict, gin.H{"success": false, "message": "Video reconciliation conflict"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}
