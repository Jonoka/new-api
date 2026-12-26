package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func videoRequestContext(t *testing.T, user *model.User, token *model.Token, ch *model.Channel, path, key string) (*gin.Context, *httptest.ResponseRecorder) {
	c, rec := finalGroupRelayContext(t, user, token, ch, "fg-same", "fg-same", common.GetUUID())
	common.SetContextKey(c, constant.ContextKeyOriginalModel, sora.CangyuanLegacy)
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(videoFixtureBody))
	c.Request.Header.Set("Content-Type", "application/json")
	if key != "" {
		c.Request.Header.Set("Idempotency-Key", key)
	}
	return c, rec
}

func TestAsyncTaskCangyuanRedirectAliases(t *testing.T) {
	for _, action := range []string{"generations", "remix"} {
		t.Run(action, func(t *testing.T) {
			db := videoRecoveryDB(t)
			user, token := seedAsyncTaskControllerFunding(t, db, 10000)
			path := "/v1/video/generations"
			if action == "remix" {
				path = "/v1/videos/original/remix"
			}
			var posts atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				if r.URL.Path != path {
					t.Error("redirect followed")
				}
				w.Header().Set("Location", "/second")
				w.WriteHeader(307)
			}))
			t.Cleanup(provider.Close)
			ch := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeSora, "ordinary", provider.URL, dto.ChannelOtherSettings{})
			c, rec := videoRequestContext(t, user, token, ch, path, "")
			if action == "remix" {
				require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", ch.Id).Update("model", sora.CangyuanLegacy).Error)
				require.NoError(t, db.Create(&model.Task{UserId: user.Id, ChannelId: ch.Id, TaskID: "original", Status: model.TaskStatusSuccess, Properties: model.Properties{OriginModelName: sora.CangyuanLegacy}}).Error)
				c.Params = gin.Params{{Key: "video_id", Value: "original"}}
			}
			RelayTask(c)
			require.Equal(t, 200, rec.Code, rec.Body.String())
			require.Equal(t, "queued", gjson.Get(rec.Body.String(), "status").String())
			var row model.MediaDispatch
			require.NoError(t, db.First(&row).Error)
			require.Empty(t, row.ProviderID)
			require.Zero(t, row.NextPoll)
			require.EqualValues(t, 1, posts.Load())
		})
	}
}

func TestAsyncTaskCangyuanMixedKeyConcurrency(t *testing.T) {
	db := videoRecoveryDB(t)
	user, token := seedAsyncTaskControllerFunding(t, db, 10000)
	var posts atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if posts.Add(1) == 1 {
			close(entered)
			<-release
		}
		fmt.Fprint(w, `{"id":"native-one","status":"queued"}`)
	}))
	t.Cleanup(provider.Close)
	ch := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeSora, "ordinary", provider.URL, dto.ChannelOtherSettings{})
	first, one := videoRequestContext(t, user, token, ch, "/v1/videos", "one")
	second, two := videoRequestContext(t, user, token, ch, "/v1/videos", "one")
	conflict, three := videoRequestContext(t, user, token, ch, "/v1/videos", "one")
	conflict.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(strings.Replace(videoFixtureBody, "light", "other", 1)))
	conflict.Request.Header = second.Request.Header.Clone()
	done := make(chan struct{})
	go func() { defer close(done); RelayTask(first) }()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
		<-done
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatal("dispatch failed before provider")
	case <-time.After(10 * time.Second):
		t.Fatal("dispatch timeout")
	}
	RelayTask(second)
	RelayTask(conflict)
	close(release)
	<-done
	require.Equal(t, 200, one.Code, one.Body.String())
	require.Equal(t, 200, two.Code, two.Body.String())
	require.JSONEq(t, one.Body.String(), two.Body.String())
	require.Equal(t, 409, three.Code)
	require.EqualValues(t, 1, posts.Load())
	var row model.MediaDispatch
	require.NoError(t, db.First(&row).Error)
	require.Equal(t, "native-one", row.ProviderID)
	require.NoError(t, db.First(user, user.Id).Error)
	require.Equal(t, 9000, user.Quota)
	require.Equal(t, 1, user.RequestCount)
}

