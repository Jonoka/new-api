package controller

import (
	"context"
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
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/task/sora"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAsyncTaskCangyuanLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupFinalGroupRelayDB(t)
	migrateAsyncTaskControllerFixture(t, db)
	require.NoError(t, db.AutoMigrate(&model.MediaDispatch{}, &model.BalanceCacheRepair{}))
	oldPrice := ratio_setting.ModelPrice2JSONString()
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(oldPrice)) })
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"sd27-seedance-2.0-fast":0.002}`))
	user, token := seedAsyncTaskControllerFunding(t, db, 10000)
	var posts, gets atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-key" || r.Header.Get("Idempotency-Key") != "" {
			t.Error("wrong provider credentials or forwarded key")
		}
		if r.Method == http.MethodPost {
			n := posts.Add(1)
			var request struct {
				Model    string   `json:"model"`
				Duration int      `json:"duration"`
				Audio    []string `json:"reference_audios"`
				Images   []string `json:"reference_image_urls"`
				Videos   []string `json:"reference_videos"`
			}
			if r.URL.Path != "/v1/videos" || common.DecodeJson(r.Body, &request) != nil || len(request.Audio) != 1 || len(request.Images) != 1 || len(request.Videos) != 1 {
				t.Error("unexpected video request")
			}
			var owners int64
			if err := db.Model(&model.MediaDispatch{}).Count(&owners).Error; err != nil || owners != int64(n) {
				t.Error("dispatch not durable before POST")
			}
			switch n {
			case 1:
				if request.Model != sora.CangyuanLegacy || request.Duration != 5 {
					t.Error("bad legacy request")
				}
				w.WriteHeader(504)
				fmt.Fprint(w, `{"task_id":"remote-one","status":504,"data":{"extra":true}}`)
			case 2:
				if request.Model != sora.CangyuanPinned || request.Duration != 15 {
					t.Error("bad mapped request")
				}
				fmt.Fprint(w, `{"id":"remote-two"}`)
			case 3:
				panic(http.ErrAbortHandler)
			case 6:
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"error":{"message":"limited"}}`)
			default:
				w.WriteHeader(503)
				fmt.Fprint(w, `{"error":"unknown"}`)
			}
			return
		}
		round := gets.Add(1)
		switch r.URL.Path {
		case "/v1/videos/remote-one":
			switch round {
			case 1:
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(429)
				fmt.Fprint(w, `{}`)
			case 2:
				fmt.Fprint(w, `{"id":"remote-one","status":"unrecognized"}`)
			default:
				fmt.Fprint(w, `{"id":"remote-one","status":"completed","data":[{"url":"https://cdn.example/movie.mp4"}],"usage":{"total_tokens":40,"secret":"internal"}}`)
			}
		case "/v1/videos/remote-three":
			fmt.Fprint(w, `{"id":"remote-three","status":"completed","video_url":"https://cdn.example/recovered.mp4"}`)
		case "/v1/videos/remote-two":
			switch round {
			case 4:
				fmt.Fprint(w, `{"status":"failed"}`)
			case 5:
				fmt.Fprint(w, `{"id":"remote-two","task_id":"other","status":"failed"}`)
			default:
				fmt.Fprint(w, `{"task_id":"remote-two","status":"failed","data":{"error":"internal"}}`)
			}
		default:
			t.Error("unexpected provider path")
		}
	}))
	t.Cleanup(server.Close)
	channel := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeSora, "fixture", server.URL, dto.ChannelOtherSettings{CangyuanVideoEnabled: true})
	submit := func(seconds int, key string, pinned bool) *httptest.ResponseRecorder {
		c, recorder := finalGroupRelayContext(t, user, token, channel, "fg-same", "fg-same", common.GetUUID())
		common.SetContextKey(c, constant.ContextKeyOriginalModel, sora.CangyuanLegacy)
		if pinned {
			c.Set("model_mapping", `{"sd27-seedance-2.0-fast":"dreamina-seedance-2.0-fast@ID70376"}`)
		}
		body := fmt.Sprintf(`{"model":"%s","prompt":"light","duration":%d,"resolution":"720p","reference_audios":["https://8.8.8.8/fixture"],"reference_image_urls":["https://8.8.8.8/img"],"reference_videos":["https://8.8.8.8/video"]}`, sora.CangyuanLegacy, seconds)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		if key != "" {
			c.Request.Header.Set("Idempotency-Key", key)
		}
		RelayTask(c)
		return recorder
	}
	fetch := func(owner int, id string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Set("id", owner)
		c.Set("token_id", token.Id)
		common.SetContextKey(c, constant.ContextKeyUsingGroup, "fg-same")
		c.Params = gin.Params{{Key: "task_id", Value: id}}
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/"+id, nil)
		RelayTaskFetch(c)
		return recorder
	}
	poll := func(task *model.Task) {
		require.NoError(t, db.Model(&model.MediaDispatch{}).Where("task_row_id = ?", task.ID).Update("next_poll", 1).Error)
		require.NoError(t, service.PollCangyuanVideos())
		require.NoError(t, db.First(task, task.ID).Error)
	}
	require.Equal(t, 400, submit(2, "invalid", false).Code)
	a := submit(5, "first", false)
	require.Equal(t, 200, a.Code, a.Body.String())
	id := gjson.Get(a.Body.String(), "id").String()
	require.True(t, strings.HasPrefix(id, "task_"))
	require.NotContains(t, a.Body.String(), "remote-one")
	require.Equal(t, id, gjson.Get(submit(5, "first", false).Body.String(), "id").String())
	require.Equal(t, 409, submit(15, "first", false).Code)
	require.EqualValues(t, 1, posts.Load())
	require.NotEqual(t, 200, fetch(user.Id+1, id).Code)
	task, exists, err := model.GetByTaskId(user.Id, id)
	require.NoError(t, err)
	require.True(t, exists)
	require.Equal(t, 1000, task.Quota)
	require.Empty(t, model.GetTimedOutUnfinishedTasks(time.Now().Unix()+1, 100))
	require.Empty(t, model.GetAllUnFinishSyncTasks(100))
	require.NoError(t, db.Model(channel).Update("key", "rotated").Error)
	poll(task)
	require.Zero(t, gets.Load())
	require.NoError(t, db.Model(channel).Update("key", "fixture-key").Error)
	poll(task)
	require.NoError(t, service.PollCangyuanVideos())
	require.EqualValues(t, 1, gets.Load())
	poll(task)
	require.EqualValues(t, model.TaskStatusQueued, task.Status)
	poll(task)
	require.EqualValues(t, model.TaskStatusSuccess, task.Status)
	result := fetch(user.Id, id)
	require.Equal(t, 200, result.Code, result.Body.String())
	require.Contains(t, result.Body.String(), "https://cdn.example/movie.mp4")
	require.NotContains(t, result.Body.String(), "internal")
	require.NotContains(t, result.Body.String(), "remote-one")
	require.EqualValues(t, 40, gjson.Get(result.Body.String(), "usage.total_tokens").Int())
	require.JSONEq(t, result.Body.String(), submit(5, "first", false).Body.String())
	b := submit(15, "second", true)
	require.Equal(t, 200, b.Code, b.Body.String())
	failed, exists, err := model.GetByTaskId(user.Id, gjson.Get(b.Body.String(), "id").String())
	require.NoError(t, err)
	require.True(t, exists)
	require.Equal(t, task.Quota, failed.Quota)
	for range 2 {
		poll(failed)
		require.EqualValues(t, model.TaskStatusQueued, failed.Status)
		require.Equal(t, 1000, failed.Quota)
	}
	poll(failed)
	require.EqualValues(t, model.TaskStatusFailure, failed.Status)
	require.Zero(t, failed.Quota)
	_, err = service.RefundTaskQuota(context.Background(), failed, model.TaskStatusQueued, "duplicate")
	require.NoError(t, err)
	require.NoError(t, db.First(user, user.Id).Error)
	require.NoError(t, db.First(token, token.Id).Error)
	require.Equal(t, 9000, user.Quota)
	require.Equal(t, 9000, token.RemainQuota)
	require.Equal(t, 2, user.RequestCount)
	require.Equal(t, 1000, user.UsedQuota)
	var logs []model.Log
	require.NoError(t, db.Where("user_id = ?", user.Id).Find(&logs).Error)
	require.Len(t, logs, 3)
	for _, entry := range logs {
		require.Equal(t, sora.CangyuanLegacy, entry.ModelName)
	}
	c := submit(5, "lost", false)
	require.Equal(t, 200, c.Code)
	require.JSONEq(t, c.Body.String(), submit(5, "lost", false).Body.String())
	require.EqualValues(t, 3, posts.Load())
	lost, exists, err := model.GetByTaskId(user.Id, gjson.Get(c.Body.String(), "id").String())
	require.NoError(t, err)
	require.True(t, exists)
	require.NoError(t, db.Model(&model.MediaDispatch{}).Where("task_row_id = ?", lost.ID).Update("created_at", time.Now().Unix()-300).Error)
	require.NoError(t, service.ReconcileVideo(lost.ID, lost.TaskID, "", true, 1))
	require.Error(t, service.ReconcileVideo(lost.ID, lost.TaskID, "remote-three", false, 1))
	poll(lost)
	require.EqualValues(t, model.TaskStatusFailure, lost.Status)
	first := submit(5, "", false)
	second := submit(5, "", false)
	require.NotEqual(t, gjson.Get(first.Body.String(), "id").String(), gjson.Get(second.Body.String(), "id").String())
	require.EqualValues(t, 5, posts.Load())
	require.NoError(t, service.PollCangyuanVideos())
	require.EqualValues(t, 6, gets.Load())

	// Recover an unknown acceptance by binding only the verified receipt.
	unknown, exists, err := model.GetByTaskId(user.Id, gjson.Get(first.Body.String(), "id").String())
	require.NoError(t, err)
	require.True(t, exists)
	require.Error(t, service.ReconcileVideo(unknown.ID, unknown.TaskID, "remote-three", false, 1))
	require.NoError(t, db.Model(&model.MediaDispatch{}).Where("task_row_id = ?", unknown.ID).Update("created_at", time.Now().Unix()-300).Error)
	require.Error(t, service.ReconcileVideo(unknown.ID, unknown.TaskID, "remote-one", false, 1))
	require.NoError(t, service.ReconcileVideo(unknown.ID, unknown.TaskID, "remote-three", false, 1))
	poll(unknown)
	require.EqualValues(t, model.TaskStatusSuccess, unknown.Status)
	require.Equal(t, "https://cdn.example/recovered.mp4", unknown.PrivateData.ResultURL)
	require.EqualValues(t, 5, posts.Load())

	// A different token owns its own key namespace, even for the same user.
	token = &model.Token{UserId: user.Id, Key: "fixture-" + common.GetUUID(), Name: "other", RemainQuota: 2000}
	require.NoError(t, db.Create(token).Error)
	rejected := submit(5, "first", false)
	require.Equal(t, 200, rejected.Code, rejected.Body.String())
	require.NotEqual(t, id, gjson.Get(rejected.Body.String(), "id").String())
	require.Equal(t, "failed", gjson.Get(rejected.Body.String(), "status").String())
	require.JSONEq(t, rejected.Body.String(), submit(5, "first", false).Body.String())
	require.NoError(t, db.First(token, token.Id).Error)
	require.Equal(t, 2000, token.RemainQuota)
	require.EqualValues(t, 6, posts.Load())
}

