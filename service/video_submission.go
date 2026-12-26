package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
)

type videoDispatchKey struct{}

type videoDispatchOwner struct {
	task                *model.Task
	submissionID, lease string
}

// The deadline is fixed at claim time, never restarted after a process pause.
func VideoDispatchContext(parent context.Context, task *model.Task, info *relaycommon.RelayInfo) (context.Context, context.CancelFunc) {
	owner := videoDispatchOwner{task, info.TaskSubmissionID, info.TaskSubmissionLeaseToken}
	ctx := context.WithValue(parent, videoDispatchKey{}, owner)
	return context.WithDeadline(ctx, time.Unix(task.Dispatch.CreatedAt, 0).Add(model.VideoDispatchTimeout))
}

func CheckVideoDispatch(ctx context.Context) error {
	owner, ok := ctx.Value(videoDispatchKey{}).(videoDispatchOwner)
	if !ok {
		return model.ErrTaskSubmissionLeaseLost
	}
	return model.CheckVideoDispatch(ctx, owner.task, owner.submissionID, owner.lease)
}

func VideoKeyHash(c *gin.Context) string {
	key := c.GetHeader("Idempotency-Key")
	if key == "" {
		return ""
	}
	scope := "videos"
	if c.Request.URL.Path != "/v1/videos" {
		scope = c.Request.URL.Path
	}
	identity := fmt.Sprintf("%s:%d:%d:%s", scope, c.GetInt("id"), c.GetInt("token_id"), key)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
}

func VideoBodyHash(c *gin.Context, raw []byte) string {
	if c.ContentType() == "application/json" && c.Request.URL.RawQuery == "" {
		return fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00", c.ContentType(), c.Request.URL.RawQuery)
	h.Write(raw)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func NativeVideoProtocol(channelType int) string {
	if channelType == constant.ChannelTypeOpenAI {
		return model.TaskProtocolOpenAIVideoPending
	}
	return model.TaskProtocolSoraVideoPending
}

func StageNativeVideo(c *gin.Context, info *relaycommon.RelayInfo) (*model.Task, error) {
	store, err := common.GetBodyStorage(c)
	if err != nil {
		return nil, err
	}
	raw, err := store.Bytes()
	if err != nil {
		return nil, err
	}
	task := model.InitTask(constant.TaskPlatformCangyuanVideo, info)
	task.ID = info.TaskSubmissionTaskRowID
	task.Status = model.TaskStatusSubmitted
	task.Action = info.Action
	task.Quota = info.PriceData.Quota
	task.Properties.UpstreamModelName = ""
	task.Dispatch = NativeVideoRoute(info).NewDispatch(VideoKeyHash(c), raw, "")
	task.Dispatch.BodyHash = VideoBodyHash(c, raw)
	task.PrivateData.TaskProtocol = NativeVideoProtocol(info.ChannelType)
	task.PrivateData.RequestPath = c.Request.URL.Path
	task.PrivateData.BillingSource = info.BillingSource
	if task.PrivateData.BillingSource == "" {
		task.PrivateData.BillingSource = BillingSourceWallet
	}
	task.PrivateData.SubscriptionId = info.SubscriptionId
	task.PrivateData.TokenId = info.TokenId
	task.PrivateData.BillingContext = &model.TaskBillingContext{
		ModelPrice: info.PriceData.ModelPrice, ModelPriceUnit: info.PriceData.ModelPriceUnit,
		GroupRatio: info.PriceData.GroupRatioInfo.GroupRatio, ModelRatio: info.PriceData.ModelRatio,
		OtherRatios: info.PriceData.OtherRatios, BillingMeta: info.PriceData.BillingMeta,
		OriginModelName: info.OriginModelName, PerCallBilling: info.PriceData.UsePrice || info.TieredBillingSnapshot != nil || common.StringsContains(constant.TaskPricePatches, info.OriginModelName),
	}
	task.PrivateData.TieredBillingSnapshot = info.TieredBillingSnapshot
	facts := initialTaskAccountingLog(c, info, task, task.Quota)
	task.PrivateData.PendingVideoLog = &facts
	if err := model.StageVideoSubmission(task, info.TaskSubmissionID, info.TaskSubmissionLeaseToken); err != nil {
		return nil, err
	}
	info.TaskSubmissionTaskRowID = task.ID
	return task, nil
}

// An uncertain database acknowledgement leaves the linked owner for expiry
// recovery. No client error path may release it after a possible delivery.
func FinishNativeVideo(info *relaycommon.RelayInfo, task *model.Task, id string, refused bool) bool {
	if id != "" {
		if err := resolveVideo(task.Dispatch, id, 0); err != nil {
			common.SysError(fmt.Sprintf("video receipt needs reconciliation for row %d", task.ID))
		}
	}
	err := model.FinishVideoSubmission(info.TaskSubmissionID, info.TaskSubmissionLeaseToken, refused)
	if err == nil && refused {
		return true
	}
	if session, ok := info.Billing.(*BillingSession); ok {
		session.mu.Lock()
		closeTransferredBillingSession(session, info, task.Quota)
		session.mu.Unlock()
	}
	if err != nil {
		common.SysError(fmt.Sprintf("video ownership recovery pending for row %d", task.ID))
		if saved, readErr := model.GetTaskByRowID(task.ID); readErr == nil {
			*task = *saved
		}
	} else {
		task.Status = model.TaskStatusQueued
	}
	return false
}
