package cangyuanaudio

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMuseRejectInvalidInput(t *testing.T) {
	defaults, err := Parse(speech(`{"model":"muse-tts","input":"x"}`), "muse-tts", "muse-tts")
	require.NoError(t, err)
	require.Equal(t, "mp3", defaults.Format)
	require.JSONEq(t, `{"model":"muse-tts","input":"x","async":true}`, string(defaults.body))
	for _, raw := range []string{
		`{"model":"muse-tts","input":"x","speed":1}`,
		`{"model":"muse-tts","input":"x","async":"false"}`,
		`{"model":"muse-tts","input":"x","async":null}`,
		`{"model":"muse-tts","input":"x","response_format":"json"}`,
		`{"model":"muse-tts","input":" "}`,
		`{"model":"different","input":"x"}`,
		`{"model":"muse-tts","input":"x","url":"https://files.example"}`,
	} {
		_, err := Parse(speech(raw), "muse-tts", "muse-tts")
		require.ErrorIs(t, err, ErrRequest)
	}
	req := speech(`{"model":"muse-tts","input":"x"}`)
	_, err = Parse(req, "muse-tts", "muse-asr")
	require.ErrorIs(t, err, ErrRequest)
	for _, fields := range []map[string]string{
		{"model": "alias", "temperature": "NaN"},
		{"model": "alias", "temperature": "1.01"},
		{"model": "alias", "response_format": "wav"},
		{"model": "alias", "async": "1"},
		{"model": "alias", "file_url": "https://files.example"},
	} {
		_, err := Parse(transcription(t, fields, silence()), "alias", "muse-asr")
		require.ErrorIs(t, err, ErrRequest)
	}
	fields := map[string]string{"model": "alias"}
	for _, files := range [][][]byte{nil, {silence(), silence()}, {[]byte("invalid")}, {silence()[:100]}} {
		_, err := Parse(transcription(t, fields, files...), "alias", "muse-asr")
		require.ErrorIs(t, err, ErrRequest)
	}
	order, err := Parse(transcription(t, fields, silence()), "alias", "muse-asr")
	require.NoError(t, err)
	require.Equal(t, "json", order.Format)
	require.Contains(t, string(order.body), "muse-asr")
	require.NotContains(t, string(order.body), "alias")
}

