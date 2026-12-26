package controller

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The local server uses an untrusted certificate. Ambiguous transport errors
// must hand the owner a local ID without replay or an automatic refund.
func TestCangyuanAudioSynchronousReplay(t *testing.T) {
	db := videoRecoveryDB(t)
	require.NoError(t, db.AutoMigrate(&model.AudioTaskResult{}))
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"muse-tts":0.002}`))
	user, token := seedAsyncTaskControllerFunding(t, db, 2000)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("untrusted provider received a request") }))
	t.Cleanup(server.Close)
	ch := seedAsyncTaskControllerChannel(t, db, constant.ChannelTypeOpenAI, "audio", strings.Replace(server.URL, "127.0.0.1", "localhost", 1), dto.ChannelOtherSettings{CangyuanAudioEnabled: true, CangyuanAudioResultHosts: "files.example"})
	const body = `{"model":"muse-tts","input":"synthetic phrase","response_format":"wav"}`
	post := func(raw string, replay bool) *httptest.ResponseRecorder {
		c, rec := finalGroupRelayContext(t, user, token, ch, "fg-high-c", "fg-paid-c,fg-high-c", common.GetUUID())
		common.SetContextKey(c, constant.ContextKeyOriginalModel, "muse-tts")
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(raw))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Request.Header.Set("Idempotency-Key", "same")
		if replay {
			ReplayAudio(c)
			require.True(t, c.IsAborted())
		} else {
			Relay(c, types.RelayFormatOpenAIAudio)
		}
		return rec
	}
	first := post(body, false)
	require.Equal(t, 504, first.Code, first.Body.String())
	id := first.Header().Get("X-Cangyuan-Task-Id")
	require.True(t, strings.HasPrefix(id, "task_"))
	require.Equal(t, id, gjson.Get(first.Body.String(), "id").String())
	require.Equal(t, 409, post(strings.Replace(body, "phrase", "different", 1), true).Code)
	task, err := model.OwnedAudioTask(user.Id, token.Id, id)
	require.NoError(t, err)
	require.NotNil(t, task)
	require.Equal(t, 2000, task.Quota)
	require.Equal(t, "fg-high-c", task.Group)
	require.NoError(t, service.PollCangyuanAudio())
	require.NoError(t, db.First(token, token.Id).Error)
	require.Zero(t, token.RemainQuota)
	var dispatch model.MediaDispatch
	require.NoError(t, db.Where("task_row_id = ?", task.ID).First(&dispatch).Error)
	require.Empty(t, dispatch.ProviderID)
	require.Zero(t, dispatch.NextPoll)
	require.NotContains(t, string(task.Data), "synthetic phrase")
	// Simulate a verified private result from the separate TLS protocol test.
	wav := museWAV()
	task.SetData(map[string]any{"id": id, "object": "audio.task", "type": "speech", "status": "completed", "data": []map[string]string{{"kind": "audio", "url": "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(wav)}}})
	task.Status = model.TaskStatusSuccess
	task.Progress = "100%"
	_, err = service.FinalizeTaskAccounting(t.Context(), task, model.TaskStatusQueued, task.Quota, "synthetic result")
	require.NoError(t, err)
	result := post(body, true)
	require.Equal(t, 200, result.Code)
	require.Equal(t, "audio/wav", result.Header().Get("Content-Type"))
	require.Equal(t, wav, result.Body.Bytes())
	duration, err := common.GetAudioDuration(t.Context(), bytes.NewReader(result.Body.Bytes()), ".wav")
	require.NoError(t, err)
	require.Positive(t, duration)
	require.NoError(t, db.First(user, user.Id).Error)
	require.Equal(t, 1, user.RequestCount)
	require.Zero(t, user.Quota)
}

func museWAV() []byte {
	wav := make([]byte, 44+320)
	copy(wav, "RIFF")
	binary.LittleEndian.PutUint32(wav[4:], uint32(len(wav)-8))
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1)
	binary.LittleEndian.PutUint16(wav[22:], 1)
	binary.LittleEndian.PutUint32(wav[24:], 16000)
	binary.LittleEndian.PutUint32(wav[28:], 32000)
	binary.LittleEndian.PutUint16(wav[32:], 2)
	binary.LittleEndian.PutUint16(wav[34:], 16)
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:], 320)
	return wav
}

func TestCangyuanAudioRejectVideoParent(t *testing.T) {
	db := videoRecoveryDB(t)
	user, token := seedAsyncTaskControllerFunding(t, db, 3000)
	require.NoError(t, db.Model(user).Update("group", "fg-same").Error)
	for _, action := range []string{"speech", "transcription"} {
		t.Run(action, func(t *testing.T) {
			parent := model.Task{UserId: user.Id, TaskID: model.GenerateTaskID(), Platform: constant.TaskPlatformCangyuanAudio, Group: "fg-same", Action: action, Status: model.TaskStatusSuccess, Progress: "100%", PrivateData: model.TaskPrivateData{TokenId: token.Id}}
			require.NoError(t, db.Create(&parent).Error)
			require.False(t, parent.HasNativeVideoMetadata())
			rec := videoEntry(videoEntryRouter(), token.Key, http.MethodPost, "/v1/videos/"+parent.TaskID+"/remix", "audio-parent-"+action)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Equal(t, "task_not_exist", gjson.Get(rec.Body.String(), "code").String())
			var count int64
			require.NoError(t, db.Model(&model.TaskSubmission{}).Count(&count).Error)
			require.Zero(t, count)
		})
	}
}
