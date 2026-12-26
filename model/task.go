package model

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	commonRelay "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/types"
)

type TaskStatus string

func (t TaskStatus) ToVideoStatus() string {
	var status string
	switch t {
	case TaskStatusQueued, TaskStatusSubmitted:
		status = dto.VideoStatusQueued
	case TaskStatusInProgress:
		status = dto.VideoStatusInProgress
	case TaskStatusSuccess:
		status = dto.VideoStatusCompleted
	case TaskStatusFailure:
		status = dto.VideoStatusFailed
	default:
		status = dto.VideoStatusUnknown // Default fallback
	}
	return status
}

const (
	TaskStatusNotStart   TaskStatus = "NOT_START"
	TaskStatusSubmitted             = "SUBMITTED"
	TaskStatusQueued                = "QUEUED"
	TaskStatusInProgress            = "IN_PROGRESS"
	TaskStatusFailure               = "FAILURE"
	TaskStatusSuccess               = "SUCCESS"
	TaskStatusUnknown               = "UNKNOWN"
)

type Task struct {
	Dispatch   *MediaDispatch        `json:"-" gorm:"-"`
	ID         int64                 `json:"id" gorm:"primary_key;AUTO_INCREMENT"`
	CreatedAt  int64                 `json:"created_at" gorm:"index"`
	UpdatedAt  int64                 `json:"updated_at"`
	TaskID     string                `json:"task_id" gorm:"type:varchar(191);index"` // 第三方id，不一定有/ song id\ Task id
	Platform   constant.TaskPlatform `json:"platform" gorm:"type:varchar(30);index"` // 平台
	UserId     int                   `json:"user_id" gorm:"index"`
	Group      string                `json:"group" gorm:"type:varchar(50)"` // 修正计费用
	ChannelId  int                   `json:"channel_id" gorm:"index"`
	Quota      int                   `json:"quota"`
	Action     string                `json:"action" gorm:"type:varchar(40);index"` // 任务类型, song, lyrics, description-mode
	Status     TaskStatus            `json:"status" gorm:"type:varchar(20);index"` // 任务状态
	FailReason string                `json:"fail_reason"`
	SubmitTime int64                 `json:"submit_time" gorm:"index"`
	StartTime  int64                 `json:"start_time" gorm:"index"`
	FinishTime int64                 `json:"finish_time" gorm:"index"`
	Progress   string                `json:"progress" gorm:"type:varchar(20);index"`
	Properties Properties            `json:"properties" gorm:"type:json"`
	Username   string                `json:"username,omitempty" gorm:"-"`
	// 禁止返回给用户，内部可能包含key等隐私信息
	PrivateData TaskPrivateData `json:"-" gorm:"column:private_data;type:json"`
	Data        json.RawMessage `json:"data" gorm:"type:json"`
}

func (t *Task) SetData(data any) {
	b, _ := common.Marshal(data)
	t.Data = json.RawMessage(b)
}

func (t *Task) GetData(v any) error {
	return common.Unmarshal(t.Data, &v)
}

type Properties struct {
	Input             string `json:"input"`
	UpstreamModelName string `json:"upstream_model_name,omitempty"`
	OriginModelName   string `json:"origin_model_name,omitempty"`
}

func (m *Properties) Scan(val interface{}) error {
	bytesValue, _ := val.([]byte)
	if len(bytesValue) == 0 {
		*m = Properties{}
		return nil
	}
	return common.Unmarshal(bytesValue, m)
}

func (m Properties) Value() (driver.Value, error) {
	if m == (Properties{}) {
		return nil, nil
	}
	return common.Marshal(m)
}

