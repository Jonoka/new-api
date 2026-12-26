package controller

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	audio "github.com/QuantumNous/new-api/relay/channel/cangyuanaudio"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
)

func dedicatedAudio(c *gin.Context) bool {
	settings, _ := common.GetContextKeyType[dto.ChannelOtherSettings](c, constant.ContextKeyChannelOtherSetting)
	return settings.CangyuanAudioEnabled
}

func audioError(code int, message string) *types.NewAPIError {
	return types.NewErrorWithStatusCode(errors.New(message), types.ErrorCodeInvalidRequest, code, types.ErrOptionWithSkipRetry())
}

func parseAudio(c *gin.Context, public, mapped string) (*audio.Order, error) {
	if c.Request.URL.RawQuery != "" {
		return nil, audio.ErrRequest
	}
	store, err := common.GetBodyStorage(c)
	if err != nil {
		return nil, err
	}
	reader, err := store.NewReader()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	req := c.Request.Clone(c.Request.Context())
	req.Body = reader
	return audio.Parse(req, public, mapped)
}

// Replay runs after authentication and before selection. Exhausted tokens
// reach only their own original order, including after a channel is withdrawn.
func ReplayAudio(c *gin.Context) {
	if c.Request.Method == http.MethodGet {
		AudioTaskFetch(c)
		c.Abort()
		return
	}
	task, err := lookupAudioWinner(c, !c.GetBool("token_unlimited_quota") && c.GetInt("token_quota") <= 0)
	if err != nil {
		c.AbortWithStatusJSON(err.StatusCode, gin.H{"error": err.ToOpenAIError()})
	} else if task != nil {
		deliverAudio(c, task, false)
		c.Abort()
	}
}

// The first request may have taken the last unit of quota just before it
// commits the dispatch. Briefly allow that transaction to become visible.
func lookupAudioWinner(c *gin.Context, wait bool) (*model.Task, *types.NewAPIError) {
	if !wait || c.GetHeader("Idempotency-Key") == "" {
		return existingAudio(c)
	}
	for _, delay := range []time.Duration{20, 50, 100, 200, 400} {
		task, err := existingAudio(c)
		if task != nil || err != nil {
			return task, err
		}
		select {
		case <-c.Request.Context().Done():
			return nil, audioError(503, "audio_lookup_cancelled")
		case <-time.After(delay * time.Millisecond):
		}
	}
	return existingAudio(c)
}

func existingAudio(c *gin.Context) (*model.Task, *types.NewAPIError) {
	key := service.VideoKeyHash(c)
	if key == "" {
		return nil, nil
	}
	row, err := model.FindMediaDispatch(key)
	if err != nil {
		return nil, audioError(503, "audio_lookup_failed")
	}
	if row == nil {
		return nil, nil
	}
	task, err := model.GetTaskByRowID(row.TaskRowID)
	if err != nil {
		return nil, audioError(503, "audio_lookup_failed")
	}
	if task.Platform != constant.TaskPlatformCangyuanAudio || !service.CanReadVideo(c, task) || task.PrivateData.RequestPath != c.Request.URL.Path {
		return nil, audioError(409, "audio_owner_conflict")
	}
	order, err := parseAudio(c, task.Properties.OriginModelName, task.Properties.UpstreamModelName)
	if err != nil || len(c.Request.Header.Values("Idempotency-Key")) != 1 || order.BodyHash != row.BodyHash {
		return nil, audioError(409, "idempotency_key_conflict")
	}
	return task, nil
}

func AudioTaskFetch(c *gin.Context) {
	task, err := model.OwnedAudioTask(c.GetInt("id"), c.GetInt("token_id"), c.Param("task_id"))
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if task == nil || !service.CanReadVideo(c, task) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	deliverAudio(c, task, true)
}

