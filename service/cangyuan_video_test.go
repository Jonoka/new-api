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

func TestAsyncTaskCangyuanSubscriptionRefund(t *testing.T) {
	require.NoError(t, model.DB.AutoMigrate(&model.MediaDispatch{}))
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
	task.Platform = constant.TaskPlatformCangyuanVideo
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
	for range 2 {
		_, err := RefundTaskQuota(context.Background(), task, model.TaskStatusQueued, "synthetic rejection")
		require.NoError(t, err)
	}
	require.NoError(t, model.DB.First(sub, sub.Id).Error)
	require.Zero(t, sub.AmountUsed)
	wallet, remaining, used = readGroupBillingWallet(t, user.Id, token.Id)
	require.Equal(t, 1000, wallet)
	require.Equal(t, 1000, remaining)
	require.Zero(t, used)
}