type TaskPrivateData struct {
	AudioFormat        string `json:"audio_format,omitempty"`
	AudioAsync         bool   `json:"audio_async,omitempty"`
	PublicParentTaskID string `json:"public_parent_task_id,omitempty"`

	NativeRouteHash string                  `json:"native_route_hash,omitempty"`
	PendingVideoLog *TaskAccountingLogFacts `json:"pending_video_log,omitempty"`
	Key             string                  `json:"key,omitempty"`
	UpstreamTaskID  string                  `json:"upstream_task_id,omitempty"` // 上游真实 task ID
	ResultURL       string                  `json:"result_url,omitempty"`       // 任务成功后的结果 URL（视频地址等）
	RequestPath     string                  `json:"request_path,omitempty"`     // 提交任务时的本地请求路径，用于轮询选择上游兼容路径
	PollPath        string                  `json:"poll_path,omitempty"`        // 提交成功时冻结的上游轮询路径模板
	TaskProtocol    string                  `json:"task_protocol,omitempty"`    // 提交成功时冻结的上游任务协议
	ClientPlatform  string                  `json:"client_platform,omitempty"`  // 对外响应协议（例如 canvas_image）
	// 计费上下文：用于异步退款/差额结算（轮询阶段读取）
	BillingSource         string                       `json:"billing_source,omitempty"`          // "wallet" 或 "subscription"
	SubscriptionId        int                          `json:"subscription_id,omitempty"`         // 订阅 ID，用于订阅退款
	TokenId               int                          `json:"token_id,omitempty"`                // 令牌 ID，用于令牌额度退款
	BillingContext        *TaskBillingContext          `json:"billing_context,omitempty"`         // 计费参数快照（用于轮询阶段重新计算）
	TieredBillingSnapshot *billingexpr.BillingSnapshot `json:"tiered_billing_snapshot,omitempty"` // 阶梯计费快照
}

// TaskBillingContext 记录任务提交时的计费参数，以便轮询阶段可以重新计算额度。
type TaskBillingContext struct {
	ModelPrice      float64              `json:"model_price,omitempty"`       // 模型单价
	ModelPriceUnit  types.ModelPriceUnit `json:"model_price_unit,omitempty"`  // 固定价格单位：request 或 second
	GroupRatio      float64              `json:"group_ratio,omitempty"`       // 分组倍率
	ModelRatio      float64              `json:"model_ratio,omitempty"`       // 模型倍率
	OtherRatios     map[string]float64   `json:"other_ratios,omitempty"`      // 附加倍率（时长、分辨率等）
	BillingMeta     map[string]string    `json:"billing_meta,omitempty"`      // 可读计费规格（分辨率、质量等）
	OriginModelName string               `json:"origin_model_name,omitempty"` // 模型名称，必须为OriginModelName
	PerCallBilling  bool                 `json:"per_call_billing,omitempty"`  // 固定价格计费：禁止回退到 token 重算
}

const TaskProtocolOpenAIImageTasks = "openai_image_tasks"
const TaskProtocolOpenAIVideoPending = "openai_video_pending"
const TaskProtocolSoraVideoPending = "sora_video_pending"

func (t *Task) IsNativeVideoDispatch() bool {
	return t.Platform == constant.TaskPlatformCangyuanVideo &&
		(t.PrivateData.TaskProtocol == TaskProtocolSoraVideoPending || t.PrivateData.TaskProtocol == TaskProtocolOpenAIVideoPending)
}

// Native video and async images can share a numeric channel platform and the
// textGenerate action. Older native videos may lack both a path and an action.
func (t *Task) HasNativeVideoMetadata() bool {
	if t.Platform == constant.TaskPlatformCangyuanAudio || t.PrivateData.ClientPlatform != "" || strings.Contains(t.PrivateData.PollPath, "/images/") ||
		(t.PrivateData.TaskProtocol != "" && !t.IsNativeVideoDispatch()) {
		return false
	}
	switch t.Action {
	case "", constant.TaskActionGenerate, constant.TaskActionTextGenerate, constant.TaskActionFirstTailGenerate,
		constant.TaskActionReferenceGenerate, constant.TaskActionRemix:
	default:
		return false
	}
	path, _, _ := strings.Cut(t.PrivateData.RequestPath, "?")
	if path == "" {
		return true
	}
	path = strings.TrimPrefix(path, "/canvas")
	return path == "/v1/videos" || path == "/v1/video/generations" ||
		(strings.HasPrefix(path, "/v1/videos/") && strings.HasSuffix(path, "/remix"))
}