func relayCangyuanAudio(c *gin.Context, speechHash string) (*relaycommon.RelayInfo, *types.NewAPIError) {
	info, err := relaycommon.GenRelayInfo(c, types.RelayFormatTask, nil, nil)
	if err != nil {
		return nil, audioError(400, "invalid_audio_request")
	}
	info.InitChannelMeta(c)
	common.SetContextKey(c, constant.ContextKeyRelayInfo, info)
	service.MarkChannelMetricTaskRequest(c)
	service.BindChannelMetricRelayInfo(c, info)
	keys := c.Request.Header.Values("Idempotency-Key")
	if len(keys) > 1 || (len(keys) == 1 && (strings.TrimSpace(keys[0]) == "" || len(keys[0]) > 255)) {
		return info, audioError(400, "invalid_idempotency_key")
	}
	if info.ChannelType != constant.ChannelTypeOpenAI || info.ChannelIsMultiKey || info.TokenId <= 0 || info.IsPlayground || info.SkipTokenQuota ||
		info.ChannelSetting.Proxy != "" || len(info.ParamOverride) > 0 || len(info.HeadersOverride) > 0 || info.ChannelOtherSettings.CangyuanVideoEnabled {
		return info, audioError(400, "invalid_audio_route")
	}
	if err := helper.ModelMappedHelper(c, info, nil); err != nil {
		return info, audioError(400, "invalid_audio_mapping")
	}
	order, err := parseAudio(c, info.OriginModelName, info.UpstreamModelName)
	if err != nil {
		return info, audioError(400, "invalid_audio_request")
	}
	hosts := info.ChannelOtherSettings.CangyuanAudioResultHosts
	if order.Type == "speech" && strings.Trim(hosts, " ,") == "" {
		return info, audioError(400, "audio_result_hosts_required")
	}
	route, err := service.NewAudioRoute(info.ChannelBaseUrl, info.ApiKey, hosts)
	if err != nil {
		return info, audioError(400, "invalid_audio_route")
	}
	defer route.Client.Close()
	info.Action = order.Type
	price, err := helper.ModelPriceHelperPerCall(c, info)
	if err != nil || !price.UsePrice || price.ModelPriceUnit != types.ModelPriceUnitRequest || info.TieredBillingSnapshot != nil {
		return info, audioError(400, "audio_request_price_required")
	}
	info.ForcePreConsume = true
	service.EnsureTaskSubmissionIdentity(info)
	admissionErr := service.ReconcileBillingReservation(c, price.Quota, info)
	task := model.InitTask(constant.TaskPlatformCangyuanAudio, info)
	task.Status = model.TaskStatusQueued
	task.Action = order.Type
	task.PrivateData.RequestPath = c.Request.URL.Path
	task.PrivateData.AudioFormat = order.Format
	task.PrivateData.AudioAsync = order.Async
	task.PrivateData.BillingContext = &model.TaskBillingContext{
		OriginModelName: info.OriginModelName, ModelPrice: price.ModelPrice, ModelPriceUnit: price.ModelPriceUnit,
		GroupRatio: price.GroupRatioInfo.GroupRatio, PerCallBilling: true,
	}
	dispatch := route.NewDispatch(service.VideoKeyHash(c), nil, "")
	dispatch.BodyHash = order.BodyHash
	if speechHash != "" {
		dispatch.BodyHash = speechHash
	}
	task.Dispatch = dispatch
	if admissionErr == nil && service.HandoffTaskBilling(c, info, task, "", price.Quota) == nil {
		service.AttachChannelMetricUsageAfterSettlement(c, service.ChannelMetricUsage{}, price.Quota, nil)
		task.Dispatch = dispatch
		// The durable owner survives every error after this point. Ignore
		// speculative in-memory status and read back only committed outcomes.
		if err := route.DispatchAudio(task, order, info); err != nil {
			common.SysError("audio dispatch pending reconciliation for row " + strconv.FormatInt(task.ID, 10))
		}
		saved, err := model.GetTaskByRowID(task.ID)
		if err != nil {
			task.Status = model.TaskStatusQueued
			writeAudioResponse(c, task, false, 5)
		} else {
			deliverAudio(c, saved, false)
		}
		return info, nil
	}
	if info.Billing != nil {
		info.Billing.Refund(c)
	}
	if winner, lookupErr := lookupAudioWinner(c, true); lookupErr != nil {
		return info, lookupErr
	} else if winner != nil {
		deliverAudio(c, winner, false)
		return info, nil
	}
	if admissionErr != nil {
		return info, admissionErr
	}
	return info, audioError(503, "audio_handoff_failed")
}

func deliverAudio(c *gin.Context, task *model.Task, lookup bool) {
	if !lookup && !task.PrivateData.AudioAsync {
		deadline := time.Now().Add(65 * time.Second)
		for task.Status == model.TaskStatusQueued || task.Status == model.TaskStatusInProgress {
			var row model.MediaDispatch
			if err := model.DB.Where("task_row_id = ?", task.ID).Take(&row).Error; err != nil || row.ProviderID == "" || time.Now().After(deadline) {
				writeAudioResponse(c, task, false, max(5, int(row.NextPoll-time.Now().Unix())))
				return
			}
			select {
			case <-c.Request.Context().Done():
				return
			case <-time.After(time.Second):
			}
			next, err := model.GetTaskByRowID(task.ID)
			if err != nil {
				break
			}
			task = next
		}
	}
	writeAudioResponse(c, task, lookup, 5)
}

func writeAudioResponse(c *gin.Context, task *model.Task, lookup bool, retryAfter int) {
	var body []byte
	var err error
	if task.Status == model.TaskStatusSuccess {
		body, err = model.ReadAudioResult(task)
		if err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
	}
	delivery := service.AudioDelivery(task)
	delivery.Async = lookup || delivery.Async
	result, err := audio.LocalResponse(delivery, task.TaskID, task.Status.ToVideoStatus(), body, retryAfter)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	for name := range result.Header {
		c.Header(name, result.Header.Get(name))
	}
	c.Data(result.StatusCode, result.Header.Get("Content-Type"), result.Body)
}
