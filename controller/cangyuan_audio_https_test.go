package controller

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The Actions wrapper supplies the only two network destinations and a fresh
// TLS trust root. Use the actual client, dial guard and dispatch transactions.
func TestMuseIsolatedHTTPS(t *testing.T) {
	dir := os.Getenv("MUSE_TLS_FIXTURE")
	if dir == "" {
		t.Skip("requires isolated Actions network namespace")
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "fixture.crt"), filepath.Join(dir, "fixture.key"))
	require.NoError(t, err)
	for _, scenario := range []string{"valid", "zero-bits", "truncated", "conflict", "poll-race"} {
		t.Run(scenario, func(t *testing.T) {
			db := videoRecoveryDB(t)
			require.NoError(t, db.AutoMigrate(&model.AudioTaskResult{}))
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"muse-tts":0.002}`))
			user, token := seedAsyncTaskControllerFunding(t, db, 3000)
			require.NoError(t, db.Model(user).Update("group", "fg-same").Error)
			ch := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeOpenAI, "muse", "https://muse.test:38443", dto.ChannelOtherSettings{CangyuanAudioEnabled: true, CangyuanAudioResultHosts: "files.test"})
			require.NoError(t, db.Model(ch).Update("models", "muse-tts").Error)
			require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", ch.Id).Update("model", "muse-tts").Error)
			var posts, polls, downloads atomic.Int32
			started := make(chan struct{}, 1)
			release := make(chan struct{})
			start := func(address string, handler http.HandlerFunc) {
				server := httptest.NewUnstartedServer(handler)
				require.NoError(t, server.Listener.Close())
				listener, err := net.Listen("tcp4", address)
				require.NoError(t, err)
				server.Listener = listener
				server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
				server.StartTLS()
				t.Cleanup(server.Close)
			}
			start("93.184.216.34:443", func(w http.ResponseWriter, r *http.Request) {
				downloads.Add(1)
				assert.Equal(t, "files.test", r.Host)
				assert.Equal(t, "GET", r.Method)
				assert.Equal(t, "/clip?ref=opaque", r.RequestURI)
				assert.Empty(t, r.Header.Get("Authorization"))
				assert.Empty(t, r.Header.Get("Cookie"))
				if scenario == "poll-race" {
					started <- struct{}{}
					select {
					case <-release:
					case <-time.After(10 * time.Second):
						t.Error("poll synchronization timeout")
					}
				}
				wav := museWAV()
				switch scenario {
				case "zero-bits":
					wav[34], wav[35] = 0, 0
				case "truncated":
					wav = wav[:len(wav)-2]
				}
				w.Header().Set("Content-Type", "audio/wav")
				w.Write(wav)
			})
			start("127.0.0.1:38443", func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "Bearer fixture-key", r.Header.Get("Authorization"))
				assert.Empty(t, r.Header.Get("Idempotency-Key"))
				switch r.Method + " " + r.URL.Path {
				case "POST /v1/audio/speech":
					posts.Add(1)
					if scenario == "conflict" {
						w.Header().Set("X-Cangyuan-Task-Id", "remote-A")
						w.WriteHeader(504)
						fmt.Fprint(w, `{"task_id":"remote-B","status":504,"data":{"pending":true}}`)
						return
					}
					if scenario == "poll-race" {
						fmt.Fprint(w, `{"id":"remote-A","object":"audio.task","type":"speech","status":"queued"}`)
						return
					}
				case "GET /v1/audio/tasks/remote-A":
					polls.Add(1)
				default:
					t.Error("unexpected upstream request")
					w.WriteHeader(404)
					return
				}
				fmt.Fprint(w, `{"id":"remote-A","object":"audio.task","type":"speech","status":"completed","data":[{"kind":"audio","url":"https://files.test/clip?ref=opaque"}]}`)
			})
			router := gin.New()
			router.Use(middleware.BodyStorageCleanup(), middleware.TokenAuthWithAudioLookup(ReplayAudio))
			router.GET("/v1/audio/tasks/:task_id", AudioTaskFetch)
			router.POST("/v1/audio/speech", middleware.Distribute(), middleware.ModelRequestRateLimit(), func(c *gin.Context) { Relay(c, types.RelayFormatOpenAIAudio) })
			request := func(id string) *httptest.ResponseRecorder {
				body := fmt.Sprintf(`{"model":"muse-tts","input":"fixture","response_format":"wav","async":%t}`, scenario != "valid")
				req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(body))
				if id != "" {
					req = httptest.NewRequest(http.MethodGet, "/v1/audio/tasks/"+id, nil)
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer sk-"+token.Key)
				req.Header.Set("Idempotency-Key", "tts")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equal(t, 200, rec.Code, rec.Body.String())
				require.NotContains(t, rec.Body.String(), "remote-")
				require.NotContains(t, rec.Body.String(), "opaque")
				return rec
			}
			first := request("")
			replay := request("")
			require.Equal(t, first.Body.Bytes(), replay.Body.Bytes())
			require.EqualValues(t, 1, posts.Load())
			var task model.Task
			require.NoError(t, db.First(&task).Error)
			var row model.MediaDispatch
			require.NoError(t, db.Where("task_row_id = ?", task.ID).First(&row).Error)
			checkFunds := func(charged int) {
				require.NoError(t, db.First(user, user.Id).Error)
				require.NoError(t, db.First(token, token.Id).Error)
				require.NoError(t, db.First(ch, ch.Id).Error)
				require.Equal(t, 1, user.RequestCount)
				require.Equal(t, 3000-charged, user.Quota)
				require.Equal(t, 3000-charged, token.RemainQuota)
				require.Equal(t, charged, token.UsedQuota)
				require.Equal(t, charged, user.UsedQuota)
				require.EqualValues(t, charged, ch.UsedQuota)
			}
			checkFunds(1000)
			saved := request(task.TaskID)
			owner, err := model.GetTaskAccounting(task.ID)
			require.NoError(t, err)
			require.NoError(t, model.DeliverPendingTaskAccountingLogs(t.Context(), 100))
			var consumes int64
			require.NoError(t, db.Model(&model.Log{}).Where("user_id = ? AND type = ? AND quota = ?", user.Id, model.LogTypeConsume, 1000).Count(&consumes).Error)
			require.EqualValues(t, 1, consumes)
			if scenario == "valid" {
				require.True(t, owner.MoneyApplied)
				require.EqualValues(t, model.TaskStatusSuccess, owner.DecisionStatus)
				require.Equal(t, 1000, owner.DecisionQuota)
				require.Zero(t, row.NextPoll)
				require.Equal(t, "audio/wav", first.Header().Get("Content-Type"))
				require.Equal(t, museWAV(), first.Body.Bytes())
				duration, err := common.GetAudioDuration(t.Context(), bytes.NewReader(first.Body.Bytes()), ".wav")
				require.NoError(t, err)
				require.Positive(t, duration)
				require.Equal(t, "data:audio/wav;base64,"+base64.StdEncoding.EncodeToString(museWAV()), gjson.Get(saved.Body.String(), "data.0.url").String())
				require.EqualValues(t, 1, downloads.Load())
				require.NoError(t, db.Model(&row).Update("created_at", time.Now().Unix()-180).Error)
				require.Error(t, service.ConfirmAudioFailure(task.ID, task.TaskID, "remote-A", 17))
				checkFunds(1000)
				return
			}
			require.Equal(t, "queued", gjson.Get(saved.Body.String(), "status").String())
			require.False(t, gjson.Get(saved.Body.String(), "data").Exists())
			require.Empty(t, owner.DecisionID)
			require.False(t, owner.MoneyApplied)
			require.NoError(t, db.Model(&row).Update("created_at", time.Now().Unix()-180).Error)
			if scenario == "conflict" {
				require.Empty(t, row.ProviderID)
				require.Nil(t, row.ProviderRef)
				require.Zero(t, row.NextPoll)
				require.NoError(t, service.PollCangyuanAudio())
				require.Zero(t, polls.Load())
				require.Zero(t, downloads.Load())
				require.Error(t, service.ConfirmAudioFailure(task.ID, task.TaskID, "remote-A", 17))
				require.NoError(t, service.ReconcileAudio(task.ID, task.TaskID, "", true, 17))
				require.NoError(t, service.PollCangyuanAudio())
			} else {
				require.Equal(t, "remote-A", row.ProviderID)
				require.Positive(t, row.NextPoll)
				raw, err := common.Marshal(gin.H{"audio": true, "confirmed_failed": true, "confirmed_unbilled": true, "provider_id": row.ProviderID, "task_row_id": task.ID, "task_id": task.TaskID})
				require.NoError(t, err)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Set("role", common.RoleAdminUser)
				c.Set("id", 17)
				c.Request = httptest.NewRequest(http.MethodPost, "/api/task/cangyuan/reconcile", bytes.NewReader(raw))
				ReconcileCangyuanVideo(c)
				require.Equal(t, http.StatusForbidden, rec.Code)
				if scenario == "poll-race" {
					require.NoError(t, db.Model(&row).Update("next_poll", 1).Error)
					done := make(chan error, 1)
					go func() { done <- service.PollCangyuanAudio() }()
					select {
					case <-started:
					case <-time.After(5 * time.Second):
						t.Fatal("poll did not reach download")
					}
					err := service.ConfirmAudioFailure(task.ID, task.TaskID, row.ProviderID, 17)
					close(release)
					require.NoError(t, <-done)
					require.NoError(t, err)
				} else {
					require.Positive(t, row.Failures)
					require.NoError(t, service.ConfirmAudioFailure(task.ID, task.TaskID, row.ProviderID, 17))
				}
				require.EqualValues(t, 1, downloads.Load())
			}
			require.Equal(t, "failed", gjson.Get(request(task.TaskID).Body.String(), "status").String())
			checkFunds(0)
			var refunds int64
			require.NoError(t, db.Model(&model.Log{}).Where("user_id = ? AND type = ? AND quota = ?", user.Id, model.LogTypeRefund, 1000).Count(&refunds).Error)
			require.EqualValues(t, 1, refunds)
			var results int64
			require.NoError(t, db.Model(&model.AudioTaskResult{}).Count(&results).Error)
			require.Zero(t, results)
		})
	}
}