// PublicVideoData projects the original receipt at read time, including old
// records without a verified local parent. Never trust a provider's parent ID.
func (t *Task) PublicVideoData() ([]byte, error) {
	var data map[string]any
	if len(t.Data) > 0 {
		if err := common.UnmarshalUseNumber(t.Data, &data); err != nil {
			return nil, err
		}
	}
	if data == nil {
		data = make(map[string]any)
	}
	for field := range data {
		if strings.EqualFold(field, "remixed_from_video_id") || strings.EqualFold(field, "id") || strings.EqualFold(field, "task_id") {
			delete(data, field)
		}
	}
	data["id"], data["task_id"] = t.TaskID, t.TaskID
	if parent := t.PrivateData.PublicParentTaskID; parent != "" {
		data["remixed_from_video_id"] = parent
	}
	return common.Marshal(data)
}

// History and generic task endpoints also expose the provider receipt.
func (t *Task) PublicData() json.RawMessage {
	if !t.IsNativeVideoDispatch() && t.Action != constant.TaskActionRemix && t.PrivateData.PublicParentTaskID == "" {
		kind, _ := strconv.Atoi(string(t.Platform))
		if (kind != constant.ChannelTypeSora && kind != constant.ChannelTypeOpenAI) || !t.HasNativeVideoMetadata() {
			return t.Data
		}
	}
	data, _ := t.PublicVideoData()
	return data
}

// GetUpstreamTaskID 获取上游真实 task ID（用于与 provider 通信）
// 旧数据没有 UpstreamTaskID 时，TaskID 本身就是上游 ID
func (t *Task) GetUpstreamTaskID() string {
	if t.PrivateData.UpstreamTaskID != "" {
		return t.PrivateData.UpstreamTaskID
	}
	return t.TaskID
}

// GetResultURL 获取任务结果 URL（视频地址等）
// 新数据存在 PrivateData.ResultURL 中；旧数据回退到 FailReason（历史兼容）
func (t *Task) GetResultURL() string {
	if t.PrivateData.ResultURL != "" {
		return t.PrivateData.ResultURL
	}
	return t.FailReason
}

// GenerateTaskID 生成对外暴露的 task_xxxx 格式 ID
func GenerateTaskID() string {
	key, _ := common.GenerateRandomCharsKey(32)
	return "task_" + key
}

func (p *TaskPrivateData) Scan(val interface{}) error {
	bytesValue, _ := val.([]byte)
	if len(bytesValue) == 0 {
		return nil
	}
	return common.Unmarshal(bytesValue, p)
}

func (p TaskPrivateData) Value() (driver.Value, error) {
	if (p == TaskPrivateData{}) {
		return nil, nil
	}
	return common.Marshal(p)
}

// SyncTaskQueryParams 用于包含所有搜索条件的结构体，可以根据需求添加更多字段
type SyncTaskQueryParams struct {
	Platform       constant.TaskPlatform
	ChannelID      string
	TaskID         string
	UserID         string
	Action         string
	Status         string
	StartTimestamp int64
	EndTimestamp   int64
	UserIDs        []int
}

