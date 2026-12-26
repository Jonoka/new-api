package model

import (
	"bytes"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/stretchr/testify/require"
)

func TestCangyuanAudioDecision(t *testing.T) {
	for _, fixture := range groupReservationDatabases(t) {
		t.Run(fixture.name, func(t *testing.T) {
			db := taskAccountingMatrixDatabase(t, fixture)
			require.NoError(t, db.AutoMigrate(&MediaDispatch{}, &AudioTaskResult{}))
			task, user, token, channel := seedPlatformAccountingMatrix(t, db, constant.TaskPlatformCangyuanAudio)
			require.NoError(t, ResolveMediaDispatch(task.Dispatch, "provider", common.GetUUID(), 0))
			owner, err := OwnedAudioTask(user.Id, token.Id, task.TaskID)
			require.NoError(t, err)
			require.NotNil(t, owner)
			for _, wrong := range [][2]int{{user.Id + 1, token.Id}, {user.Id, token.Id + 1}} {
				other, err := OwnedAudioTask(wrong[0], wrong[1], task.TaskID)
				require.NoError(t, err)
				require.Nil(t, other)
			}
			_, found, err := GetByTaskId(user.Id, task.TaskID)
			require.NoError(t, err)
			require.False(t, found)
			now := time.Now().Unix()
			video, err := DueMediaDispatches(now+1, 1000)
			require.NoError(t, err)
			for _, row := range video {
				require.NotEqual(t, task.ID, row.TaskRowID)
			}
			audio, err := DueAudioDispatches(now+1, 1000)
			require.NoError(t, err)
			var claimed bool
			for _, row := range audio {
				if row.TaskRowID != task.ID {
					continue
				}
				other := row
				claimed, err = row.Reschedule(now+65, 0)
				require.NoError(t, err)
				won, err := other.Reschedule(now+65, 0)
				require.NoError(t, err)
				require.False(t, won)
			}
			require.True(t, claimed)
			// Exercise delivery above MySQL TEXT size without putting the bytes in the ledger.
			body, err := common.Marshal(map[string]string{"text": string(bytes.Repeat([]byte("synthetic"), 10000))})
			require.NoError(t, err)
			request := TaskTerminalDecision{TaskRowID: task.ID, ExpectedStatus: task.Status, Status: TaskStatusSuccess, FinalQuota: 300, Progress: "100%", Data: body}
			decision, err := AcceptTaskTerminalDecision(t.Context(), request)
			require.NoError(t, err)
			require.True(t, decision.Won)
			require.Less(t, len(decision.Accounting.DecisionJSON), 1000)
			_, err = ReadAudioResult(owner)
			require.Error(t, err)
			request.Status, request.FinalQuota, request.Data = TaskStatusFailure, 0, nil
			duplicate, err := AcceptTaskTerminalDecision(t.Context(), request)
			require.NoError(t, err)
			require.False(t, duplicate.Won)
			for range 2 {
				applied, err := ApplyTaskAccountingDecision(t.Context(), task.ID)
				require.NoError(t, err)
				require.True(t, applied.Applied)
			}
			assertTaskAccountingMatrix(t, db, task, user, token, channel, 300)
			require.Empty(t, task.Data)
			require.Empty(t, task.PrivateData.ResultURL)
			saved, err := ReadAudioResult(task)
			require.NoError(t, err)
			require.Equal(t, body, saved)
			retired, err := FindMediaDispatch(task.Dispatch.KeyHash)
			require.NoError(t, err)
			require.Zero(t, retired.NextPoll)
			t.Run("bound-interrupted", func(t *testing.T) {
				order, payer, credential, ch := seedPlatformAccountingMatrix(t, db, constant.TaskPlatformCangyuanAudio)
				require.NoError(t, ResolveMediaDispatch(order.Dispatch, "bound", common.GetUUID(), 0))
				require.NoError(t, db.Model(order.Dispatch).Update("created_at", now-180).Error)
				d := TaskTerminalDecision{TaskRowID: order.ID, ExpectedStatus: order.Status, Status: TaskStatusFailure, Progress: "100%",
					MediaOperator: 17, MediaPlatform: constant.TaskPlatformCangyuanAudio, MediaLocalID: order.TaskID, MediaProviderID: "bound"}
				for _, bad := range []func(*TaskTerminalDecision){
					func(c *TaskTerminalDecision) { c.MediaPlatform = constant.TaskPlatformCangyuanVideo },
					func(c *TaskTerminalDecision) { c.MediaLocalID = task.TaskID },
					func(c *TaskTerminalDecision) { c.MediaProviderID = "different" },
					func(c *TaskTerminalDecision) { c.Status = TaskStatusSuccess; c.FinalQuota = 300; c.Data = body },
				} {
					invalid := d
					bad(&invalid)
					_, err := AcceptTaskTerminalDecision(t.Context(), invalid)
					require.ErrorIs(t, err, ErrTaskAccountingConflict)
				}
				accepted, err := AcceptTaskTerminalDecision(t.Context(), d)
				require.NoError(t, err)
				require.True(t, accepted.Won)
				require.False(t, accepted.Applied)
				assertTaskAccountingMatrix(t, db, order, payer, credential, ch, 300)
				// The process may exit before apply. Re-enter solely by the durable
				// row, then verify that a duplicate cannot apply the refund again.
				for range 2 {
					applied, err := ApplyTaskAccountingDecision(t.Context(), order.ID)
					require.NoError(t, err)
					require.True(t, applied.Applied)
				}
				assertTaskAccountingMatrix(t, db, order, payer, credential, ch, 0)
				require.EqualValues(t, TaskStatusFailure, order.Status)
				duplicate, err := AcceptTaskTerminalDecision(t.Context(), d)
				require.NoError(t, err)
				require.False(t, duplicate.Won)
				require.True(t, duplicate.Applied)
				d.MediaOperator = 18
				_, err = AcceptTaskTerminalDecision(t.Context(), d)
				require.ErrorIs(t, err, ErrTaskAccountingConflict)
				closed, err := FindMediaDispatch(order.Dispatch.KeyHash)
				require.NoError(t, err)
				require.Zero(t, closed.NextPoll)
			})
		})
	}
}