func TestAsyncTaskCangyuanNativeReceipts(t *testing.T) {
	for _, fixture := range []struct {
		name         string
		kind, code   int
		status, path string
	}{
		{"sora-202", constant.ChannelTypeSora, 202, "completed", "/v1/videos"},
		{"sora-504", constant.ChannelTypeSora, 504, "cancelled", "/v1/video/generations"},
		{"openai-202", constant.ChannelTypeOpenAI, 202, "cancelled", "/v1/videos"},
		{"openai-504", constant.ChannelTypeOpenAI, 504, "succeeded", "/v1/video/generations"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			db := videoRecoveryDB(t)
			user, token := seedAsyncTaskControllerFunding(t, db, 10000)
			var posts, polls, downloads atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture-key" {
					t.Error("wrong original key")
				}
				switch r.URL.Path {
				case fixture.path:
					posts.Add(1)
					w.WriteHeader(fixture.code)
					fmt.Fprintf(w, `{"task_id":"remote-native","status":%d}`, fixture.code)
				case fixture.path + "/remote-native":
					polls.Add(1)
					fmt.Fprintf(w, `{"id":"remote-native","status":%q,"usage":{"total_tokens":9}}`, fixture.status)
				case "/v1/videos/remote-native/content":
					downloads.Add(1)
					w.Header().Set("Content-Type", "video/mp4")
					w.Header().Set("X-Provider-ID", "remote-native")
					fmt.Fprint(w, "fixture-video")
				default:
					t.Error("unexpected native path")
				}
			}))
			t.Cleanup(provider.Close)
			ch := seedAsyncTaskControllerChannel(t, db, fixture.kind, "ordinary", provider.URL, dto.ChannelOtherSettings{})
			c, rec := videoRequestContext(t, user, token, ch, fixture.path, "")
			ch.ChannelInfo = model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2}
			require.NoError(t, db.Model(ch).Updates(map[string]any{"key": "other\nfixture-key", "channel_info": ch.ChannelInfo}).Error)
			common.SetContextKey(c, constant.ContextKeyChannelIsMultiKey, true)
			RelayTask(c)
			require.Equal(t, 200, rec.Code, rec.Body.String())
			id := gjson.Get(rec.Body.String(), "id").String()
			require.NotEmpty(t, id)
			require.NotContains(t, rec.Body.String(), "remote-native")
			require.NoError(t, service.PollCangyuanVideos())
			require.NoError(t, service.PollCangyuanVideos())
			require.EqualValues(t, 1, posts.Load())
			require.EqualValues(t, 1, polls.Load())
			read := func(content bool, tokenID int) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				ctx, _ := gin.CreateTestContext(w)
				ctx.Set("id", user.Id)
				ctx.Set("token_id", tokenID)
				ctx.Set("group", "fg-same")
				ctx.Params = gin.Params{{Key: "task_id", Value: id}}
				ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/"+id, nil)
				if content {
					VideoProxy(ctx)
				} else {
					RelayTaskFetch(ctx)
				}
				return w
			}
			first := read(false, token.Id)
			require.Equal(t, 200, first.Code)
			require.JSONEq(t, first.Body.String(), read(false, token.Id).Body.String())
			require.NotContains(t, first.Body.String(), "remote-native")
			require.Equal(t, 404, read(true, token.Id+1).Code)
			require.NoError(t, db.First(token, token.Id).Error)
			if fixture.status == "cancelled" {
				require.Equal(t, "failed", gjson.Get(first.Body.String(), "status").String())
				require.Equal(t, 10000, token.RemainQuota)
				var count int64
				require.NoError(t, db.Model(&model.Log{}).Where("type = ?", model.LogTypeRefund).Count(&count).Error)
				require.EqualValues(t, 1, count)
				require.Equal(t, 400, read(true, token.Id).Code)
				return
			}
			require.Equal(t, 9000, token.RemainQuota)
			require.Equal(t, "completed", gjson.Get(first.Body.String(), "status").String())
			require.Contains(t, first.Body.String(), "/v1/videos/"+id+"/content")
			settings := system_setting.GetFetchSetting()
			old := *settings
			t.Cleanup(func() { *settings = old })
			address, err := url.Parse(provider.URL)
			require.NoError(t, err)
			settings.EnableSSRFProtection = true
			settings.AllowedPorts = []string{address.Port()}
			settings.AllowPrivateIp = false
			require.Equal(t, 403, read(true, token.Id).Code)
			settings.AllowPrivateIp = true
			content := read(true, token.Id)
			require.Equal(t, 200, content.Code, content.Body.String())
			require.Equal(t, "fixture-video", content.Body.String())
			require.Empty(t, content.Header().Get("X-Provider-ID"))
			require.NoError(t, db.Model(ch).Update("key", "other\nnew").Error)
			require.Equal(t, 503, read(true, token.Id).Code)
			require.EqualValues(t, 1, downloads.Load())
		})
	}
}

