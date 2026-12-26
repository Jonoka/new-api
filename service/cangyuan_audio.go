package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	audio "github.com/QuantumNous/new-api/relay/channel/cangyuanaudio"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"golang.org/x/sync/errgroup"
)

type AudioRoute struct {
	*CangyuanRoute
	Client *audio.Client
}

func NewAudioRoute(base, key, hosts string) (*AudioRoute, error) {
	route := NewCangyuanRoute(base, key, "")
	if route == nil {
		return nil, audio.ErrRequest
	}
	client, err := audio.NewClient(base, key, strings.Split(hosts, ","))
	if err != nil {
		return nil, err
	}
	return &AudioRoute{route, client}, nil
}

func AudioDelivery(task *model.Task) audio.Delivery {
	return audio.Delivery{Type: task.Action, Format: task.PrivateData.AudioFormat, Async: task.PrivateData.AudioAsync}
}

func ReconcileAudio(rowID int64, localID, providerID string, rejected bool, operator int) error {
	if !rejected && !audio.ValidProviderID(providerID) {
		return model.ErrTaskAccountingConflict
	}
	return reconcileMedia(constant.TaskPlatformCangyuanAudio, rowID, localID, providerID, rejected, operator)
}

// ConfirmAudioFailure is only called after the root has verified both the
// provider's terminal failure and the absence of an upstream charge.
func ConfirmAudioFailure(rowID int64, localID, providerID string, operator int) error {
	if !audio.ValidProviderID(providerID) {
		return model.ErrTaskAccountingConflict
	}
	return confirmMediaOutcome(constant.TaskPlatformCangyuanAudio, rowID, localID, providerID, "", true, operator)
}

// Only the transaction winner can submit. Unknown acceptance deliberately has
// no due time. Neither a retry nor the background worker can repeat the POST.
func (r *AudioRoute) DispatchAudio(task *model.Task, order *audio.Order, info *relaycommon.RelayInfo) error {
	ctx, cancel := VideoDispatchContext(context.Background(), task, info)
	defer cancel()
	if err := CheckVideoDispatch(ctx); err != nil {
		return err
	}
	s, err := r.Client.Submit(ctx, order)
	if errors.Is(err, audio.ErrRejected) {
		if err := resolveVideo(task.Dispatch, "", 0); err != nil {
			return err
		}
		_, err = RefundTaskQuota(context.Background(), task, task.Status, "Audio submission rejected")
		return err
	}
	if s.ProviderID == "" {
		return audio.ErrUncertain
	}
	// Hold the first claim while validating an immediate terminal response.
	delay := max(5, int(s.RetryAfter/time.Second))
	terminal := err == nil && (s.Status == "completed" || s.Status == "failed")
	if terminal {
		delay = 65
	}
	// The database epoch can round up by one second on PostgreSQL.
	next := max(time.Now().Unix(), task.Dispatch.CreatedAt) + int64(delay)
	if err := model.ResolveMediaDispatchAt(task.Dispatch, s.ProviderID, videoRef(task.Dispatch.RouteHash, s.ProviderID), 0, next); err != nil {
		return err
	}
	if !terminal {
		return nil
	}
	task.Dispatch.NextPoll = next
	return finishAudio(ctx, task, task.Dispatch, r.Client, s)
}

func CangyuanAudioPollingLoop() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		if err := PollCangyuanAudio(); err != nil {
			common.SysError("audio polling deferred after database or accounting error")
		}
	}
}

func PollCangyuanAudio() error {
	rows, err := model.DueAudioDispatches(time.Now().Unix(), 32)
	if err != nil {
		return err
	}
	var group errgroup.Group
	group.SetLimit(4)
	for _, row := range rows {
		group.Go(func() error { return pollAudio(row) })
	}
	return group.Wait()
}

func pollAudio(row model.MediaDispatch) error {
	won, err := row.Reschedule(time.Now().Unix()+65, row.Failures)
	if err != nil || !won {
		return err
	}
	task, err := model.GetTaskByRowID(row.TaskRowID)
	if err != nil {
		return err
	}
	if task.Platform != constant.TaskPlatformCangyuanAudio || (task.Status != model.TaskStatusQueued && task.Status != model.TaskStatusInProgress) {
		return model.ErrTaskAccountingConflict
	}
	if row.Rejected {
		_, err := RefundTaskQuota(context.Background(), task, task.Status, "Audio submission rejected")
		return err
	}
	ch, err := model.GetChannelById(task.ChannelId, true)
	if err != nil || ch.Type != constant.ChannelTypeOpenAI || ch.ChannelInfo.IsMultiKey || !audio.ValidProviderID(row.ProviderID) {
		return deferVideoPoll(&row, 0)
	}
	var other dto.ChannelOtherSettings
	var settings dto.ChannelSettings
	if common.UnmarshalJsonStr(ch.OtherSettings, &other) != nil || !other.CangyuanAudioEnabled ||
		(ch.Setting != nil && *ch.Setting != "" && common.UnmarshalJsonStr(*ch.Setting, &settings) != nil) || settings.Proxy != "" {
		return deferVideoPoll(&row, 0)
	}
	route, err := NewAudioRoute(ch.GetBaseURL(), ch.Key, other.CangyuanAudioResultHosts)
	if err != nil {
		return deferVideoPoll(&row, 0)
	}
	defer route.Client.Close()
	if route.Fingerprint() != row.RouteHash || row.ProviderRef == nil || *row.ProviderRef != videoRef(row.RouteHash, row.ProviderID) {
		return deferVideoPoll(&row, 0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	s, err := route.Client.Poll(ctx, AudioDelivery(task), row.ProviderID)
	retry := int(s.RetryAfter / time.Second)
	if err != nil {
		return deferVideoPoll(&row, retry)
	}
	switch s.Status {
	case "queued", "in_progress":
		if task.Status == model.TaskStatusQueued && s.Status == "in_progress" {
			task.Status = model.TaskStatusInProgress
			task.StartTime = time.Now().Unix()
			task.Progress = "1%"
			if _, err := task.UpdateWithStatus(model.TaskStatusQueued); err != nil {
				return err
			}
		}
		_, err = row.Reschedule(time.Now().Unix()+int64(max(5, retry)), 0)
		return err
	case "completed", "failed":
		return finishAudio(ctx, task, &row, route.Client, s)
	default:
		return deferVideoPoll(&row, retry)
	}
}

func finishAudio(ctx context.Context, task *model.Task, row *model.MediaDispatch, client *audio.Client, s audio.Snapshot) error {
	previous := task.Status
	if s.Status == "failed" {
		_, err := RefundTaskQuota(context.Background(), task, previous, "Audio task failed")
		return err
	}
	body, err := client.VerifiedResult(ctx, s, task.TaskID)
	if err != nil {
		return deferVideoPoll(row, int(s.RetryAfter/time.Second))
	}
	task.Status = model.TaskStatusSuccess
	task.FinishTime = time.Now().Unix()
	task.Progress = "100%"
	task.Data = body
	_, err = FinalizeTaskAccounting(context.Background(), task, previous, task.Quota, "Fixed audio request")
	return err
}
