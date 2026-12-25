package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGeminiCountTokensBeforeAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	SetRelayRouter(engine)
	for _, prefix := range []string{"/v1beta/models/", "/v1/models/"} {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, prefix+"gemini-test:countTokens?alt=sse", strings.NewReader("{"))
		req.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(recorder, req)
		require.Equal(t, http.StatusNotFound, recorder.Code)
		require.Contains(t, recorder.Body.String(), "invalid_request_error")
	}
}