func InitTask(platform constant.TaskPlatform, relayInfo *commonRelay.RelayInfo) *Task {
	properties := Properties{}
	privateData := TaskPrivateData{}
	if relayInfo != nil && relayInfo.TaskRelayInfo != nil {
		privateData.PublicParentTaskID = relayInfo.PublicParentTaskID
	}
	if relayInfo != nil && relayInfo.ChannelMeta != nil {
		if relayInfo.ChannelMeta.ChannelType == constant.ChannelTypeGemini ||
			relayInfo.ChannelMeta.ChannelType == constant.ChannelTypeVertexAi ||
			relayInfo.ChannelMeta.ChannelType == constant.ChannelTypeXai {
			privateData.Key = relayInfo.ChannelMeta.ApiKey
		}
		if relayInfo.UpstreamModelName != "" {
			properties.UpstreamModelName = relayInfo.UpstreamModelName
		}
		if relayInfo.OriginModelName != "" {
			properties.OriginModelName = relayInfo.OriginModelName
		}
	}

	// 使用预生成的公开 ID（如果有），否则新生成
	taskID := ""
	if relayInfo.TaskRelayInfo != nil && relayInfo.TaskRelayInfo.PublicTaskID != "" {
		taskID = relayInfo.TaskRelayInfo.PublicTaskID
	} else {
		taskID = GenerateTaskID()
	}

	t := &Task{
		TaskID:      taskID,
		UserId:      relayInfo.UserId,
		Group:       relayInfo.UsingGroup,
		SubmitTime:  time.Now().Unix(),
		Status:      TaskStatusNotStart,
		Progress:    "0%",
		ChannelId:   relayInfo.ChannelId,
		Platform:    platform,
		Properties:  properties,
		PrivateData: privateData,
	}
	return t
}

func TaskGetAllUserTask(userId int, startIdx int, num int, queryParams SyncTaskQueryParams) []*Task {
	var tasks []*Task
	var err error

	// 初始化查询构建器
	query := DB.Where("user_id = ?", userId).Where("platform <> ?", constant.TaskPlatformMidjourney)

	if queryParams.TaskID != "" {
		query = query.Where("task_id = ?", queryParams.TaskID)
	}
	if queryParams.Action != "" {
		query = query.Where("action = ?", queryParams.Action)
	}
	if queryParams.Status != "" {
		query = query.Where("status = ?", queryParams.Status)
	}
	if queryParams.Platform != "" {
		query = query.Where("platform = ?", queryParams.Platform)
	}
	if queryParams.StartTimestamp != 0 {
		// 假设您已将前端传来的时间戳转换为数据库所需的时间格式，并处理了时间戳的验证和解析
		query = query.Where("submit_time >= ?", queryParams.StartTimestamp)
	}
	if queryParams.EndTimestamp != 0 {
		query = query.Where("submit_time <= ?", queryParams.EndTimestamp)
	}

	// 获取数据
	err = query.Omit("channel_id").Order("id desc").Limit(num).Offset(startIdx).Find(&tasks).Error
	if err != nil {
		return nil
	}

	return tasks
}

func TaskGetAllTasks(startIdx int, num int, queryParams SyncTaskQueryParams) []*Task {
	var tasks []*Task
	var err error

	// 初始化查询构建器
	query := DB.Where("platform <> ?", constant.TaskPlatformMidjourney)

	// 添加过滤条件
	if queryParams.ChannelID != "" {
		query = query.Where("channel_id = ?", queryParams.ChannelID)
	}
	if queryParams.Platform != "" {
		query = query.Where("platform = ?", queryParams.Platform)
	}
	if queryParams.UserID != "" {
		query = query.Where("user_id = ?", queryParams.UserID)
	}
	if len(queryParams.UserIDs) != 0 {
		query = query.Where("user_id in (?)", queryParams.UserIDs)
	}
	if queryParams.TaskID != "" {
		query = query.Where("task_id = ?", queryParams.TaskID)
	}
	if queryParams.Action != "" {
		query = query.Where("action = ?", queryParams.Action)
	}
	if queryParams.Status != "" {
		query = query.Where("status = ?", queryParams.Status)
	}
	if queryParams.StartTimestamp != 0 {
		query = query.Where("submit_time >= ?", queryParams.StartTimestamp)
	}
	if queryParams.EndTimestamp != 0 {
		query = query.Where("submit_time <= ?", queryParams.EndTimestamp)
	}

	// 获取数据
	err = query.Order("id desc").Limit(num).Offset(startIdx).Find(&tasks).Error
	if err != nil {
		return nil
	}

	return tasks
}

func GetTimedOutUnfinishedTasks(cutoffUnix int64, limit int) []*Task {
	return getTimedOutUnfinishedTasks(cutoffUnix, limit, nil)
}

