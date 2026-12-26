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
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
)

const videoFixtureBody = `{"model":"sd27-seedance-2.0-fast","prompt":"light","duration":5}`

func videoRecoveryDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupFinalGroupRelayDB(t)
	migrateAsyncTaskControllerFixture(t, db)
	require.NoError(t, db.AutoMigrate(&model.MediaDispatch{}, &model.BalanceCacheRepair{}, &model.UserSubscription{}))
	old := ratio_setting.ModelPrice2JSONString()
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(old)) })
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"sd27-seedance-2.0-fast":0.002}`))
	return db
}

func TestAsyncTaskCangyuanMixedRoute(t *testing.T) {
	for _, scenario := range []string{"receipt", "disconnect", "redirect", "refused", "cross-group", "direct"} {
		t.Run(scenario, func(t *testing.T) {
			db := videoRecoveryDB(t)
			oldVariants := ratio_setting.ModelPriceVariants2JSONString()
			t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceVariantsByJSONString(oldVariants)) })
			require.NoError(t, ratio_setting.UpdateModelPriceVariantsByJSONString(`{"sd27-seedance-2.0-fast":{"resolution_enabled":true,"rules":[{"resolution":"720x1280","price":0.004}]}}`))
			user, token := seedAsyncTaskControllerFunding(t, db, 20000)
			if scenario == "refused" {
				require.NoError(t, db.Model(token).Update("remain_quota", 2000).Error)
				require.NoError(t, db.Model(user).Update("group", "fg-same").Error)
			}
			tokenKey := token.Key
			var posts, backups, gets atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/videos/primary-id" {
					gets.Add(1)
					fmt.Fprint(w, `{"id":"primary-id","status":"completed","video_url":"https://cdn.example/primary"}`)
					return
				}
				posts.Add(1)
				switch scenario {
				case "receipt":
					w.WriteHeader(504)
					fmt.Fprint(w, `{"task_id":"primary-id","status":504}`)
				case "disconnect":
					panic(http.ErrAbortHandler)
				case "redirect":
					w.Header().Set("Location", "/second-post")
					w.WriteHeader(http.StatusTemporaryRedirect)
				case "refused", "cross-group":
					if scenario == "refused" {
						if _, err := model.ValidateUserToken(tokenKey); err == nil {
							t.Error("expected exhaustion while the full variant price was reserved")
						}
					}
					var reserved model.Task
					if err := db.Where("user_id = ?", user.Id).First(&reserved).Error; err != nil || reserved.Quota != 2000 {
						t.Error("ordinary primary did not reserve its size variant before POST")
					}
					w.WriteHeader(429)
					fmt.Fprint(w, `{"error":{"message":"rate limited"}}`)
				}
			}))
			t.Cleanup(primary.Close)
			backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if backups.Add(1) == 1 {
					fmt.Fprint(w, `{"task_id":"backup-id"}`)
				} else {
					fmt.Fprint(w, `{"task_id":"second-backup-id"}`)
				}
			}))
			t.Cleanup(backup.Close)
			first := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeSora, "primary", primary.URL, dto.ChannelOtherSettings{})
			second := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeSora, "backup", backup.URL, dto.ChannelOtherSettings{CangyuanVideoEnabled: true})
			t.Cleanup(func() { model.ReleaseChannelConcurrency(second.Id) })
			for _, ch := range []*model.Channel{first, second} {
				require.NoError(t, db.Model(ch).Update("models", sora.CangyuanLegacy).Error)
				require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", ch.Id).Update("model", sora.CangyuanLegacy).Error)
			}
			require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", first.Id).Update("priority", 100).Error)
			require.Positive(t, common.RetryTimes)
			group, tokenGroup, initial := "fg-same", "fg-same", first
			if scenario == "direct" {
				initial = second
			}
			if scenario == "cross-group" {
				group, tokenGroup = "fg-paid-a", "fg-same,fg-paid-a"
				require.NoError(t, db.Model(second).Update("group", group).Error)
				require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", second.Id).Update("group", group).Error)
			}
			c, rec := finalGroupRelayContext(t, user, token, initial, "fg-same", tokenGroup, common.GetUUID())
			common.SetContextKey(c, constant.ContextKeyOriginalModel, sora.CangyuanLegacy)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(videoFixtureBody))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("Idempotency-Key", "mixed")
			RelayTask(c)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			if scenario == "direct" {
				require.Zero(t, posts.Load())
			} else {
				require.EqualValues(t, 1, posts.Load())
			}
			var task model.Task
			require.NoError(t, db.Where("task_id = ?", gjson.Get(rec.Body.String(), "id").String()).First(&task).Error)
			var row model.MediaDispatch
			require.NoError(t, db.Where("task_row_id = ?", task.ID).First(&row).Error)
			if scenario == "refused" || scenario == "cross-group" || scenario == "direct" {
				require.EqualValues(t, 1, backups.Load())
				require.Equal(t, second.Id, task.ChannelId)
				require.Equal(t, "backup-id", row.ProviderID)
				want := 1000
				if scenario == "cross-group" {
					want = 2000
				}
				require.Equal(t, want, task.Quota)
				require.Equal(t, group, task.Group)
				require.Equal(t, 0.002, task.PrivateData.BillingContext.ModelPrice)
				require.Empty(t, task.PrivateData.BillingContext.OtherRatios)
				require.Empty(t, task.PrivateData.BillingContext.BillingMeta)
				require.NoError(t, db.First(user, user.Id).Error)
				require.NoError(t, db.First(token, token.Id).Error)
				require.Equal(t, 20000-want, user.Quota)
				if scenario == "refused" {
					require.Equal(t, 1000, token.RemainQuota)
					require.Equal(t, common.TokenStatusEnabled, token.Status)
					_, err := model.ValidateVideoLookupToken(tokenKey)
					require.NoError(t, err)
					_, err = model.ValidateUserToken(tokenKey)
					require.NoError(t, err)
				} else {
					require.Equal(t, 20000-want, token.RemainQuota)
				}
				require.Equal(t, 1, user.RequestCount)
				require.NoError(t, model.RecoverTaskAccounting(t.Context(), 100))
				var logs []model.Log
				require.NoError(t, db.Where("user_id = ? AND type = ?", user.Id, model.LogTypeConsume).Find(&logs).Error)
				require.Len(t, logs, 1)
				require.Equal(t, group, logs[0].Group)
				require.Equal(t, second.Id, logs[0].ChannelId)
				require.Equal(t, want, logs[0].Quota)
				if scenario == "refused" {
					router := videoEntryRouter()
					read := videoEntry(router, tokenKey, http.MethodGet, "/v1/videos/"+task.TaskID, "")
					require.Equal(t, 200, read.Code, read.Body.String())
					require.Equal(t, task.TaskID, gjson.Get(read.Body.String(), "id").String())
					require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", first.Id).Update("enabled", false).Error)
					next := videoEntry(router, tokenKey, http.MethodPost, "/v1/videos", "next")
					require.Equal(t, 200, next.Code, next.Body.String())
					require.EqualValues(t, 2, backups.Load())
				}
				return
			}
			require.Zero(t, backups.Load())
			require.Equal(t, first.Id, task.ChannelId)
			require.Equal(t, 2000, task.Quota)
			require.Equal(t, 0.004, task.PrivateData.BillingContext.ModelPrice)
			require.NoError(t, service.PollCangyuanVideos())
			require.NoError(t, db.First(&task, task.ID).Error)
			if scenario == "receipt" {
				require.Equal(t, "primary-id", row.ProviderID)
				require.EqualValues(t, 1, gets.Load())
				require.EqualValues(t, model.TaskStatusSuccess, task.Status)
			} else {
				require.Empty(t, row.ProviderID)
				require.Zero(t, row.NextPoll)
				require.Zero(t, gets.Load())
				require.EqualValues(t, model.TaskStatusQueued, task.Status)
			}
		})
	}
}

func TestAsyncTaskCangyuanExhaustedToken(t *testing.T) {
	db := videoRecoveryDB(t)
	user, token := seedAsyncTaskControllerFunding(t, db, 1000)
	require.NoError(t, db.Model(user).Update("group", "fg-same").Error)
	var posts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			fmt.Fprintf(w, `{"id":"exact-%d"}`, posts.Add(1))
			return
		}
		fmt.Fprint(w, `{"id":"exact-1","status":"failed","data":{}}`)
	}))
	t.Cleanup(provider.Close)
	ch := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeSora, "exact", provider.URL, dto.ChannelOtherSettings{CangyuanVideoEnabled: true})
	router := gin.New()
	router.Use(middleware.TokenAuthWithVideoLookup(ReplayVideo))
	router.POST("/v1/videos", func(c *gin.Context) {
		require.Nil(t, middleware.SetupContextForSelectedChannel(c, ch, sora.CangyuanLegacy))
		defer model.ReleaseChannelConcurrency(ch.Id)
		RelayTask(c)
	})
	router.GET("/v1/videos/:task_id", RelayTaskFetch)
	request := func(key, id, idem string) *httptest.ResponseRecorder {
		method, path := http.MethodPost, "/v1/videos"
		if id != "" {
			method, path = http.MethodGet, path+"/"+id
		}
		req := httptest.NewRequest(method, path, strings.NewReader(videoFixtureBody))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer sk-"+key)
		req.Header.Set("Content-Type", "application/json")
		if idem != "" {
			req.Header.Set("Idempotency-Key", idem)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	first := request(token.Key, "", "exact")
	require.Equal(t, 200, first.Code, first.Body.String())
	id := gjson.Get(first.Body.String(), "id").String()
	require.NotEmpty(t, id)
	require.Equal(t, 401, request(token.Key, "", "").Code)
	require.NoError(t, db.First(token, token.Id).Error)
	require.Zero(t, token.RemainQuota)
	require.Equal(t, common.TokenStatusExhausted, token.Status)
	require.Equal(t, 401, request(token.Key, "", "new").Code)
	require.JSONEq(t, first.Body.String(), request(token.Key, "", "exact").Body.String())
	require.JSONEq(t, first.Body.String(), request(token.Key, id, "").Body.String())
	require.NoError(t, db.Model(token).Updates(map[string]any{"model_limits_enabled": true, "model_limits": "other"}).Error)
	require.Equal(t, 401, request(token.Key, id, "").Code)
	require.NoError(t, db.Model(token).Update("model_limits_enabled", false).Error)
	require.NoError(t, db.Model(user).Update("status", common.UserStatusDisabled).Error)
	require.Equal(t, 403, request(token.Key, id, "").Code)
	require.NoError(t, db.Model(user).Update("status", common.UserStatusEnabled).Error)
	other := &model.Token{UserId: user.Id, Key: common.GetUUID(), RemainQuota: 1000}
	require.NoError(t, db.Create(other).Error)
	require.Equal(t, 404, request(other.Key, id, "").Code)
	require.NoError(t, db.Model(token).Update("status", common.TokenStatusDisabled).Error)
	require.Equal(t, 401, request(token.Key, id, "").Code)
	require.NoError(t, db.Model(token).Updates(map[string]any{"status": common.TokenStatusExhausted, "expired_time": time.Now().Unix() - 1}).Error)
	require.Equal(t, 401, request(token.Key, "", "exact").Code)
	require.NoError(t, db.Model(token).Updates(map[string]any{"status": common.TokenStatusExhausted, "expired_time": -1}).Error)
	require.EqualValues(t, 1, posts.Load())
	require.NoError(t, service.PollCangyuanVideos())
	require.NoError(t, db.First(token, token.Id).Error)
	require.Equal(t, 1000, token.RemainQuota)
	require.Equal(t, common.TokenStatusEnabled, token.Status)
	require.Equal(t, 200, request(token.Key, "", "new").Code)
	require.EqualValues(t, 2, posts.Load())
}
