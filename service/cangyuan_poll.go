package service

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/task/taskcommon"
	"golang.org/x/sync/errgroup"
)

// Independent of the generic timeout sweep. Only GET is recoverable.
func CangyuanPollingLoop() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		if err := PollCangyuanVideos(); err != nil {
			common.SysError("video polling deferred after database or accounting error")
		}
	}
}

func PollCangyuanVideos() error {
	rows, err := model.DueMediaDispatches(time.Now().Unix(), 32)
	if err != nil {
		return err
	}
	var group errgroup.Group
	group.SetLimit(4)
	for _, row := range rows {
		group.Go(func() error { return pollCangyuanVideo(row) })
	}
	return group.Wait()
}

func pollCangyuanVideo(row model.MediaDispatch) error {
	won, err := row.Reschedule(time.Now().Unix()+60, row.Failures)
	if err != nil || !won {
		return err
	}
	task, err := model.GetTaskByRowID(row.TaskRowID)
	if err != nil || task.Status == model.TaskStatusSuccess || task.Status == model.TaskStatusFailure {
		return err
	}
	if row.Rejected {
		_, err := RefundTaskQuota(context.Background(), task, task.Status, "Video submission rejected")
		return err
	}
	ch, err := model.GetChannelById(task.ChannelId, true)
	if err != nil {
		return deferVideoPoll(&row, 0)
	}
	route := frozenVideoRoute(task, &row, ch)
	if route == nil {
		return deferVideoPoll(&row, 0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	v, code, retryAfter := route.exchange(ctx, row.ProviderID, nil, task.PrivateData.RequestPath)
	if code != http.StatusOK || v.ID != row.ProviderID {
		return deferVideoPoll(&row, retryAfter)
	}
	previous := task.Status
	if task.IsNativeVideoDispatch() {
		v.Status = model.TaskStatus(taskcommon.SoraStatus(v.Status)).ToVideoStatus()
	}
	switch v.Status {
	case "queued", "in_progress":
		if v.Status == "in_progress" && previous == model.TaskStatusQueued {
			task.Status = model.TaskStatusInProgress
			task.StartTime = time.Now().Unix()
			task.Progress = "1%"
			if _, err := task.UpdateWithStatus(previous); err != nil {
				return err
			}
		}
		_, err := row.Reschedule(time.Now().Unix()+5, 0)
		return err
	case "failed":
		_, err := RefundTaskQuota(context.Background(), task, previous, "Video generation failed")
		return err
	case "completed":
		link := v.VideoURL
		u, err := url.Parse(link)
		if task.IsNativeVideoDispatch() {
			link = taskcommon.BuildProxyURL(task.TaskID)
		} else if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return deferVideoPoll(&row, 0)
		}
		task.Status = model.TaskStatusSuccess
		task.PrivateData.ResultURL = link
		task.Progress = "100%"
		task.FinishTime = time.Now().Unix()
		usage := make(map[string]float64)
		for _, key := range []string{"completion_tokens", "prompt_tokens", "total_tokens", "input_video_duration", "output_video_duration"} {
			if n, ok := v.Usage[key].(float64); ok && n >= 0 {
				usage[key] = n
			}
		}
		task.SetData(map[string]any{"usage": usage})
		_, err = FinalizeTaskAccounting(context.Background(), task, previous, task.Quota, "Fixed video request")
		return err
	default:
		return deferVideoPoll(&row, retryAfter)
	}
}

// Resolve only the current copy of the exact original credential. Never rotate
// to an alternative key or write back a malformed channel setting on a read.
func frozenVideoRoute(task *model.Task, row *model.MediaDispatch, ch *model.Channel) *CangyuanRoute {
	native := task.IsNativeVideoDispatch()
	expectedType := constant.ChannelTypeSora
	if task.PrivateData.TaskProtocol == model.TaskProtocolOpenAIVideoPending {
		expectedType = constant.ChannelTypeOpenAI
	}
	if task.ChannelId != ch.Id || ch.Type != expectedType || (!native && ch.ChannelInfo.IsMultiKey) || !videoProviderID.MatchString(row.ProviderID) {
		return nil
	}
	var settings dto.ChannelSettings
	if ch.Setting != nil && *ch.Setting != "" && common.UnmarshalJsonStr(*ch.Setting, &settings) != nil {
		return nil
	}
	route, _ := matchingVideoRoute(ch, settings.Proxy, row.RouteHash, native)
	return route
}

func matchingVideoRoute(ch *model.Channel, proxy, fingerprint string, native bool) (*CangyuanRoute, int) {
	keys := []string{ch.Key}
	if ch.ChannelInfo.IsMultiKey {
		keys = ch.GetKeys()
	}
	for i, key := range keys {
		if status, exists := ch.ChannelInfo.MultiKeyStatusList[i]; ch.ChannelInfo.IsMultiKey && exists && status != common.ChannelStatusEnabled {
			continue
		}
		route := videoRoute(ch.GetBaseURL(), key, proxy, native)
		if route != nil && route.Fingerprint() == fingerprint {
			return route, i
		}
	}
	return nil, -1
}

func NativeVideoContent(task *model.Task, ch *model.Channel) (endpoint, key, proxy string, err error) {
	var row model.MediaDispatch
	if !task.IsNativeVideoDispatch() || task.Status != model.TaskStatusSuccess || model.DB.Where("task_row_id = ?", task.ID).First(&row).Error != nil {
		return "", "", "", model.ErrTaskAccountingConflict
	}
	route := frozenVideoRoute(task, &row, ch)
	if route == nil {
		return "", "", "", model.ErrTaskAccountingConflict
	}
	return route.base + "/v1/videos/" + url.PathEscape(row.ProviderID) + "/content", route.key, route.proxy, nil
}

func deferVideoPoll(row *model.MediaDispatch, retryAfter int) error {
	failures := min(row.Failures+1, 6)
	delay := max(5<<failures, min(retryAfter, 3600))
	_, err := row.Reschedule(time.Now().Unix()+int64(delay), failures)
	return err
}
