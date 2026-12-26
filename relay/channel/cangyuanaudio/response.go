package cangyuanaudio

import (
	"context"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
)

type metadata struct {
	Language string   `json:"language,omitempty"`
	Duration *float64 `json:"duration,omitempty"`
}

type timing struct {
	Segments []segment `json:"segments,omitempty"`
	Words    []word    `json:"words,omitempty"`
}

type word struct {
	Word  string  `json:"word"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

type segment struct {
	ID               *int     `json:"id,omitempty"`
	Seek             *int     `json:"seek,omitempty"`
	Start            float64  `json:"start"`
	End              float64  `json:"end"`
	Text             string   `json:"text"`
	Tokens           []int    `json:"tokens,omitempty"`
	Temperature      *float64 `json:"temperature,omitempty"`
	AvgLogprob       *float64 `json:"avg_logprob,omitempty"`
	CompressionRatio *float64 `json:"compression_ratio,omitempty"`
	NoSpeechProb     *float64 `json:"no_speech_prob,omitempty"`
	Words            []word   `json:"words,omitempty"`
}

type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

type publicError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type publicTask struct {
	ID       string       `json:"id"`
	Object   string       `json:"object"`
	Type     string       `json:"type"`
	Status   string       `json:"status"`
	Error    *publicError `json:"error,omitempty"`
	Data     []item       `json:"data,omitempty"`
	Metadata *metadata    `json:"metadata,omitempty"`
}

func jsonResponse(code int, value any) (Response, error) {
	body, err := common.Marshal(value)
	if err != nil {
		return Response{}, ErrArtifact
	}
	return response(code, "application/json", body), nil
}

func response(code int, contentType string, body []byte) Response {
	headers := http.Header{}
	headers.Set("Content-Type", contentType)
	headers.Set("Cache-Control", "no-store")
	return Response{StatusCode: code, Header: headers, Body: body}
}

// Render prepares a response for the owner of localID. A pending synchronous
// call returns ErrUncertain until its wait budget expires. The caller must
// commit the corresponding terminal decision before publishing any result.
func (c *Client) Render(ctx context.Context, s Snapshot, localID string, waitExpired bool) (Response, error) {
	if !taskID.MatchString(localID) || localID == s.ProviderID {
		return Response{}, ErrRequest
	}
	task := publicTask{ID: localID, Object: "audio.task", Type: s.delivery.Type, Status: s.Status}
	switch s.Status {
	case "queued", "in_progress":
		if s.delivery.Async {
			return jsonResponse(http.StatusOK, task)
		}
		if !waitExpired {
			return Response{}, ErrUncertain
		}
		result, err := jsonResponse(http.StatusGatewayTimeout, task)
		if err != nil {
			return Response{}, err
		}
		result.Header.Set("X-Cangyuan-Task-Id", localID)
		seconds := max(5, int(s.RetryAfter/time.Second))
		result.Header.Set("Retry-After", strconv.Itoa(seconds))
		return result, nil
	case "failed":
		task.Error = &publicError{Code: "audio_task_failed", Message: "Audio task failed."}
		if !s.delivery.Async {
			return jsonResponse(http.StatusBadGateway, map[string]any{"error": task.Error})
		}
		return jsonResponse(http.StatusOK, task)
	case "completed":
		switch s.delivery.Type {
		case "transcription":
			return renderTranscription(s, task)
		case "speech":
			return c.renderSpeech(ctx, s, task)
		}
	}
	return Response{}, ErrUncertain
}

func (c *Client) renderSpeech(ctx context.Context, s Snapshot, task publicTask) (Response, error) {
	if len(s.data) != 1 || (s.data[0].Kind != "" && s.data[0].Kind != "audio") {
		return Response{}, ErrArtifact
	}
	data, err := c.fetch(ctx, s.data[0].URL, s.delivery.Format)
	if err != nil {
		return Response{}, err
	}
	contentType := speechMIME[s.delivery.Format]
	if !s.delivery.Async {
		return response(http.StatusOK, contentType, data), nil
	}
	// Return the verified bytes without publishing a signed provider URL.
	task.Data = []item{{Kind: "audio", URL: "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(data)}}
	return jsonResponse(http.StatusOK, task)
}

func renderTranscription(s Snapshot, task publicTask) (Response, error) {
	var text strings.Builder
	var details timing
	for _, part := range s.data {
		if part.Kind != "text" || part.URL != "" {
			return Response{}, ErrArtifact
		}
		text.WriteString(part.Text)
		if part.Metadata != nil {
			details.Segments = append(details.Segments, part.Metadata.Segments...)
			details.Words = append(details.Words, part.Metadata.Words...)
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return Response{}, ErrArtifact
	}
	if s.delivery.Async {
		task.Data, task.Metadata = s.data, &s.metadata
		return jsonResponse(http.StatusOK, task)
	}
	switch s.delivery.Format {
	case "text":
		return response(http.StatusOK, "text/plain; charset=utf-8", []byte(text.String())), nil
	case "json":
		return jsonResponse(http.StatusOK, map[string]string{"text": text.String()})
	case "verbose_json":
		return jsonResponse(http.StatusOK, struct {
			Task string `json:"task"`
			Text string `json:"text"`
			metadata
			timing
		}{"transcribe", text.String(), s.metadata, details})
	}
	return Response{}, ErrArtifact
}
