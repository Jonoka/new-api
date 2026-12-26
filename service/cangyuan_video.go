package service

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	"github.com/QuantumNous/new-api/model"
)

var videoProviderID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,190}$`)

type CangyuanRoute struct {
	base, key, proxy string
}

func NewCangyuanRoute(base, key, proxy string) *CangyuanRoute {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) ||
		strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\r\n") {
		return nil
	}
	return &CangyuanRoute{strings.TrimRight(base, "/"), key, proxy}
}

func (r *CangyuanRoute) Fingerprint() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(r.base+"\x00"+r.key+"\x00"+r.proxy)))
}

type videoReceipt struct {
	ID       string `json:"id"`
	TaskID   string `json:"task_id"`
	Status   string `json:"status"`
	VideoURL string `json:"video_url"`
	Data     []struct {
		URL string `json:"url"`
	} `json:"data"`
	Usage map[string]any `json:"usage"`
}

func (v videoReceipt) providerID() string {
	if v.ID != "" {
		return v.ID
	}
	return v.TaskID
}

func (v videoReceipt) matches(id string) bool {
	return id != "" && (v.ID == "" || v.ID == id) && (v.TaskID == "" || v.TaskID == id)
}

func (r *CangyuanRoute) exchange(id string, body []byte) (videoReceipt, int, int) {
	// A client disconnect must not discard an acceptance receipt.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	method, endpoint := http.MethodPost, r.base+"/v1/videos"
	if id != "" {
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
	var receipt videoReceipt
	const maxResponse = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return videoReceipt{}, 0, retryAfter
	}
	if id == "" {
		// A nonstandard error envelope may carry a valid task ID alongside
		// differently typed result fields. Preserve that ID even on a 504.
		var ack struct {
			ID     string `json:"id"`
			TaskID string `json:"task_id"`
			Error  any    `json:"error"`
			Status string `json:"status"`
		}
		if common.Unmarshal(raw, &ack) != nil {
			return videoReceipt{}, 0, retryAfter
		}
		if ack.ID == "" && ack.TaskID == "" && ack.Error == nil && ack.Status != "failed" {
			return videoReceipt{}, 0, retryAfter
		}
		receipt.ID, receipt.TaskID = ack.ID, ack.TaskID
	} else if common.Unmarshal(raw, &receipt) != nil {
		return videoReceipt{}, 0, retryAfter
	}
	return receipt, resp.StatusCode, retryAfter
}

func resolveVideo(row *model.MediaDispatch, id string, operator int) error {
	if id != "" && !videoProviderID.MatchString(id) {
		return model.ErrTaskAccountingConflict
	}
	ref := fmt.Sprintf("%x", sha256.Sum256([]byte(row.RouteHash+"\x00"+id)))
	return model.ResolveMediaDispatch(row, id, ref, operator)
}

// A process exit on either side of the POST leaves a visible unresolved row.
// No recovery path can invoke this method.
func (r *CangyuanRoute) Submit(task *model.Task, body []byte) {
	// Never start a stale send after the operator reconciliation window opens.
	if task.Dispatch == nil || task.Dispatch.CreatedAt < time.Now().Unix()-60 {
		return
	}
	v, code, _ := r.exchange("", body)
	id := v.providerID()
	if id != "" && !v.matches(id) {
		return
	}
	if id == "" {
		switch code {
		case 400, 401, 403, 422, 429:
		default:
			return
		}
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
	if operator <= 0 || rowID <= 0 || rejected != (providerID == "") {
		return model.ErrTaskAccountingConflict
	}
	task, err := model.GetTaskByRowID(rowID)
	if err != nil || task.TaskID != localID || task.Platform != constant.TaskPlatformCangyuanVideo || task.Status != model.TaskStatusQueued {
		return model.ErrTaskAccountingConflict
	}
	var row model.MediaDispatch
	if err := model.DB.Where("task_row_id = ?", rowID).Take(&row).Error; err != nil || row.CreatedAt > time.Now().Unix()-120 {
		return model.ErrTaskAccountingConflict
	}
	return resolveVideo(&row, providerID, operator)
}

func CangyuanVideoResponse(task *model.Task) []byte {
	progress, _ := strconv.Atoi(strings.TrimSuffix(task.Progress, "%"))
	out := map[string]any{
		"id": task.TaskID, "task_id": task.TaskID, "object": "video", "model": task.Properties.OriginModelName,
		"status": task.Status.ToVideoStatus(), "progress": progress, "created_at": task.SubmitTime,
	}
	if task.Status == model.TaskStatusSuccess {
		link := task.PrivateData.ResultURL
		out["video_url"] = link
		out["data"] = []map[string]string{{"url": link, "kind": "video"}}
		out["completed_at"] = task.FinishTime
		var data videoReceipt
		if common.Unmarshal(task.Data, &data) == nil && len(data.Usage) > 0 {
			out["usage"] = data.Usage
		}
	}
	if task.Status == model.TaskStatusFailure {
		out["error"] = map[string]string{"code": "video_failed", "message": "Video generation failed"}
	}
	b, _ := common.Marshal(out)
	return b
}
