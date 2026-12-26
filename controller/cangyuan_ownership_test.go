package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/task/sora"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
)

func videoEntryRouter() *gin.Engine {
	router := gin.New()
	router.Use(middleware.TokenAuthWithVideoLookup(ReplayVideo), middleware.Distribute(), middleware.ModelRequestRateLimit())
	router.POST("/v1/videos", RelayTask)
	router.POST("/v1/videos/:video_id/remix", RelayTask)
	router.GET("/v1/videos/:task_id", RelayTaskFetch)
	return router
}

func videoEntry(router *gin.Engine, token, method, path, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(videoFixtureBody))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer sk-"+token)
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestAsyncTaskCangyuanNativeRemix(t *testing.T) {
	oldUsable, oldAuto, oldConfig := setting.UserUsableGroups2JSONString(), setting.AutoGroups2JsonString(), setting.AutoGroupConfig2JsonString()
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(oldUsable))
		require.NoError(t, setting.UpdateAutoGroupsByJsonString(oldAuto))
		require.NoError(t, setting.UpdateAutoGroupConfigByJsonString(oldConfig))
	})
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"fg-same":"ordinary","fg-paid-a":"primary"}`))
	require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["fg-same","fg-paid-a"]`))
	require.NoError(t, setting.UpdateAutoGroupConfigByJsonString(`{"user_selectable":true}`))
	for _, fixture := range []struct {
		name, groups, key string
		kind, response    int
	}{
		{"legacy-auto", "auto", "", constant.ChannelTypeSora, 200},
		{"keyed-multi", "fg-same,fg-paid-a", "order", constant.ChannelTypeOpenAI, 200},
		{"unkeyed-202", "auto", "", constant.ChannelTypeOpenAI, 202},
		{"unkeyed-504", "fg-same,fg-paid-a", "", constant.ChannelTypeSora, 504},
		{"redirect", "auto", "remix", constant.ChannelTypeSora, 307},
		{"revoked", "fg-same", "", constant.ChannelTypeSora, 403},
		{"dedicated", "auto", "", constant.ChannelTypeSora, 400},
		{"rotated", "auto", "", constant.ChannelTypeSora, 403},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			db := videoRecoveryDB(t)
			user, token := seedAsyncTaskControllerFunding(t, db, 10000)
			require.NoError(t, db.Model(user).Update("group", "fg-same").Error)
			require.NoError(t, db.Model(token).Updates(map[string]any{"group": fixture.groups, "model_limits_enabled": true, "model_limits": sora.CangyuanLegacy}).Error)
			var posts atomic.Int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				if !r.URL.IsAbs() || r.URL.Host != "127.0.0.1:1" || r.URL.Path != "/v1/videos/private-parent/remix" || r.Header.Get("Authorization") != "Bearer fixture-key" {
					t.Error("remix lost original provider identity, credential or proxy")
				}
				if fixture.response == 307 {
					w.Header().Set("Location", "/unexpected")
					w.WriteHeader(307)
					return
				}
				w.WriteHeader(fixture.response)
				fmt.Fprint(w, `{"id":"private-child","status":"queued"}`)
			}))
			t.Cleanup(proxy.Close)
			ch := seedAsyncTaskControllerChannel(t, db, fixture.kind, "native", "http://127.0.0.1:1", dto.ChannelOtherSettings{})
			ch.SetSetting(dto.ChannelSettings{Proxy: proxy.URL})
			ch.Group, ch.Models = "fg-paid-a", sora.CangyuanLegacy
			parent := &model.Task{TaskID: "task_public_parent", Status: model.TaskStatusSuccess, Progress: "100%", Group: ch.Group, UserId: user.Id, ChannelId: ch.Id,
				Platform: constant.TaskPlatformCangyuanVideo, Properties: model.Properties{OriginModelName: sora.CangyuanLegacy},
				PrivateData: model.TaskPrivateData{TokenId: token.Id, TaskProtocol: service.NativeVideoProtocol(ch.Type)}}
			switch fixture.name {
			case "legacy-auto":
				parent.Platform = constant.TaskPlatform(fmt.Sprint(ch.Type))
				parent.PrivateData = model.TaskPrivateData{UpstreamTaskID: "private-parent"}
			case "dedicated":
				parent.PrivateData.TaskProtocol = ""
			default:
				ch.Key = "other\nfixture-key"
				ch.ChannelInfo = model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2}
				if fixture.name == "rotated" {
					ch.Key = "other\nchanged"
				}
			}
			require.NoError(t, db.Save(ch).Error)
			require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", ch.Id).Updates(map[string]any{"model": ch.Models, "group": ch.Group}).Error)
			require.NoError(t, db.Create(parent).Error)
			if parent.IsNativeVideoDispatch() {
				route := service.NewCangyuanRoute(ch.GetBaseURL(), "fixture-key", proxy.URL)
				require.NotNil(t, route)
				row := route.NewDispatch(common.GetUUID(), []byte("parent"), "private-parent")
				row.TaskRowID, row.NextPoll = parent.ID, 0
				require.NoError(t, db.Create(row).Error)
			}
			router := videoEntryRouter()
			path := "/v1/videos/" + parent.TaskID + "/remix"
			rec := videoEntry(router, token.Key, http.MethodPost, path, fixture.key)
			require.NoError(t, db.First(user, user.Id).Error)
			require.NoError(t, db.First(token, token.Id).Error)
			if fixture.response == 403 || fixture.response == 400 {
				require.Equal(t, fixture.response, rec.Code, rec.Body.String())
				require.Zero(t, posts.Load())
				require.Equal(t, 10000, user.Quota)
				require.Equal(t, 10000, token.RemainQuota)
				return
			}
			require.Equal(t, 200, rec.Code, rec.Body.String())
			require.NotContains(t, rec.Body.String(), "private-")
			id := gjson.Get(rec.Body.String(), "id").String()
			require.NotEmpty(t, id)
			var child model.Task
			require.NoError(t, db.Where("task_id = ?", id).First(&child).Error)
			require.Equal(t, 2000, child.Quota)
			require.Equal(t, "fg-paid-a", child.Group)
			require.Equal(t, 8000, user.Quota)
			require.Equal(t, 8000, token.RemainQuota)
			require.Equal(t, 1, user.RequestCount)
			if child.IsNativeVideoDispatch() {
				var row model.MediaDispatch
				require.NoError(t, db.First(&row, child.ID).Error)
				if fixture.response == 307 {
					require.Empty(t, row.ProviderID)
				} else {
					require.Equal(t, "private-child", row.ProviderID)
				}
			} else {
				require.Equal(t, "private-child", child.PrivateData.UpstreamTaskID)
				require.NotEmpty(t, child.PrivateData.NativeRouteHash)
			}
			read := videoEntry(router, token.Key, http.MethodGet, "/v1/videos/"+id, "")
			require.Equal(t, 200, read.Code, read.Body.String())
			require.Equal(t, id, gjson.Get(read.Body.String(), "id").String())
			if fixture.key != "" {
				replay := videoEntry(router, token.Key, http.MethodPost, path, fixture.key)
				require.Equal(t, id, gjson.Get(replay.Body.String(), "id").String())
			}
			require.EqualValues(t, 1, posts.Load())
		})
	}
}

