package middleware

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestDecompressBrotliRequest(t *testing.T) {
	const payload = `{"model":"test","input":"hello"}`
	var encoded bytes.Buffer
	writer := brotli.NewWriter(&encoded)
	_, err := io.WriteString(writer, payload)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	readBody := func(t *testing.T, data []byte) ([]byte, error) {
		t.Helper()
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(data))
		ctx.Request.Header.Set("Content-Encoding", "br")
		DecompressRequestMiddleware()(ctx)
		defer ctx.Request.Body.Close()
		require.Empty(t, ctx.GetHeader("Content-Encoding"))
		return io.ReadAll(ctx.Request.Body)
	}

	t.Run("valid", func(t *testing.T) {
		body, err := readBody(t, encoded.Bytes())
		require.NoError(t, err)
		require.Equal(t, payload, string(body))
	})
	t.Run("truncated", func(t *testing.T) {
		_, err := readBody(t, encoded.Bytes()[:encoded.Len()/2])
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})
}
