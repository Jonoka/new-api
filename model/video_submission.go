package model

import (
	"context"
	"time"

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
		now := getDBTimestampTx(tx)
		if owner.LeaseExpiresAt <= now {
			return ErrTaskSubmissionLeaseLost
		}
		task.Dispatch.CreatedAt = now
		// Renew while holding the live owner, so the fixed HTTP deadline falls
		// inside this lease even after a long admission or a refused attempt.
		if err := tx.Model(&owner).Update("lease_expires_at", now+int64(TaskSubmissionLeaseDuration/time.Second)).Error; err != nil {
			return err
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

// The native sender owns a live reservation. The dedicated sender has already
// transferred it. An expired native owner cannot use the dedicated path.
func CheckVideoDispatch(ctx context.Context, task *Task, submissionID, lease string) error {
	row := task.Dispatch
	if task.Platform != constant.TaskPlatformCangyuanVideo && task.Platform != constant.TaskPlatformCangyuanAudio {
		return ErrTaskSubmissionConflict
	}
	if row == nil || row.TaskRowID != task.ID || task.ID <= 0 || submissionID == "" || lease == "" {
		return ErrTaskSubmissionConflict
	}
	db := DB.WithContext(ctx)
	deadline, bounded := ctx.Deadline()
	if !bounded || ctx.Err() != nil || !time.Now().Before(deadline) {
		return ErrTaskSubmissionLeaseLost
	}
	if deadline.After(time.Unix(row.CreatedAt, 0).Add(VideoDispatchTimeout)) {
		return ErrTaskSubmissionLeaseLost
	}
	query := db.Model(&TaskSubmission{}).
		Joins("JOIN tasks AS t ON t.id = task_submissions.task_row_id").
		Joins("JOIN media_dispatches AS d ON d.task_row_id = t.id").
		Joins("LEFT JOIN task_accountings AS a ON a.task_row_id = t.id").
		Where("task_submissions.submission_id = ? AND task_submissions.lease_token = ?", submissionID, lease).
		Where("task_submissions.user_id = ? AND task_submissions.token_id = ?", task.UserId, task.PrivateData.TokenId).
		Where("t.id = ? AND t.task_id = ? AND t.user_id = ? AND t.channel_id = ? AND t.platform = ?", task.ID, task.TaskID, task.UserId, task.ChannelId, task.Platform).
		Where("d.key_hash = ? AND d.body_hash = ? AND d.route_hash = ? AND d.created_at = ?", row.KeyHash, row.BodyHash, row.RouteHash, row.CreatedAt).
		Where("d.rejected = ? AND d.provider_id = ? AND d.next_poll = 0", false, "")
	if task.IsNativeVideoDispatch() {
		query = query.Where("task_submissions.state = ? AND task_submissions.lease_expires_at > ? AND t.status = ? AND a.task_row_id IS NULL", TaskSubmissionStateActive, deadline.Unix(), TaskStatusSubmitted)
	} else {
		query = query.Where("task_submissions.state = ? AND t.status = ? AND a.decision_id = ? AND a.money_applied = ?", TaskSubmissionStateTransferred, TaskStatusQueued, "", false)
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return err
	}
	if count != 1 || ctx.Err() != nil || !time.Now().Before(deadline) {
		return ErrTaskSubmissionLeaseLost
	}
	return nil
}

const VideoDispatchTimeout = 30 * time.Second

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