func TestAsyncTaskCangyuanTokenRelease(t *testing.T) {
	for _, scenario := range []string{"refusal", "expired-lease", "disabled", "expired-token", "deleted"} {
		t.Run(scenario, func(t *testing.T) {
			db := videoRecoveryDB(t)
			user, token := seedAsyncTaskControllerFunding(t, db, 1000)
			require.NoError(t, db.Model(user).Update("group", "fg-same").Error)
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				fmt.Fprint(w, `{"id":"next-order","status":"queued"}`)
			}))
			t.Cleanup(server.Close)
			ch := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeSora, "ordinary", server.URL, dto.ChannelOtherSettings{})
			require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", ch.Id).Update("model", sora.CangyuanLegacy).Error)
			router := videoEntryRouter()
			submission, lease := common.GetUUID(), common.GetUUID()
			reservation := model.GroupReservationRequest{Source: model.GroupReservationWallet, UserId: user.Id, TokenId: token.Id, TokenKey: token.Key, ModelName: sora.CangyuanLegacy, TargetReserved: 1000, SubmissionID: submission, SubmissionLeaseToken: lease}
			_, err := model.ReconcileGroupReservation(reservation)
			require.NoError(t, err)
			order := &model.Task{TaskID: model.GenerateTaskID(), Platform: constant.TaskPlatformCangyuanVideo, UserId: user.Id, ChannelId: ch.Id, Group: "fg-same", Status: model.TaskStatusSubmitted, Quota: 1000,
				Properties:  model.Properties{OriginModelName: sora.CangyuanLegacy},
				PrivateData: model.TaskPrivateData{TokenId: token.Id, BillingSource: model.GroupReservationWallet, TaskProtocol: model.TaskProtocolSoraVideoPending},
				Dispatch:    &model.MediaDispatch{KeyHash: common.GetUUID(), BodyHash: "body", RouteHash: "route"}}
			require.NoError(t, model.StageVideoSubmission(order, submission, lease))
			require.Equal(t, 401, videoEntry(router, token.Key, http.MethodPost, "/v1/videos", "").Code)
			require.NoError(t, db.First(token, token.Id).Error)
			require.Equal(t, common.TokenStatusExhausted, token.Status)
			require.NoError(t, model.FinishVideoSubmission(submission, lease, true))
			switch scenario {
			case "disabled":
				require.NoError(t, db.Model(token).Update("status", common.TokenStatusDisabled).Error)
			case "expired-token":
				require.NoError(t, db.Model(token).Update("expired_time", time.Now().Unix()-1).Error)
			case "deleted":
				require.NoError(t, db.Delete(token).Error)
			}
			if scenario == "expired-lease" {
				require.NoError(t, db.Model(&model.TaskSubmission{}).Where("submission_id = ?", submission).Update("lease_expires_at", 1).Error)
			} else {
				reservation.ExpectedReserved, reservation.TargetReserved = 1000, 0
				reservation.SubmissionTaskRowID = order.ID
				reservation.SubmissionFinalState = model.TaskSubmissionStateReleased
				reservation.PostConsume = true
				_, err = model.ReconcileGroupReservation(reservation)
				require.NoError(t, err)
			}
			for range 2 {
				require.NoError(t, model.RecoverExpiredTaskSubmissions(t.Context(), 100))
			}
			require.NoError(t, db.Unscoped().First(token, token.Id).Error)
			require.Equal(t, 1000, token.RemainQuota)
			require.Zero(t, token.UsedQuota)
			if scenario == "refusal" || scenario == "expired-lease" {
				require.Equal(t, common.TokenStatusEnabled, token.Status)
				read := videoEntry(router, token.Key, http.MethodGet, "/v1/videos/"+order.TaskID, "")
				require.Equal(t, 200, read.Code, read.Body.String())
				require.Equal(t, "failed", gjson.Get(read.Body.String(), "status").String())
				next := videoEntry(router, token.Key, http.MethodPost, "/v1/videos", "")
				require.Equal(t, 200, next.Code, next.Body.String())
				require.EqualValues(t, 1, posts.Load())
			} else {
				require.NotEqual(t, common.TokenStatusEnabled, token.Status)
				require.Equal(t, 401, videoEntry(router, token.Key, http.MethodPost, "/v1/videos", "").Code)
				require.Zero(t, posts.Load())
			}
		})
	}
}

