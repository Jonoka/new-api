package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
)

var videoProviderID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,190}$`)

type CangyuanRoute struct {
	base, key, proxy string
}

func NewCangyuanRoute(base, key, proxy string) *CangyuanRoute {
	return videoRoute(base, key, proxy, false)
}

func videoRoute(base, key, proxy string, native bool) *CangyuanRoute {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (native || net.ParseIP(u.Hostname()).IsLoopback()))) ||
		strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\r\n") {
		return nil
	}
	return &CangyuanRoute{strings.TrimRight(base, "/"), key, proxy}
}

func (r *CangyuanRoute) Fingerprint() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(r.base+"\x00"+r.key+"\x00"+r.proxy)))
}

type videoReceipt struct {
	ID       string
	Status   string
	VideoURL string
	Usage    map[string]any
	Rejected bool
}

// Provider error envelopes can contain numeric statuses or object-shaped data.
// Neither optional field may suppress a valid receipt or authorize a refund.
func parseVideoReceipt(raw []byte) videoReceipt {
	var fields map[string]any
	if common.Unmarshal(raw, &fields) != nil {
		return videoReceipt{}
	}
	var v videoReceipt
	for _, field := range []string{"id", "task_id"} {
		value, exists := fields[field]
		if !exists || value == nil || value == "" {
			continue
		}
		id, ok := value.(string)
		if !ok || !videoProviderID.MatchString(id) || (v.ID != "" && v.ID != id) {
			return videoReceipt{}
		}
		v.ID = id
	}
	v.Status, _ = fields["status"].(string)
	v.VideoURL, _ = fields["video_url"].(string)
	v.Usage, _ = fields["usage"].(map[string]any)
	if data, ok := fields["data"].([]any); ok && len(data) > 0 && v.VideoURL == "" {
		first, _ := data[0].(map[string]any)
		v.VideoURL, _ = first["url"].(string)
	}
	v.Rejected = v.Status == "failed"
	switch detail := fields["error"].(type) {
	case string:
		v.Rejected = v.Rejected || strings.TrimSpace(detail) != ""
	case map[string]any:
		v.Rejected = v.Rejected || len(detail) > 0
	}
	return v
}

func (r *CangyuanRoute) exchange(ctx context.Context, id string, body []byte, requestPath string) (videoReceipt, int, int) {
	method, endpoint := http.MethodPost, r.base+"/v1/videos"
	if id != "" {
		if strings.HasPrefix(requestPath, "/v1/video/generations") {
			endpoint = r.base + "/v1/video/generations"
		}
		method, endpoint = http.MethodGet, endpoint+"/"+url.PathEscape(id)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return videoReceipt{}, 0, 0
	}
	req.Header.Set("Authorization", "Bearer "+r.key)
	req.Header.Set("Content-Type", "application/json")
	// No replayable request body, client idempotency header or redirects.
	req.GetBody = nil
	base, err := GetHttpClientWithProxy(r.proxy)
	if err != nil || base == nil {
		return videoReceipt{}, 0, 0
	}
	client := &http.Client{Transport: base.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if method == http.MethodPost && CheckVideoDispatch(ctx) != nil {
		return videoReceipt{}, 0, 0
	}
	resp, err := client.Do(req)
	if err != nil {
		return videoReceipt{}, 0, 0
	}
	defer resp.Body.Close()
	retryHeader := resp.Header.Get("Retry-After")
	retryAfter, parseErr := strconv.Atoi(retryHeader)
	if parseErr != nil && retryHeader != "" {
		if until, err := http.ParseTime(retryHeader); err == nil {
			retryAfter = int(time.Until(until).Seconds()) + 1
		}
	}
	const maxResponse = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return videoReceipt{}, 0, retryAfter
	}
	return parseVideoReceipt(raw), resp.StatusCode, retryAfter
}

// VideoAcknowledgement classifies non-success responses before a retry can
// switch adapters. Only a definite refusal without a receipt allows retry.
func VideoAcknowledgement(raw []byte, code int) (string, bool) {
	v := parseVideoReceipt(raw)
	return v.ID, v.refused(code)
}

func (v videoReceipt) refused(code int) bool {
	if v.ID != "" || !v.Rejected {
		return false
	}
	switch code {
	case 400, 401, 403, 422, 429:
		return true
	}
	return false
}

func videoRef(routeHash, id string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(routeHash+"\x00"+id)))
}

// Fingerprint the selected ordinary route for future polling and remix.
func NativeVideoRoute(info *relaycommon.RelayInfo) *CangyuanRoute {
	return &CangyuanRoute{strings.TrimRight(info.ChannelBaseUrl, "/"), info.ApiKey, info.ChannelSetting.Proxy}
}

func (r *CangyuanRoute) NewDispatch(keyHash string, raw []byte, providerID string) *model.MediaDispatch {
	if keyHash == "" {
		keyHash = fmt.Sprintf("%x", sha256.Sum256([]byte(common.GetUUID())))
	}
	row := &model.MediaDispatch{KeyHash: keyHash, BodyHash: fmt.Sprintf("%x", sha256.Sum256(raw)), RouteHash: r.Fingerprint()}
	if providerID != "" {
		row.ProviderID = providerID
		row.ProviderRef = common.GetPointer(videoRef(row.RouteHash, providerID))
		row.NextPoll = time.Now().Unix()
	}
	return row
}

func resolveVideo(row *model.MediaDispatch, id string, operator int) error {
	if id != "" && !videoProviderID.MatchString(id) {
		return model.ErrTaskAccountingConflict
	}
	return model.ResolveMediaDispatch(row, id, videoRef(row.RouteHash, id), operator)
}

// A process exit on either side of the POST leaves a visible unresolved row.
// No recovery path can invoke this method.
func (r *CangyuanRoute) Submit(task *model.Task, body []byte, info *relaycommon.RelayInfo) {
	if task.Dispatch == nil {
		return
	}
	ctx, cancel := VideoDispatchContext(context.Background(), task, info)
	defer cancel()
	v, code, _ := r.exchange(ctx, "", body, "")
	id := v.ID
	if id == "" && !v.refused(code) {
		return
	}
	if err := resolveVideo(task.Dispatch, id, 0); err != nil {
		common.SysError(fmt.Sprintf("video receipt needs reconciliation for row %d", task.ID))
		return
	}
	if id == "" {
		_, _ = RefundTaskQuota(context.Background(), task, task.Status, "Video submission rejected")
	}
}

func ReconcileVideo(rowID int64, localID, providerID string, rejected bool, operator int) error {
	return reconcileMedia(constant.TaskPlatformCangyuanVideo, rowID, localID, providerID, rejected, operator)
}

func reconcileMedia(platform constant.TaskPlatform, rowID int64, localID, providerID string, rejected bool, operator int) error {
	if operator <= 0 || rowID <= 0 || rejected != (providerID == "") {
		return model.ErrTaskAccountingConflict
	}
	task, err := model.GetTaskByRowID(rowID)
	if err != nil || task.TaskID != localID || task.Platform != platform || task.Status != model.TaskStatusQueued {
		return model.ErrTaskAccountingConflict
	}
	var row model.MediaDispatch
	if err := model.DB.Where("task_row_id = ?", rowID).Take(&row).Error; err != nil || row.CreatedAt > time.Now().Unix()-120 {
		return model.ErrTaskAccountingConflict
	}
	return resolveVideo(&row, providerID, operator)
}

// The root endpoint requires the same internal, public and provider identity.
// The decision transaction records the operator and serializes against polling.
func ConfirmVideoOutcome(rowID int64, localID, providerID, resultURL string, failed bool, operator int) error {
	return confirmMediaOutcome(constant.TaskPlatformCangyuanVideo, rowID, localID, providerID, resultURL, failed, operator)
}

func confirmMediaOutcome(platform constant.TaskPlatform, rowID int64, localID, providerID, resultURL string, failed bool, operator int) error {
	if operator <= 0 || !videoProviderID.MatchString(providerID) || failed != (resultURL == "") {
		return model.ErrTaskAccountingConflict
	}
	task, err := model.GetTaskByRowID(rowID)
	if err != nil || task.TaskID != localID || task.Platform != platform {
		return model.ErrTaskAccountingConflict
	}
	decision := model.TaskTerminalDecision{
		TaskRowID: rowID, ExpectedStatus: task.Status, Progress: "100%", StartTime: task.StartTime, FinishTime: time.Now().Unix(),
		MediaOperator: operator, MediaProviderID: providerID, MediaLocalID: localID, MediaPlatform: platform,
		Status: model.TaskStatusFailure, Reason: "Operator verified video failure",
	}
	if platform == constant.TaskPlatformCangyuanAudio {
		decision.Reason = "Operator verified unbilled audio failure"
		decision.FailReason = "Audio task failed"
	}
	if !failed {
		u, err := url.Parse(resultURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return model.ErrTaskAccountingConflict
		}
		decision.Status, decision.FinalQuota, decision.ResultURL = model.TaskStatusSuccess, task.Quota, resultURL
		decision.Reason = "Operator verified video delivery"
	}
	ctx := context.Background()
	accepted, err := model.AcceptTaskTerminalDecision(ctx, decision)
	if err != nil || accepted.Accounting.DecisionID == "" {
		return model.ErrTaskAccountingConflict
	}
	if _, err := model.ApplyTaskAccountingDecision(ctx, rowID); err != nil {
		return err
	}
	if err := model.ReconcileTaskAccountingCache(ctx, rowID); err != nil {
		return err
	}
	return model.DeliverPendingTaskAccountingLogs(ctx, 100)
}

// ResolveNativeRemix authorizes a new charge against the original concrete
// group. Historical single-key tasks may predate route fingerprints.
func ResolveNativeRemix(c *gin.Context, task *model.Task, ch *model.Channel, publicModel string) (string, int, error) {
	denied := errors.New("original video route unavailable")
	if !task.HasNativeVideoMetadata() || task.UserId != c.GetInt("id") || task.ChannelId != ch.Id || task.Status != model.TaskStatusSuccess ||
		(ch.Type != constant.ChannelTypeSora && ch.Type != constant.ChannelTypeOpenAI) || ch.Status != common.ChannelStatusEnabled {
		return "", 0, denied
	}
	if pinned := c.GetString("specific_channel_id"); pinned != "" && pinned != strconv.Itoa(ch.Id) {
		return "", 0, denied
	}
	if task.PrivateData.TokenId > 0 && task.PrivateData.TokenId != c.GetInt("token_id") {
		return "", 0, denied
	}
	if task.Group == "" && !task.IsNativeVideoDispatch() {
		task.Group = common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	}
	if task.Group == "auto" || strings.Contains(task.Group, ",") || !videoScopeAllowed(c, task.Group, publicModel) ||
		!model.IsChannelEnabledForGroupModel(task.Group, publicModel, ch.Id) {
		return "", 0, denied
	}
	var settings dto.ChannelSettings
	var other dto.ChannelOtherSettings
	if (ch.Setting != nil && *ch.Setting != "" && common.UnmarshalJsonStr(*ch.Setting, &settings) != nil) ||
		(ch.OtherSettings != "" && common.UnmarshalJsonStr(ch.OtherSettings, &other) != nil) ||
		other.CangyuanAudioEnabled || (ch.Type == constant.ChannelTypeSora && other.CangyuanVideoEnabled) {
		return "", 0, denied
	}
	providerID, hash := task.GetUpstreamTaskID(), task.PrivateData.NativeRouteHash
	if task.IsNativeVideoDispatch() {
		var row model.MediaDispatch
		if task.PrivateData.TokenId <= 0 || task.PrivateData.TaskProtocol != NativeVideoProtocol(ch.Type) ||
			model.DB.Where("task_row_id = ?", task.ID).First(&row).Error != nil || row.Rejected || row.RouteHash == "" {
			return "", 0, denied
		}
		providerID, hash = row.ProviderID, row.RouteHash
	} else if task.Platform != "" && task.Platform != constant.TaskPlatform(strconv.Itoa(ch.Type)) {
		return "", 0, denied
	}
	if !videoProviderID.MatchString(providerID) {
		return "", 0, denied
	}
	if hash == "" {
		key := task.PrivateData.Key
		if key == "" && !ch.ChannelInfo.IsMultiKey {
			key = ch.Key
		}
		route := videoRoute(ch.GetBaseURL(), key, settings.Proxy, true)
		if route == nil {
			return "", 0, denied
		}
		hash = route.Fingerprint()
	}
	_, index := matchingVideoRoute(ch, settings.Proxy, hash, true)
	if index < 0 {
		return "", 0, denied
	}
	return providerID, index, nil
}

func CanReadVideo(c *gin.Context, task *model.Task) bool {
	if task == nil || task.UserId != c.GetInt("id") || task.PrivateData.TokenId <= 0 || task.PrivateData.TokenId != c.GetInt("token_id") {
		return false
	}
	return videoScopeAllowed(c, task.Group, task.Properties.OriginModelName)
}

func videoScopeAllowed(c *gin.Context, actualGroup, publicModel string) bool {
	if common.GetContextKeyBool(c, constant.ContextKeyTokenModelLimitEnabled) {
		limits, _ := common.GetContextKeyType[map[string]bool](c, constant.ContextKeyTokenModelLimit)
		if !limits[ratio_setting.FormatMatchingModelName(publicModel)] {
			return false
		}
	}
	group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	userGroup := common.GetContextKeyString(c, constant.ContextKeyUserGroup)
	if CheckTokenGroupRatioLimit(c, userGroup, actualGroup) != nil {
		return false
	}
	groups := strings.Split(group, ",")
	if group == "auto" {
		groups = GetUserAutoGroup(userGroup)
	}
	for _, allowed := range groups {
		if strings.TrimSpace(allowed) == actualGroup && actualGroup != "" {
			return true
		}
	}
	return false
}

func CangyuanVideoResponse(task *model.Task) []byte {
	progress, _ := strconv.Atoi(strings.TrimSuffix(task.Progress, "%"))
	out := map[string]any{
		"id": task.TaskID, "task_id": task.TaskID, "object": "video", "model": task.Properties.OriginModelName,
		"status": task.Status.ToVideoStatus(), "progress": progress, "created_at": task.SubmitTime,
	}
	if parent := task.PrivateData.PublicParentTaskID; parent != "" && task.IsNativeVideoDispatch() {
		out["remixed_from_video_id"] = parent
	}
	if task.Status == model.TaskStatusSuccess {
		link := task.PrivateData.ResultURL
		out["video_url"] = link
		out["data"] = []map[string]string{{"url": link, "kind": "video"}}
		out["completed_at"] = task.FinishTime
		if data := parseVideoReceipt(task.Data); len(data.Usage) > 0 {
			out["usage"] = data.Usage
		}
	}
	if task.Status == model.TaskStatusFailure {
		out["error"] = map[string]string{"code": "video_failed", "message": "Video generation failed"}
	}
	b, _ := common.Marshal(out)
	return b
}