func TestAsyncTaskCangyuanLostCredential(t *testing.T) {
	for _, failed := range []bool{true, false} {
		t.Run(fmt.Sprintf("failed-%t", failed), func(t *testing.T) {
			db := videoRecoveryDB(t)
			user, token := seedAsyncTaskControllerFunding(t, db, 10000)
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Error("rotated key used")
				}
				w.WriteHeader(202)
				fmt.Fprint(w, `{"id":"lost-key"}`)
			}))
			t.Cleanup(provider.Close)
			ch := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeSora, "ordinary", provider.URL, dto.ChannelOtherSettings{})
			c, rec := videoRequestContext(t, user, token, ch, "/v1/videos", "bound")
			RelayTask(c)
			require.Equal(t, 200, rec.Code, rec.Body.String())
			var task model.Task
			require.NoError(t, db.First(&task).Error)
			require.NoError(t, db.Model(ch).Update("key", "rotated").Error)
			require.NoError(t, service.PollCangyuanVideos())
			confirm := func(role int, remote string) int {
				payload := map[string]any{"task_row_id": task.ID, "task_id": task.TaskID, "provider_id": remote}
				if failed {
					payload["confirmed_failed"] = true
				} else {
					payload["confirmed_result_url"] = "https://cdn.example/recovered.mp4"
				}
				raw, err := common.Marshal(payload)
				require.NoError(t, err)
				w := httptest.NewRecorder()
				ctx, _ := gin.CreateTestContext(w)
				ctx.Request = httptest.NewRequest(http.MethodPost, "/api/task/cangyuan/reconcile", strings.NewReader(string(raw)))
				ctx.Set("id", 17)
				ctx.Set("role", role)
				ReconcileCangyuanVideo(ctx)
				return w.Code
			}
			require.Equal(t, 409, confirm(common.RoleRootUser, "lost-key"))
			require.NoError(t, db.Model(&model.MediaDispatch{}).Where("task_row_id = ?", task.ID).Update("created_at", time.Now().Unix()-240).Error)
			require.Equal(t, 403, confirm(common.RoleAdminUser, "lost-key"))
			require.Equal(t, 409, confirm(common.RoleRootUser, "other"))
			for range 2 {
				require.Equal(t, 200, confirm(common.RoleRootUser, "lost-key"))
			}
			require.NoError(t, db.First(&task, task.ID).Error)
			require.NoError(t, db.First(token, token.Id).Error)
			if failed {
				require.EqualValues(t, model.TaskStatusFailure, task.Status)
				require.Equal(t, 10000, token.RemainQuota)
			} else {
				require.Equal(t, "https://cdn.example/recovered.mp4", task.PrivateData.ResultURL)
				require.Equal(t, 9000, token.RemainQuota)
			}
			owner, err := model.GetTaskAccounting(task.ID)
			require.NoError(t, err)
			require.EqualValues(t, 17, gjson.Get(owner.DecisionJSON, "video_operator").Int())
		})
	}
}