func TestAsyncTaskCangyuanDispatchFence(t *testing.T) {
	for _, scenario := range []string{"native-resume", "dedicated-resume", "live"} {
		t.Run(scenario, func(t *testing.T) {
			db := videoRecoveryDB(t)
			user, token := seedAsyncTaskControllerFunding(t, db, 2000)
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				fmt.Fprint(w, `{"id":"live-order"}`)
			}))
			t.Cleanup(server.Close)
			ch := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeSora, "fence", server.URL, dto.ChannelOtherSettings{CangyuanVideoEnabled: scenario == "dedicated-resume"})
			c, rec := videoRequestContext(t, user, token, ch, "/v1/videos", "paused")
			arrived, resume, done := make(chan time.Time, 1), make(chan struct{}), make(chan struct{})
			var paused atomic.Bool
			// Stop the actual relay goroutine immediately before the final owner
			// query, with its reservation committed and no open transaction.
			require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:pause-video-owner", func(tx *gorm.DB) {
				if tx.Statement.Table != "task_submissions" || len(tx.Statement.Joins) < 3 || !paused.CompareAndSwap(false, true) {
					return
				}
				deadline, _ := tx.Statement.Context.Deadline()
				arrived <- deadline
				<-resume
			}))
			go func() { defer close(done); RelayTask(c) }()
			defer func() {
				select {
				case <-resume:
				default:
					close(resume)
				}
				<-done
			}()
			select {
			case deadline := <-arrived:
				require.False(t, deadline.IsZero())
				require.LessOrEqual(t, time.Until(deadline), 30*time.Second)
			case <-done:
				t.Fatal("relay did not check ownership")
			case <-time.After(10 * time.Second):
				t.Fatal("dispatch pause timeout")
			}
			var task model.Task
			require.NoError(t, db.First(&task).Error)
			if scenario != "live" {
				if scenario == "native-resume" {
					require.NoError(t, db.Model(&model.TaskSubmission{}).Where("task_row_id = ?", task.ID).Update("lease_expires_at", 1).Error)
					require.NoError(t, model.RecoverExpiredTaskSubmissions(t.Context(), 100))
				}
				var row model.MediaDispatch
				require.NoError(t, db.First(&row, task.ID).Error)
				created := row.CreatedAt
				require.NoError(t, db.Model(&row).Update("created_at", created-180).Error)
				require.NoError(t, service.ReconcileVideo(task.ID, task.TaskID, "", true, 17))
				for range 2 {
					require.NoError(t, service.PollCangyuanVideos())
				}
				// Restore the fixture clock so only ownership, not age, stops the sender.
				require.NoError(t, db.Model(&row).Update("created_at", created).Error)
			}
			close(resume)
			<-done
			require.Equal(t, 200, rec.Code, rec.Body.String())
			require.NoError(t, db.First(user, user.Id).Error)
			require.NoError(t, db.First(token, token.Id).Error)
			require.Equal(t, 1, user.RequestCount)
			if scenario == "live" {
				require.EqualValues(t, 1, posts.Load())
				require.Equal(t, 1000, user.Quota)
				require.Equal(t, 1000, token.RemainQuota)
				return
			}
			require.Zero(t, posts.Load())
			require.Equal(t, "failed", gjson.Get(rec.Body.String(), "status").String())
			require.Equal(t, 2000, user.Quota)
			require.Equal(t, 2000, token.RemainQuota)
			require.Zero(t, token.UsedQuota)
			var refunds int64
			require.NoError(t, db.Model(&model.Log{}).Where("type = ? AND quota = ?", model.LogTypeRefund, 1000).Count(&refunds).Error)
			require.EqualValues(t, 1, refunds)
		})
	}
}