func TestAsyncTaskCangyuanOptInScope(t *testing.T) {
	for _, fixture := range []struct {
		name string
		kind int
		flag bool
	}{
		{"ordinary-sora", constant.ChannelTypeSora, false},
		{"openai", constant.ChannelTypeOpenAI, true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			db := setupFinalGroupRelayDB(t)
			migrateAsyncTaskControllerFixture(t, db)
			user, token := seedAsyncTaskControllerFunding(t, db, 20000)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"id":"standard","task_id":"standard","status":"queued","data":[{"url":"https://cdn.example/test.mp4"}],"usage":{"total_tokens":55}}`)
			}))
			t.Cleanup(server.Close)
			ch := seedAsyncTaskControllerChannel(t, db, fixture.kind, "standard", server.URL, dto.ChannelOtherSettings{CangyuanVideoEnabled: fixture.flag})
			c, recorder := finalGroupRelayContext(t, user, token, ch, "fg-same", "fg-same", common.GetUUID())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(`{"model":"fg-relay-model","prompt":"light","duration":5}`))
			c.Request.Header.Set("Content-Type", "application/json")
			RelayTask(c)
			require.Equal(t, 200, recorder.Code, recorder.Body.String())
			var task model.Task
			require.NoError(t, db.Where("user_id = ?", user.Id).First(&task).Error)
			require.NotEqual(t, constant.TaskPlatformCangyuanVideo, task.Platform)
			require.Equal(t, "standard", task.PrivateData.UpstreamTaskID)
			fetch := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(fetch)
			ctx.Set("id", user.Id)
			ctx.Params = gin.Params{{Key: "task_id", Value: task.TaskID}}
			ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/"+task.TaskID, nil)
			RelayTaskFetch(ctx)
			require.Equal(t, 200, fetch.Code)
			for _, response := range []*httptest.ResponseRecorder{recorder, fetch} {
				require.NotContains(t, response.Body.String(), "standard")
				require.Equal(t, task.TaskID, gjson.Get(response.Body.String(), "id").String())
				require.Equal(t, task.TaskID, gjson.Get(response.Body.String(), "task_id").String())
			}
			require.Equal(t, "https://cdn.example/test.mp4", gjson.Get(fetch.Body.String(), "data.0.url").String())
			require.EqualValues(t, 55, gjson.Get(fetch.Body.String(), "usage.total_tokens").Int())
		})
	}
}