// GetTimedOutUnfinishedTasksByPlatforms 查询指定平台中超过截止时间的未完成任务。
// 主要用于本地异步图片包装任务，使其可以使用比全局任务更短的超时阈值。
func GetTimedOutUnfinishedTasksByPlatforms(cutoffUnix int64, limit int, platforms []constant.TaskPlatform) []*Task {
	if len(platforms) == 0 {
		return nil
	}
	return getTimedOutUnfinishedTasks(cutoffUnix, limit, platforms)
}

func getTimedOutUnfinishedTasks(cutoffUnix int64, limit int, platforms []constant.TaskPlatform) []*Task {
	var tasks []*Task
	query := DB.Where("progress != ?", "100%").
		Where("status NOT IN ?", []string{TaskStatusFailure, TaskStatusSuccess}).
		Where("NOT EXISTS (?)", DB.Model(&TaskAccounting{}).Select("1").Where("task_row_id = tasks.id AND decision_id <> ?", "")).
		Where("platform NOT IN ?", []constant.TaskPlatform{constant.TaskPlatformCangyuanVideo, constant.TaskPlatformCangyuanAudio}).
		Where("submit_time < ?", cutoffUnix)
	if len(platforms) > 0 {
		query = query.Where("platform IN ?", platforms)
	} else {
		query = query.Where("platform <> ?", constant.TaskPlatformMidjourney)
	}
	err := query.
		Order("submit_time").
		Limit(limit).
		Find(&tasks).Error
	if err != nil {
		return nil
	}
	return tasks
}

func GetAllUnFinishSyncTasks(limit int) []*Task {
	var tasks []*Task
	var err error
	// get all tasks progress is not 100%
	err = DB.Where("progress != ?", "100%").
		Where("status != ?", TaskStatusFailure).
		Where("status != ?", TaskStatusSuccess).
		Where("NOT EXISTS (?)", DB.Model(&TaskAccounting{}).Select("1").Where("task_row_id = tasks.id AND decision_id <> ?", "")).
		Where("platform <> ?", constant.TaskPlatformMidjourney).
		Where("platform NOT IN ?", []constant.TaskPlatform{constant.TaskPlatformCangyuanVideo, constant.TaskPlatformCangyuanAudio}).
		Where("platform NOT IN ? OR channel_id > 0", constant.ImageTaskPlatforms()).
		Limit(limit).
		Order("id").
		Find(&tasks).Error
	if err != nil {
		return nil
	}
	return tasks
}

func GetTaskByRowID(id int64) (*Task, error) {
	if id <= 0 {
		return nil, errors.New("persisted task id is required")
	}
	var task Task
	if err := DB.First(&task, id).Error; err != nil {
		return nil, err
	}
	return &task, nil
}

func GetByOnlyTaskId(taskId string) (*Task, bool, error) {
	if taskId == "" {
		return nil, false, nil
	}
	var task *Task
	var err error
	err = DB.Where("task_id = ?", taskId).Where("platform IS NULL OR platform <> ?", constant.TaskPlatformCangyuanAudio).First(&task).Error
	exist, err := RecordExist(err)
	if err != nil {
		return nil, false, err
	}
	return task, exist, err
}

func GetByTaskId(userId int, taskId string) (*Task, bool, error) {
	if taskId == "" {
		return nil, false, nil
	}
	var task *Task
	var err error
	err = DB.Where("user_id = ? and task_id = ?", userId, taskId).
		Where("platform IS NULL OR platform <> ?", constant.TaskPlatformCangyuanAudio).
		First(&task).Error
	exist, err := RecordExist(err)
	if err != nil {
		return nil, false, err
	}
	return task, exist, err
}

func GetByTaskIds(userId int, taskIds []any) ([]*Task, error) {
	if len(taskIds) == 0 {
		return nil, nil
	}
	var task []*Task
	var err error
	err = DB.Where("user_id = ? and task_id in (?)", userId, taskIds).
		Where("platform IS NULL OR platform <> ?", constant.TaskPlatformCangyuanAudio).
		Find(&task).Error
	if err != nil {
		return nil, err
	}
	return task, nil
}

