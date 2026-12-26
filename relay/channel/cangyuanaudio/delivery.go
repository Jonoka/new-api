package cangyuanaudio

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// VerifiedResult is the owner-facing representation, never the provider
// snapshot. A retry or restart can deliver it without another network request.
func (c *Client) VerifiedResult(ctx context.Context, snapshot Snapshot, localID string) ([]byte, error) {
	if snapshot.Status != "completed" {
		return nil, ErrArtifact
	}
	snapshot.delivery.Async = true
	result, err := c.Render(ctx, snapshot, localID, false)
	return result.Body, err
}

// LocalResponse handles the asynchronous task endpoint as well as the
// original client's preferred representation for synchronous POST replays.
func LocalResponse(delivery Delivery, localID, status string, body []byte, retryAfter int) (Response, error) {
	s := Snapshot{Status: status, delivery: delivery}
	if status != "completed" {
		s.RetryAfter = time.Duration(retryAfter) * time.Second
		return (&Client{}).Render(context.Background(), s, localID, true)
	}
	var task publicTask
	if common.Unmarshal(body, &task) != nil || task.ID != localID || task.Object != "audio.task" || task.Status != status || task.Type != delivery.Type || len(task.Data) == 0 {
		return Response{}, ErrArtifact
	}
	if delivery.Async {
		return response(http.StatusOK, "application/json", body), nil
	}
	if delivery.Type == "transcription" {
		s.data = task.Data
		if task.Metadata != nil {
			s.metadata = *task.Metadata
		}
		return renderTranscription(s, task)
	}
	mime := speechMIME[delivery.Format]
	encoded, ok := strings.CutPrefix(task.Data[0].URL, "data:"+mime+";base64,")
	if !ok || mime == "" {
		return Response{}, ErrArtifact
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) > maxAudio || !audioMatches(data, delivery.Format) {
		return Response{}, ErrArtifact
	}
	return response(http.StatusOK, mime, data), nil
}
