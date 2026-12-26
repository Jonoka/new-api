package cangyuanaudio

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Keep real TLS, method, headers, redirects and response parsing. Dial only
// the in-process server, independently of the requested test hostname.
func syntheticClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	client, err := NewClient("https://api.example", t.Name(), []string{"files.example"})
	require.NoError(t, err)
	transport := client.http.Transport.(*http.Transport)
	transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	transport.TLSClientConfig.ServerName = "example.com"
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	client.api = client.http
	t.Cleanup(client.Close)
	return client
}

func silence() []byte {
	data := make([]byte, 44+320)
	copy(data, "RIFF")
	binary.LittleEndian.PutUint32(data[4:], uint32(len(data)-8))
	copy(data[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(data[16:], 16)
	binary.LittleEndian.PutUint16(data[20:], 1)
	binary.LittleEndian.PutUint16(data[22:], 1)
	binary.LittleEndian.PutUint32(data[24:], 16000)
	binary.LittleEndian.PutUint32(data[28:], 32000)
	binary.LittleEndian.PutUint16(data[32:], 2)
	binary.LittleEndian.PutUint16(data[34:], 16)
	copy(data[36:], "data")
	binary.LittleEndian.PutUint32(data[40:], uint32(len(data)-44))
	return data
}

func speech(body string) *http.Request {
	req := httptest.NewRequest("POST", speechPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "client-only")
	req.Header.Set("Cookie", "local-only")
	return req
}

func TestMuseSpeechSubmitTimeoutPollAndFetch(t *testing.T) {
	var submits atomic.Int32
	client := syntheticClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Cookie"))
		if r.Host == "api.example" {
			assert.Equal(t, "Bearer "+t.Name(), r.Header.Get("Authorization"))
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/audio/speech":
			submits.Add(1)
			assert.Equal(t, "api.example", r.Host)
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			data, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.JSONEq(t, `{"model":"muse-tts","input":"  你好! ","voice":"aria","response_format":"wav","async":true}`, string(data))
			w.Header().Set("X-Cangyuan-Task-Id", "remote_42")
			w.Header().Set("Retry-After", "8")
			w.WriteHeader(504)
			io.WriteString(w, `{"object":"audio.task","type":"speech","status":"in_progress","id":"remote_42"}`)
		case "GET /v1/audio/tasks/remote_42":
			assert.Equal(t, "api.example", r.Host)
			io.WriteString(w, `{"object":"audio.task","type":"speech","status":"completed","id":"remote_42","data":[{"kind":"audio","url":"https://files.example/path%2Fclip?x=a%2Bb"}]}`)
		case "GET /path/clip":
			assert.Equal(t, "files.example", r.Host)
			assert.Equal(t, "/path%2Fclip?x=a%2Bb", r.RequestURI)
			assert.Empty(t, r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "audio/x-wav")
			w.Write(silence())
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	ctx := t.Context()
	order, err := Parse(speech(`{"model":"local-voice","input":"  你好! ","voice":"aria","response_format":"wav","async":false}`), "local-voice", "muse-tts")
	require.NoError(t, err)
	s, err := client.Submit(ctx, order)
	require.NoError(t, err)
	require.Equal(t, "remote_42", s.ProviderID)
	require.Equal(t, 8*time.Second, s.RetryAfter)
	_, err = client.Render(ctx, s, "task_local", false)
	require.ErrorIs(t, err, ErrUncertain)
	timeout, err := client.Render(ctx, s, "task_local", true)
	require.NoError(t, err)
	require.Equal(t, 504, timeout.StatusCode)
	require.Equal(t, "task_local", timeout.Header.Get("X-Cangyuan-Task-Id"))
	require.Equal(t, "8", timeout.Header.Get("Retry-After"))
	require.NotContains(t, string(timeout.Body), "remote_42")
	s, err = client.Poll(ctx, order.Delivery, s.ProviderID)
	require.NoError(t, err)
	result, err := client.Render(ctx, s, "task_local", false)
	require.NoError(t, err)
	require.Equal(t, "audio/wav", result.Header.Get("Content-Type"))
	require.Equal(t, silence(), result.Body)
	stored, err := client.VerifiedResult(ctx, s, "task_local")
	require.NoError(t, err)
	local, err := LocalResponse(order.Delivery, "task_local", "completed", stored, 0)
	require.NoError(t, err)
	require.Equal(t, silence(), local.Body)
	require.Equal(t, "audio/wav", local.Header.Get("Content-Type"))
	_, err = LocalResponse(order.Delivery, "task_other", "completed", stored, 0)
	require.ErrorIs(t, err, ErrArtifact)
	s.delivery.Async = true
	result, err = client.Render(ctx, s, "task_local", false)
	require.NoError(t, err)
	require.Contains(t, string(result.Body), "data:audio/wav;base64,")
	require.NotContains(t, string(result.Body), "files.example")
	require.EqualValues(t, 1, submits.Load())
}

func transcription(t *testing.T, fields map[string]string, files ...[]byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for k, v := range fields {
		require.NoError(t, writer.WriteField(k, v))
	}
	for _, data := range files {
		part, err := writer.CreateFormFile("file", "private-name.wav")
		require.NoError(t, err)
		_, err = part.Write(data)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	req := httptest.NewRequest("POST", transcriptionPath, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func TestMuseMultipartTranscription(t *testing.T) {
	for _, format := range []string{"text", "json", "verbose_json", "async"} {
		t.Run(format, func(t *testing.T) {
			fields := map[string]string{"model": "muse-asr", "temperature": "0", "prompt": "示例", "language": "zh"}
			if format == "async" {
				fields["async"] = "true"
			} else {
				fields["response_format"] = format
			}
			client := syntheticClient(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "Bearer "+t.Name(), r.Header.Get("Authorization"))
				switch r.Method + " " + r.URL.Path {
				case "POST /v1/audio/transcriptions":
					file, header, err := r.FormFile("file")
					if !assert.NoError(t, err) {
						return
					}
					defer file.Close()
					data, err := io.ReadAll(file)
					assert.NoError(t, err)
					assert.Equal(t, silence(), data)
					assert.Equal(t, "audio.wav", header.Filename)
					for k, v := range fields {
						assert.Equal(t, []string{v}, r.MultipartForm.Value[k])
					}
					assert.Equal(t, "true", r.FormValue("async"))
					w.WriteHeader(http.StatusAccepted)
					io.WriteString(w, `{"id":"asr-1","object":"audio.task","type":"transcription","status":"queued"}`)
				case "GET /v1/audio/tasks/asr-1":
					io.WriteString(w, `{"id":"asr-1","object":"audio.task","type":"transcription","status":"completed",
						"metadata":{"language":"zh","duration":0,"internal":"private"},
						"data":[{"kind":"text","text":"一 ","metadata":{"segments":[{"id":0,"start":0,"end":1,"text":"一","temperature":0,"internal":"private"}]}},
						{"kind":"text","text":"二","metadata":{"words":[{"start":1,"end":2,"word":"二","internal":"private"}]}}]}`)
				default:
					t.Errorf("unexpected request to %s", r.URL.Path)
				}
			})
			order, err := Parse(transcription(t, fields, silence()), "muse-asr", "muse-asr")
			require.NoError(t, err)
			ctx := t.Context()
			queued, err := client.Submit(ctx, order)
			require.NoError(t, err)
			if format == "async" {
				result, err := client.Render(ctx, queued, "task_1", false)
				require.NoError(t, err)
				require.JSONEq(t, `{"id":"task_1","object":"audio.task","type":"transcription","status":"queued"}`, string(result.Body))
			}
			s, err := client.Poll(ctx, order.Delivery, queued.ProviderID)
			require.NoError(t, err)
			result, err := client.Render(ctx, s, "task_1", false)
			require.NoError(t, err)
			body := string(result.Body)
			stored, err := client.VerifiedResult(ctx, s, "task_1")
			require.NoError(t, err)
			local, err := LocalResponse(order.Delivery, "task_1", "completed", stored, 0)
			require.NoError(t, err)
			require.Equal(t, result.Body, local.Body)
			require.NotContains(t, body, "private")
			require.NotContains(t, body, "asr-1")
			switch format {
			case "text":
				require.Equal(t, "一 二", body)
				require.Equal(t, "text/plain; charset=utf-8", result.Header.Get("Content-Type"))
			case "json":
				require.JSONEq(t, `{"text":"一 二"}`, body)
			case "verbose_json":
				require.JSONEq(t, `{"task":"transcribe","text":"一 二","language":"zh","duration":0,"segments":[{"id":0,"start":0,"end":1,"text":"一","temperature":0}],"words":[{"start":1,"end":2,"word":"二"}]}`, body)
			case "async":
				require.Contains(t, body, `"id":"task_1"`)
				require.Contains(t, body, `"status":"completed"`)
				require.Contains(t, body, `"word":"二"`)
			}
		})
	}
}