func (Task *Task) Insert() error {
	var err error
	err = DB.Create(Task).Error
	return err
}

type taskSnapshot struct {
	Status     TaskStatus
	Progress   string
	StartTime  int64
	FinishTime int64
	FailReason string
	ResultURL  string
	Data       json.RawMessage
}

func (s taskSnapshot) Equal(other taskSnapshot) bool {
	return s.Status == other.Status &&
		s.Progress == other.Progress &&
		s.StartTime == other.StartTime &&
		s.FinishTime == other.FinishTime &&
		s.FailReason == other.FailReason &&
		s.ResultURL == other.ResultURL &&
		bytes.Equal(s.Data, other.Data)
}

func (t *Task) Snapshot() taskSnapshot {
	return taskSnapshot{
		Status:     t.Status,
		Progress:   t.Progress,
		StartTime:  t.StartTime,
		FinishTime: t.FinishTime,
		FailReason: t.FailReason,
		ResultURL:  t.PrivateData.ResultURL,
		Data:       t.Data,
	}
}

func (Task *Task) Update() error {
	if Task == nil || Task.ID <= 0 {
		return errors.New("persisted task id is required")
	}
	query := DB.Model(Task)
	if isTaskTerminal(Task.Status) {
		query = query.Where("NOT EXISTS (?)", DB.Model(&TaskAccounting{}).Select("1").Where("task_row_id = ?", Task.ID))
		query = query.Where("NOT EXISTS (?)", DB.Model(&TaskSubmission{}).Select("1").Where("task_row_id = ? AND state = ?", Task.ID, TaskSubmissionStateActive))
	} else {
		query = query.Where("NOT EXISTS (?)", DB.Model(&TaskAccounting{}).Select("1").Where("task_row_id = ? AND decision_id <> ?", Task.ID, ""))
	}
	result := query.Select("*").Updates(Task)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrTaskAccountingConflict
	}
	return nil
}

// UpdateBillingSettlement 持久化异步差额结算后的额度与计费快照。
func (t *Task) UpdateBillingSettlement() error {
	if t == nil || t.ID <= 0 {
		return nil
	}
	return DB.Model(&Task{}).
		Where("id = ?", t.ID).
		Updates(map[string]any{
			"quota":        t.Quota,
			"private_data": t.PrivateData,
		}).Error
}

