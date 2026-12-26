package model

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestTaskAccountingMediaDispatchCrossDatabase(t *testing.T) {
	for _, fixture := range groupReservationDatabases(t) {
		t.Run(fixture.name, func(t *testing.T) {
			db := taskAccountingMatrixDatabase(t, fixture)
			require.NoError(t, db.AutoMigrate(&MediaDispatch{}))
			seed, user, token, channel := seedTaskAccountingMatrix(t, db)
			key := common.GetUUID()
			claim := func() (*Task, error) {
				task := &Task{TaskID: GenerateTaskID(), UserId: user.Id, ChannelId: channel.Id, Group: seed.Group, Status: TaskStatusQueued,
					Platform: constant.TaskPlatformCangyuanVideo, PrivateData: TaskPrivateData{BillingSource: TaskAccountingFundingWallet, TokenId: token.Id},
					Dispatch: &MediaDispatch{KeyHash: key, BodyHash: "fixture", RouteHash: "route"}}
				err := db.Transaction(func(tx *gorm.DB) error {
					_, err := PersistAsyncTaskHandoffTx(tx, AsyncTaskHandoffRequest{Task: task, ChargedQuota: 0,
						InitialLog: TaskAccountingLogFacts{UserID: user.Id, ModelName: "video"}})
					return err
				})
				return task, err
			}
			var wg sync.WaitGroup
			winners := make(chan *Task, 4)
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if task, err := claim(); err == nil {
						winners <- task
					}
				}()
			}
			wg.Wait()
			require.Len(t, winners, 1)
			task := <-winners
			row, err := FindMediaDispatch(key)
			require.NoError(t, err)
			require.NotNil(t, row)
			require.Equal(t, task.ID, row.TaskRowID)
			require.NoError(t, ResolveMediaDispatch(row, "provider", fmt.Sprintf("ref-%s", key), 0))
			require.Error(t, ResolveMediaDispatch(row, "", "", 1))
			due, err := DueMediaDispatches(time.Now().Unix()+1, 1000)
			require.NoError(t, err)
			found := false
			for _, entry := range due {
				if entry.TaskRowID != task.ID {
					continue
				}
				found = true
				other := entry
				ok, err := entry.Reschedule(entry.NextPoll+60, 0)
				require.NoError(t, err)
				require.True(t, ok)
				ok, err = other.Reschedule(other.NextPoll+60, 0)
				require.NoError(t, err)
				require.False(t, ok)

				// Terminal accounting must retire even the winning poller's lease.
				decision, err := AcceptTaskTerminalDecision(t.Context(), TaskTerminalDecision{
					TaskRowID: task.ID, ExpectedStatus: TaskStatusQueued, Status: TaskStatusSuccess, Progress: "100%",
				})
				require.NoError(t, err)
				require.True(t, decision.Won)
				applied, err := ApplyTaskAccountingDecision(t.Context(), task.ID)
				require.NoError(t, err)
				require.True(t, applied.Applied)
				retired, err := FindMediaDispatch(key)
				require.NoError(t, err)
				require.NotNil(t, retired)
				require.Zero(t, retired.NextPoll)
				ok, err = entry.Reschedule(entry.NextPoll+60, 0)
				require.NoError(t, err)
				require.False(t, ok)
			}
			require.True(t, found)
			var count int64
			require.NoError(t, db.Model(&Task{}).Where("user_id = ?", user.Id).Count(&count).Error)
			require.EqualValues(t, 2, count)
			t.Run("mixed-crash", func(t *testing.T) {
				checkVideoCrashRecovery(t, db, user, token, channel)
			})
		})
	}
}

func checkVideoCrashRecovery(t *testing.T, db *gorm.DB, user *User, token *Token, channel *Channel) {
	request := GroupReservationRequest{
		Source: GroupReservationWallet, UserId: user.Id, TokenId: token.Id, TokenKey: token.Key,
		TargetReserved: 200, ModelName: "mixed", SubmissionID: common.GetUUID(),
		SubmissionLeaseToken: common.GetUUID(), SubmissionOperationID: common.GetUUID(),
	}
	_, err := ReconcileGroupReservation(request)
	require.NoError(t, err)
	task := &Task{
		TaskID: GenerateTaskID(), UserId: user.Id, ChannelId: channel.Id, Group: "paid", Quota: 200,
		Platform: constant.TaskPlatformCangyuanVideo, Status: TaskStatusSubmitted,
		PrivateData: TaskPrivateData{BillingSource: TaskAccountingFundingWallet, TokenId: token.Id, TaskProtocol: TaskProtocolSoraVideoPending,
			PendingVideoLog: &TaskAccountingLogFacts{UserID: user.Id, ModelName: "mixed"}},
		Dispatch: &MediaDispatch{KeyHash: common.GetUUID(), BodyHash: "body", RouteHash: "route"},
	}
	require.NoError(t, StageVideoSubmission(task, request.SubmissionID, request.SubmissionLeaseToken))
	require.Error(t, StageVideoSubmission(task, request.SubmissionID, request.SubmissionLeaseToken))
	require.NoError(t, db.Model(&TaskSubmission{}).Where("submission_id = ?", request.SubmissionID).Update("lease_expires_at", 1).Error)
	for range 2 {
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			_, _, err := releaseExpiredTaskSubmissionTx(tx, request.SubmissionID)
			return err
		}))
	}
	var owner TaskSubmission
	require.NoError(t, db.Where("submission_id = ?", request.SubmissionID).First(&owner).Error)
	require.Equal(t, TaskSubmissionStateTransferred, owner.State)
	require.Equal(t, 200, owner.AcceptedQuota)
	recovered, err := GetTaskByRowID(task.ID)
	require.NoError(t, err)
	require.EqualValues(t, TaskStatusQueued, recovered.Status)
	require.Nil(t, recovered.PrivateData.PendingVideoLog)
	row, err := FindMediaDispatch(task.Dispatch.KeyHash)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Empty(t, row.ProviderID)
	require.Zero(t, row.NextPoll)
	wallet, remaining, used := readGroupReservationBalances(t, db, user.Id, token.Id)
	require.Equal(t, 1500, wallet)
	require.Equal(t, 1500, remaining)
	require.Equal(t, 500, used)
	var events int64
	require.NoError(t, db.Model(&TaskAccountingEvent{}).Where("task_row_id = ?", task.ID).Count(&events).Error)
	require.EqualValues(t, 1, events)
}
