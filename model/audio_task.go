package model

import (
	"github.com/QuantumNous/new-api/constant"
)

// AudioTaskResult is deliberately separate from list queries and accounting
// JSON. A result can exceed MySQL TEXT and belongs only to the submitting token.
type AudioTaskResult struct {
	TaskRowID int64  `gorm:"primaryKey;autoIncrement:false"`
	Body      []byte `json:"-" gorm:"not null"`
}

func OwnedAudioTask(userID, tokenID int, localID string) (*Task, error) {
	var matches []Task
	err := DB.Where("platform = ? AND user_id = ? AND task_id = ?", constant.TaskPlatformCangyuanAudio, userID, localID).Limit(2).Find(&matches).Error
	if err != nil {
		return nil, err
	}
	if len(matches) != 1 || tokenID <= 0 || matches[0].PrivateData.TokenId != tokenID || matches[0].TaskID != localID {
		return nil, nil
	}
	return &matches[0], nil
}

func ReadAudioResult(task *Task) ([]byte, error) {
	if task.Platform != constant.TaskPlatformCangyuanAudio || task.Status != TaskStatusSuccess {
		return nil, ErrTaskAccountingConflict
	}
	var result AudioTaskResult
	err := DB.Where("task_row_id = ?", task.ID).Take(&result).Error
	return result.Body, err
}
