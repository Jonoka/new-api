package cangyuanaudio

import (
	"encoding/binary"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCangyuanTimeoutIdentity(t *testing.T) {
	for _, test := range []struct{ name, header, body, want string }{
		{"conflict", "A", `{"task_id":"B","status":504,"data":{"reason":"pending"}}`, ""},
		{"both-ids", "A", `{"task_id":"B","id":"A","status":[504]}`, ""},
		{"same-id", "A", `{"task_id":"A","status":504}`, "A"},
		{"heterogeneous", "A", `{"id":"A","task_id":"A","status":{"pending":true},"data":false,"metadata":[42]}`, "A"},
		{"body-only", "", `{"object":"audio.task","type":"speech","task_id":"A","status":504}`, "A"},
		{"plain-text", "A", "Gateway Timeout", "A"},
		{"invalid-identity", "A", `{"task_id":42,"status":504}`, ""},
		{"duplicate-id", "A", `{"task_id":"B","task_id":"A","status":504}`, ""},
		{"truncated", "A", `{"task_id":"B"`, ""},
		{"over-limit", "A", strings.Repeat(" ", maxReceipt+1), ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: 504, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(test.body))}
			if test.header != "" {
				resp.Header.Set("X-Cangyuan-Task-Id", test.header)
			}
			s, err := decode(resp, Delivery{Type: "speech", Format: "wav"}, "")
			require.Equal(t, test.want, s.ProviderID)
			if test.want == "" {
				require.ErrorIs(t, err, ErrUncertain)
				require.Empty(t, s.Status)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "in_progress", s.Status)
		})
	}
}

func TestCangyuanWAVStructure(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func([]byte) []byte
		valid  bool
	}{
		{"pcm", func(b []byte) []byte { return b }, true},
		{"zero-bits", func(b []byte) []byte { b[34], b[35] = 0, 0; return b }, false},
		{"unsupported-codec", func(b []byte) []byte { b[20] = 6; return b }, false},
		{"float16", func(b []byte) []byte { b[20] = 3; return b }, false},
		{"byte-rate", func(b []byte) []byte { b[28]++; return b }, false},
		{"block-size", func(b []byte) []byte { b[32] = 1; return b }, false},
		{"channel-mismatch", func(b []byte) []byte { b[22] = 2; return b }, false},
		{"partial-frame", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[40:], 319); return b }, false},
		{"truncated-data", func(b []byte) []byte { return b[:len(b)-8] }, false},
		{"trailing-garbage", func(b []byte) []byte { return append(b, 1, 2) }, false},
		{"float32", func(b []byte) []byte {
			b[20] = 3
			b[32] = 4
			b[34] = 32
			binary.LittleEndian.PutUint32(b[28:], 64000)
			return b
		}, true},
		{"extensible", func(b []byte) []byte {
			extra := []byte{22, 0, 16, 0, 4, 0, 0, 0, 1, 0, 0, 0, 0, 0, 16, 0, 128, 0, 0, 170, 0, 56, 155, 113}
			b[16], b[20], b[21] = 40, 254, 255
			return append(append(b[:36:36], extra...), b[36:]...)
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := test.mutate(silence())
			binary.LittleEndian.PutUint32(data[4:], uint32(len(data)-8))
			require.Equal(t, test.valid, audioMatches(data, "wav"))
			client := syntheticClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "audio/wav")
				w.Write(data)
			})
			body, err := client.fetch(t.Context(), "https://files.example/clip", "wav")
			if !test.valid {
				require.ErrorIs(t, err, ErrArtifact)
				require.Empty(t, body)
				return
			}
			require.NoError(t, err)
			require.Equal(t, data, body)
		})
	}
}