func TestMuseFailureAndAmbiguity(t *testing.T) {
	const failed = `{"id":"remote","object":"audio.task","type":"speech","status":"failed","error":{"code":"internal","message":"private diagnostic"}}`
	for _, test := range []struct {
		code             int
		header, body, id string
		want             error
	}{
		{504, "remote", "gateway timeout", "remote", nil},
		{504, "remote", `{"id":"remote"}`, "remote", nil},
		{504, "remote", `{"object":"video.task"}`, "", ErrUncertain},
		{504, "remote", `{"id":"other"}`, "", ErrUncertain},
		{504, "", `{"id":"remote","object":"video.task","type":"video"}`, "", ErrUncertain},
		{400, "", `{"error":{"message":"private diagnostic"}}`, "", ErrRejected},
		{400, "", `{"error":"private diagnostic"}`, "", ErrUncertain},
		{200, "", `{"object":"audio.task","type":"speech","id":"remote","status":"completed","data":{"text":"wrong"}}`, "remote", ErrArtifact},
		{504, "", "gateway timeout", "", ErrUncertain},
		{504, "", `{"id":"remote","object":"audio.task","type":"speech","status":"queued"}`, "remote", nil},
		{200, "", `{"object":"audio.task","type":"speech","id":"../unsafe","status":"queued"}`, "", ErrUncertain},
		{200, "", `{"object":"video.task","type":"speech","id":"remote","status":"queued"}`, "", ErrUncertain},
		{200, "", `{"object":"audio.task","type":"transcription","id":"remote","status":"queued"}`, "", ErrUncertain},
		{200, "", `{"object":"audio.task","type":"speech","id":"remote","status":"completed","data":[]}`, "remote", ErrArtifact},
		{200, "", `{"object":"audio.task","type":"speech","id":"remote","status":"unknown"}`, "remote", ErrUncertain},
		{429, "", `{"error":{"message":"private diagnostic"}}`, "", ErrRejected},
		{429, "", `{}`, "", ErrUncertain},
		{429, "", `{"task_id":"remote","error":{"message":"ambiguous"}}`, "", ErrUncertain},
		{200, "", `{"id":"remote","task_id":"unknown","object":"audio.task","type":"speech","status":"failed"}`, "", ErrUncertain},
		{200, "", strings.Repeat(" ", maxReceipt+1), "", ErrUncertain},
	} {
		resp := &http.Response{Header: http.Header{}, StatusCode: test.code, Body: io.NopCloser(strings.NewReader(test.body))}
		if test.header != "" {
			resp.Header.Set("X-Cangyuan-Task-Id", test.header)
		}
		s, err := decode(resp, Delivery{Type: "speech", Format: "wav"}, "")
		require.ErrorIs(t, err, test.want)
		require.Equal(t, test.id, s.ProviderID)
		if test.want == nil {
			require.Equal(t, "in_progress", s.Status)
		}
	}
	client := syntheticClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/audio/tasks/limited" {
			w.Header().Set("Retry-After", "45")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"message":"limited"}}`)
			return
		}
		io.WriteString(w, failed)
	})
	ctx := t.Context()
	for _, async := range []bool{false, true} {
		delivery := Delivery{Type: "speech", Format: "mp3", Async: async}
		limited, pollErr := client.Poll(ctx, delivery, "limited")
		require.ErrorIs(t, pollErr, ErrUncertain)
		require.EqualValues(t, 45, limited.RetryAfter.Seconds())
		_, err := client.Poll(ctx, delivery, "../unsafe")
		require.ErrorIs(t, err, ErrRequest)
		_, err = client.Poll(ctx, delivery, "other")
		require.ErrorIs(t, err, ErrUncertain)
		s, err := client.Poll(ctx, delivery, "remote")
		require.NoError(t, err)
		_, err = client.Render(ctx, s, "remote", false)
		require.ErrorIs(t, err, ErrRequest)
		resp, err := client.Render(ctx, s, "task_owner", false)
		require.NoError(t, err)
		require.NotContains(t, string(resp.Body), "private diagnostic")
		require.NotContains(t, string(resp.Body), "remote")
		require.Contains(t, string(resp.Body), "audio_task_failed")
		if async {
			require.Equal(t, 200, resp.StatusCode)
			require.Contains(t, string(resp.Body), `"status":"failed"`)
		} else {
			require.Equal(t, 502, resp.StatusCode)
		}
	}
}

func TestMuseResultBoundary(t *testing.T) {
	for _, address := range []string{"127.0.0.1:443", "169.254.169.254:443", "10.1.0.1:443", "[::1]:443", "[::ffff:127.0.0.1]:443", "8.8.8.8:80"} {
		require.ErrorIs(t, publicAddress("tcp", address, nil), ErrArtifact)
	}
	for _, origin := range []string{"http://api.example", "https://user@api.example", "https://api.example/v1", "https://api.example?override"} {
		_, err := NewClient(origin, t.Name(), nil)
		require.ErrorIs(t, err, ErrRequest)
	}
	var unexpected atomic.Int32
	client := syntheticClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "audio/wav")
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "https://files.example/unexpected", 302)
		case "/mime":
			w.Header().Set("Content-Type", "text/html")
			w.Write(silence())
		case "/fake":
			w.Write([]byte("RIFF invalid"))
		case "/large":
			w.Header().Set("Content-Length", strconv.Itoa(maxAudio+1))
			w.WriteHeader(200)
		default:
			unexpected.Add(1)
		}
	})
	for _, raw := range []string{
		"http://files.example/unexpected", "https://files.example:8080/unexpected",
		"https://user@files.example/unexpected", "https://other.example/unexpected",
		"https://files.example.evil.example/unexpected", "https://127.0.0.1/unexpected",
		"https://files.example/redirect", "https://files.example/mime",
		"https://files.example/fake", "https://files.example/large",
	} {
		_, err := client.fetch(t.Context(), raw, "wav")
		require.ErrorIs(t, err, ErrArtifact)
	}
	require.Zero(t, unexpected.Load())
	require.True(t, audioMatches(silence()[44:], "pcm"))
	require.False(t, audioMatches(silence(), "pcm"))
	require.False(t, audioMatches([]byte("access denied!"), "pcm"))
	_, ok := readBounded(bytes.NewReader(silence()), 8)
	require.False(t, ok)
	for _, format := range []string{"wav", "mp3", "opus", "pcm"} {
		require.False(t, audioMatches([]byte("<html>error!</html> "), format))
	}
}
