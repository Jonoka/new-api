package service

import (
	"context"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
)

func TestAsyncTaskCangyuanNativeHTTPRoute(t *testing.T) {
	const base = "http://gateway.example:8080"
	ch := &model.Channel{Id: 10, Type: constant.ChannelTypeSora, BaseURL: common.GetPointer(base), Key: "alternate\nselected",
		ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2}}
	task := &model.Task{ChannelId: ch.Id, Platform: constant.TaskPlatformCangyuanVideo}
	row := &model.MediaDispatch{ProviderID: "order", RouteHash: (&CangyuanRoute{base, "selected", ""}).Fingerprint()}
	require.Nil(t, NewCangyuanRoute(base, "selected", ""))
	require.Nil(t, frozenVideoRoute(task, row, ch))
	task.PrivateData.TaskProtocol = model.TaskProtocolSoraVideoPending
	require.NotNil(t, frozenVideoRoute(task, row, ch))
	ch.ChannelInfo.MultiKeyStatusList = map[int]int{1: common.ChannelStatusManuallyDisabled}
	require.Nil(t, frozenVideoRoute(task, row, ch))
	ch.Key = "selected\nalternate"
	require.NotNil(t, frozenVideoRoute(task, row, ch))
	ch.BaseURL = common.GetPointer("http://other.example")
	require.Nil(t, frozenVideoRoute(task, row, ch))
}

func TestAsyncTaskCangyuanHeterogeneousReceipt(t *testing.T) {
	id, refused := VideoAcknowledgement([]byte(`{"task_id":"order","status":504,"data":{}}`), 504)
	require.Equal(t, "order", id)
	require.False(t, refused)
	failed := parseVideoReceipt([]byte(`{"id":"order","status":"failed","data":{}}`))
	require.Equal(t, "failed", failed.Status)
	require.Equal(t, "order", failed.ID)
	conflict := parseVideoReceipt([]byte(`{"task_id":"order","id":"mismatch","status":"failed"}`))
	require.Empty(t, conflict.ID)
	require.False(t, conflict.refused(429))
}

func TestAsyncTaskCangyuanSubscriptionRefund(t *testing.T) {
	require.NoError(t, model.DB.AutoMigrate(&model.MediaDispatch{}))
	for _, scenario := range []string{"same-period", "legacy-null-epoch", "late-failure", "late-rejection"} {
		t.Run(scenario, func(t *testing.T) { checkMediaSubscriptionRefund(t, scenario, constant.TaskPlatformCangyuanVideo) })
	}
}

func TestCangyuanAudioSubscription(t *testing.T) {
	require.NoError(t, model.DB.AutoMigrate(&model.MediaDispatch{}, &model.AudioTaskResult{}))
	for _, scenario := range []string{"same-period", "late-failure", "late-rejection", "bound-failure", "late-bound-failure"} {
		t.Run(scenario, func(t *testing.T) { checkMediaSubscriptionRefund(t, scenario, constant.TaskPlatformCangyuanAudio) })
	}
}

func checkMediaSubscriptionRefund(t *testing.T, scenario string, platform constant.TaskPlatform) {
	user, token, info, task := prepareTaskHandoff(t)
	plan := &model.SubscriptionPlan{
		Title: "video subscription", DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1,
		Enabled: true, TotalAmount: 1000, QuotaResetPeriod: model.SubscriptionResetNever,
	}
	require.NoError(t, model.DB.Create(plan).Error)
	model.InvalidateSubscriptionPlanCache(plan.Id)
	sub := &model.UserSubscription{UserId: user.Id, PlanId: plan.Id, AmountTotal: 1000,
		StartTime: time.Now().Add(-time.Hour).Unix(), EndTime: time.Now().Add(time.Hour).Unix(), Status: "active"}
	require.NoError(t, model.DB.Create(sub).Error)
	c := groupBillingContext(t)
	info.UserSetting.BillingPreference = "subscription_only"
	task.Platform = platform
	task.Dispatch = &model.MediaDispatch{KeyHash: common.GetUUID(), BodyHash: "mock", RouteHash: "mock"}
	require.Nil(t, ReconcileBillingReservation(c, 300, info))
	require.NoError(t, HandoffTaskBilling(c, info, task, "", 300))
	require.Equal(t, sub.Id, task.PrivateData.SubscriptionId)
	require.NoError(t, model.DB.First(sub, sub.Id).Error)
	require.EqualValues(t, 300, sub.AmountUsed)
	wallet, remaining, used := readGroupBillingWallet(t, user.Id, token.Id)
	require.Equal(t, 1000, wallet)
	require.Equal(t, 700, remaining)
	require.Equal(t, 300, used)
	var owner model.TaskSubmission
	require.NoError(t, model.DB.Where("task_row_id = ?", task.ID).First(&owner).Error)
	require.NotNil(t, owner.SubscriptionResetTime)
	require.Equal(t, sub.LastResetTime, *owner.SubscriptionResetTime)
	var expected int64
	switch scenario {
	case "legacy-null-epoch":
		require.NoError(t, model.DB.Model(&owner).Update("subscription_reset_time", nil).Error)
	case "late-failure", "late-rejection", "late-bound-failure":
		expected = 200
		require.NoError(t, model.DB.Model(sub).Updates(map[string]any{
			"amount_used": expected, "last_reset_time": time.Now().Unix(),
		}).Error)
	}
	if scenario == "bound-failure" || scenario == "late-bound-failure" {
		id := common.GetUUID()
		require.NoError(t, resolveVideo(task.Dispatch, id, 0))
		require.NoError(t, model.DB.Model(task.Dispatch).Update("created_at", time.Now().Unix()-180).Error)
		for range 2 {
			require.NoError(t, ConfirmAudioFailure(task.ID, task.TaskID, id, 17))
		}
		require.NoError(t, model.DB.First(task, task.ID).Error)
		require.EqualValues(t, model.TaskStatusFailure, task.Status)
	}
	if scenario == "late-rejection" {
		require.NoError(t, model.DB.Model(task.Dispatch).Update("created_at", time.Now().Unix()-180).Error)
		if platform == constant.TaskPlatformCangyuanAudio {
			require.Error(t, ReconcileVideo(task.ID, task.TaskID, "", true, 1))
			require.NoError(t, ReconcileAudio(task.ID, task.TaskID, "", true, 1))
			require.NoError(t, PollCangyuanAudio())
		} else {
			require.NoError(t, ReconcileVideo(task.ID, task.TaskID, "", true, 1))
			require.NoError(t, PollCangyuanVideos())
		}
		require.NoError(t, model.DB.First(task, task.ID).Error)
		require.EqualValues(t, model.TaskStatusFailure, task.Status)
	}
	for range 2 {
		_, err := RefundTaskQuota(context.Background(), task, model.TaskStatusQueued, "synthetic rejection")
		require.NoError(t, err)
		require.NoError(t, model.RecoverTaskAccounting(t.Context(), 100))
	}
	require.NoError(t, model.DB.First(sub, sub.Id).Error)
	require.Equal(t, expected, sub.AmountUsed)
	require.NoError(t, model.DB.First(user, user.Id).Error)
	require.Zero(t, user.UsedQuota)
	require.Equal(t, 1, user.RequestCount)
	var refunds int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("user_id = ? AND type = ? AND quota = ?", user.Id, model.LogTypeRefund, 300).Count(&refunds).Error)
	require.EqualValues(t, 1, refunds)
	wallet, remaining, used = readGroupBillingWallet(t, user.Id, token.Id)
	require.Equal(t, 1000, wallet)
	require.Equal(t, 1000, remaining)
	require.Zero(t, used)
}
