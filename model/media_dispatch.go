package model

import (
	"errors"
	"time"

	"github.com/QuantumNous/new-api/constant"
	"gorm.io/gorm"
)

// A dispatch is inserted in the task handoff transaction before the sole POST.
// An empty provider ID is deliberately never eligible for automatic submission.
type MediaDispatch struct {
	TaskRowID   int64   `gorm:"primaryKey;autoIncrement:false"`
	KeyHash     string  `gorm:"type:char(64);uniqueIndex;not null"`
	BodyHash    string  `gorm:"type:char(64);not null"`
	RouteHash   string  `gorm:"type:char(64);not null"`
	ProviderID  string  `gorm:"type:varchar(191);not null"`
	ProviderRef *string `gorm:"type:char(64);uniqueIndex"`
	Rejected    bool
	NextPoll    int64 `gorm:"index"`
	Failures    int
	CreatedAt   int64
	ResolvedBy  int
}

func FindMediaDispatch(keyHash string) (*MediaDispatch, error) {
	var row MediaDispatch
	err := DB.Where("key_hash = ?", keyHash).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

// ResolveMediaDispatch chooses exactly one of binding and confirmed rejection.
// The unique provider reference prevents attaching one result to two owners.
func ResolveMediaDispatch(row *MediaDispatch, providerID, providerRef string, operator int) error {
	return ResolveMediaDispatchAt(row, providerID, providerRef, operator, time.Now().Unix())
}

func ResolveMediaDispatchAt(row *MediaDispatch, providerID, providerRef string, operator int, next int64) error {
	changes := map[string]any{"next_poll": next, "resolved_by": operator}
	if providerID == "" {
		changes["rejected"] = true
	} else {
		changes["provider_id"] = providerID
		changes["provider_ref"] = providerRef
	}
	result := DB.Model(&MediaDispatch{}).
		Where("task_row_id = ? AND provider_id = ? AND rejected = ?", row.TaskRowID, "", false).
		Updates(changes)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskAccountingConflict
	}
	return nil
}

func DueMediaDispatches(now int64, limit int) ([]MediaDispatch, error) {
	return dueDispatches(constant.TaskPlatformCangyuanVideo, now, limit)
}

func DueAudioDispatches(now int64, limit int) ([]MediaDispatch, error) {
	return dueDispatches(constant.TaskPlatformCangyuanAudio, now, limit)
}

func dueDispatches(platform constant.TaskPlatform, now int64, limit int) ([]MediaDispatch, error) {
	var rows []MediaDispatch
	err := DB.Model(&MediaDispatch{}).
		Joins("JOIN task_accountings AS a ON a.task_row_id = media_dispatches.task_row_id").
		Joins("JOIN tasks AS t ON t.id = media_dispatches.task_row_id").
		Where("t.platform = ? AND a.decision_id = ?", platform, "").
		Where("next_poll > 0 AND next_poll <= ?", now).
		Order("next_poll, media_dispatches.task_row_id").Limit(limit).Find(&rows).Error
	return rows, err
}

// The new due time doubles as a bounded lease, including across process exit.
func (row *MediaDispatch) Reschedule(next int64, failures int) (bool, error) {
	result := DB.Model(&MediaDispatch{}).
		Where("task_row_id = ? AND next_poll = ?", row.TaskRowID, row.NextPoll).
		Updates(map[string]any{"next_poll": next, "failures": failures})
	if result.Error != nil || result.RowsAffected != 1 {
		return false, result.Error
	}
	row.NextPoll = next
	row.Failures = failures
	return true, nil
}
