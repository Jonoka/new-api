package model

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"gorm.io/gorm"
)

// StageVideoSubmission ties the unique dispatch to the active reservation
// before the ordinary adapter is allowed to send. Until a definite refusal,
// expiry must transfer that reservation to accounting instead of releasing it.
func StageVideoSubmission(task *Task, submissionID, lease string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		if task.Quota == 0 {
			if err := EnsureZeroTaskSubmissionTx(tx, GroupReservationRequest{
				SubmissionID: submissionID, SubmissionLeaseToken: lease, SubmissionOperationID: common.GetUUID(),
				Source: task.PrivateData.BillingSource, TokenId: task.PrivateData.TokenId, UserId: task.UserId,
				ModelName: task.Properties.OriginModelName, SubmissionTaskRowID: task.ID,
			}); err != nil {
				return err
			}
		}
		var owner TaskSubmission
		if err := lockForUpdate(tx).Where("submission_id = ? AND lease_token = ? AND state = ?", submissionID, lease, TaskSubmissionStateActive).First(&owner).Error; err != nil {
			return err
		}
		if owner.UserID != task.UserId || owner.TokenID != task.PrivateData.TokenId || owner.ReservedQuota != task.Quota ||
			owner.SubscriptionID != task.PrivateData.SubscriptionId || owner.FundingSource != task.PrivateData.BillingSource {
			return ErrTaskSubmissionConflict
		}
		if owner.TaskRowID == nil {
			if task.ID != 0 {
				return ErrTaskSubmissionConflict
			}
			if err := tx.Create(task).Error; err != nil {
				return err
			}
			task.Dispatch.TaskRowID = task.ID
			if err := tx.Create(task.Dispatch).Error; err != nil {
				return err
			}
			return tx.Model(&owner).Update("task_row_id", task.ID).Error
		}
		if task.ID != *owner.TaskRowID {
			return ErrTaskSubmissionConflict
		}
		if err := replaceRefusedDispatchTx(tx, task); err != nil {
			return err
		}
		result := tx.Model(&Task{}).Where("id = ? AND task_id = ? AND status = ?", task.ID, task.TaskID, TaskStatusSubmitted).Updates(taskHandoffUpdates(task))
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrTaskSubmissionConflict
		}
		return nil
	})
}

// Only the live owner can move its own refused attempt to the next route.
func replaceRefusedDispatchTx(tx *gorm.DB, task *Task) error {
	row := task.Dispatch
	row.TaskRowID = task.ID
	row.CreatedAt = getDBTimestampTx(tx)
	result := tx.Model(&MediaDispatch{}).
		Where("task_row_id = ? AND key_hash = ? AND body_hash = ? AND provider_id = ? AND rejected = ? AND next_poll = 0", task.ID, row.KeyHash, row.BodyHash, "", true).
		Updates(map[string]any{"route_hash": row.RouteHash, "rejected": false, "created_at": row.CreatedAt})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskSubmissionConflict
	}
	return nil
}

func FinishVideoSubmission(submissionID, lease string, refused bool) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var owner TaskSubmission
		if err := lockForUpdate(tx).Where("submission_id = ? AND lease_token = ?", submissionID, lease).First(&owner).Error; err != nil {
			return err
		}
		if owner.TaskRowID == nil || owner.State != TaskSubmissionStateActive {
			return ErrTaskSubmissionConflict
		}
		if refused {
			r := tx.Model(&MediaDispatch{}).Where("task_row_id = ? AND provider_id = ? AND rejected = ?", *owner.TaskRowID, "", false).Update("rejected", true)
			if r.Error != nil {
				return r.Error
			}
			if r.RowsAffected != 1 {
				return ErrTaskSubmissionConflict
			}
			return nil
		}
		var task Task
		if err := lockForUpdate(tx).First(&task, *owner.TaskRowID).Error; err != nil {
			return err
		}
		return transferVideoSubmissionTx(tx, &owner, &task)
	})
}

func transferVideoSubmissionTx(tx *gorm.DB, owner *TaskSubmission, task *Task) error {
	facts := task.PrivateData.PendingVideoLog
	if task.Platform != constant.TaskPlatformCangyuanVideo || task.Status != TaskStatusSubmitted || facts == nil ||
		owner.UserID != task.UserId || owner.TokenID != task.PrivateData.TokenId || owner.ReservedQuota != task.Quota {
		return ErrTaskSubmissionConflict
	}
	task.PrivateData.PendingVideoLog = nil
	task.Status = TaskStatusQueued
	_, err := PersistAsyncTaskHandoffTx(tx, AsyncTaskHandoffRequest{
		Task: task, ExpectedStatus: TaskStatusSubmitted, ChargedQuota: owner.ReservedQuota, InitialLog: *facts,
	})
	if err != nil {
		return err
	}
	return TransferTaskSubmissionTx(tx, owner.SubmissionID, owner.LeaseToken, task.ID, owner.ReservedQuota)
}