// UpdateWithStatus performs a conditional UPDATE guarded by fromStatus (CAS).
// Returns (true, nil) if this caller won the update, (false, nil) if
// another process already moved the task out of fromStatus.
//
// Uses Model().Select("*").Updates() instead of Save() because GORM's Save
// falls back to INSERT ON CONFLICT when the WHERE-guarded UPDATE matches
// zero rows, which silently bypasses the CAS guard.
func (t *Task) UpdateWithStatus(fromStatus TaskStatus) (bool, error) {
	if t == nil || t.ID <= 0 {
		return false, errors.New("persisted task id is required")
	}
	query := DB.Model(t).Where("status = ?", fromStatus)
	if isTaskTerminal(t.Status) {
		query = query.Where("NOT EXISTS (?)", DB.Model(&TaskAccounting{}).Select("1").Where("task_row_id = ?", t.ID))
		query = query.Where("NOT EXISTS (?)", DB.Model(&TaskSubmission{}).Select("1").Where("task_row_id = ? AND state = ?", t.ID, TaskSubmissionStateActive))
	} else {
		query = query.Where("NOT EXISTS (?)", DB.Model(&TaskAccounting{}).Select("1").Where("task_row_id = ? AND decision_id <> ?", t.ID, ""))
	}
	result := query.Select("*").Updates(t)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// TaskBulkUpdate performs an unconditional bulk UPDATE by upstream task_id strings.
// Same caveats as TaskBulkUpdateByID — no CAS guard.
func TaskBulkUpdate(taskIds []string, params map[string]any) error {
	if len(taskIds) == 0 {
		return nil
	}
	return DB.Model(&Task{}).
		Where("task_id in (?)", taskIds).
		Updates(params).Error
}

// TaskBulkUpdateByID performs an unconditional bulk UPDATE by primary key IDs.
// WARNING: This function has NO CAS (Compare-And-Swap) guard — it will overwrite
// any concurrent status changes. DO NOT use in billing/quota lifecycle flows
// (e.g., timeout, success, failure transitions that trigger refunds or settlements).
// For status transitions that involve billing, use Task.UpdateWithStatus() instead.
func TaskBulkUpdateByID(ids []int64, params map[string]any) error {
	if len(ids) == 0 {
		return nil
	}
	return DB.Model(&Task{}).
		Where("id in (?)", ids).
		Updates(params).Error
}

type TaskQuotaUsage struct {
	Mode  string  `json:"mode"`
	Count float64 `json:"count"`
}

// TaskCountAllTasks returns total tasks that match the given query params (admin usage)
func TaskCountAllTasks(queryParams SyncTaskQueryParams) int64 {
	var total int64
	query := DB.Model(&Task{}).Where("platform <> ?", constant.TaskPlatformMidjourney)
	if queryParams.ChannelID != "" {
		query = query.Where("channel_id = ?", queryParams.ChannelID)
	}
	if queryParams.Platform != "" {
		query = query.Where("platform = ?", queryParams.Platform)
	}
	if queryParams.UserID != "" {
		query = query.Where("user_id = ?", queryParams.UserID)
	}
	if len(queryParams.UserIDs) != 0 {
		query = query.Where("user_id in (?)", queryParams.UserIDs)
	}
	if queryParams.TaskID != "" {
		query = query.Where("task_id = ?", queryParams.TaskID)
	}
	if queryParams.Action != "" {
		query = query.Where("action = ?", queryParams.Action)
	}
	if queryParams.Status != "" {
		query = query.Where("status = ?", queryParams.Status)
	}
	if queryParams.StartTimestamp != 0 {
		query = query.Where("submit_time >= ?", queryParams.StartTimestamp)
	}
	if queryParams.EndTimestamp != 0 {
		query = query.Where("submit_time <= ?", queryParams.EndTimestamp)
	}
	_ = query.Count(&total).Error
	return total
}

// TaskCountAllUserTask returns total tasks for given user
func TaskCountAllUserTask(userId int, queryParams SyncTaskQueryParams) int64 {
	var total int64
	query := DB.Model(&Task{}).Where("user_id = ?", userId).Where("platform <> ?", constant.TaskPlatformMidjourney)
	if queryParams.TaskID != "" {
		query = query.Where("task_id = ?", queryParams.TaskID)
	}
	if queryParams.Action != "" {
		query = query.Where("action = ?", queryParams.Action)
	}
	if queryParams.Status != "" {
		query = query.Where("status = ?", queryParams.Status)
	}
	if queryParams.Platform != "" {
		query = query.Where("platform = ?", queryParams.Platform)
	}
	if queryParams.StartTimestamp != 0 {
		query = query.Where("submit_time >= ?", queryParams.StartTimestamp)
	}
	if queryParams.EndTimestamp != 0 {
		query = query.Where("submit_time <= ?", queryParams.EndTimestamp)
	}
	_ = query.Count(&total).Error
	return total
}
func (t *Task) ToOpenAIVideo() *dto.OpenAIVideo {
	openAIVideo := dto.NewOpenAIVideo()
	openAIVideo.ID = t.TaskID
	openAIVideo.RemixedFromVideoID = t.PrivateData.PublicParentTaskID
	openAIVideo.Status = t.Status.ToVideoStatus()
	openAIVideo.Model = t.Properties.OriginModelName
	openAIVideo.SetProgressStr(t.Progress)
	openAIVideo.CreatedAt = t.CreatedAt
	openAIVideo.CompletedAt = t.UpdatedAt
	openAIVideo.SetMetadata("url", t.GetResultURL())
	return openAIVideo
}
