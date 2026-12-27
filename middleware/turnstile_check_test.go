package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type siteVerifyTransport func(*http.Request) (*http.Response, error)

func (f siteVerifyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestTurnstilePerRequest(t *testing.T) {
	enabled, secret, transport := common.TurnstileCheckEnabled, common.TurnstileSecretKey, turnstileClient.Transport
	t.Cleanup(func() {
		common.TurnstileCheckEnabled, common.TurnstileSecretKey, turnstileClient.Transport = enabled, secret, transport
	})
	common.TurnstileCheckEnabled = true
	common.TurnstileSecretKey = "fixture"
	calls := 0
	turnstileClient.Transport = siteVerifyTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "fixture", req.FormValue("secret"))
		status, body := 200, `{"success":true}`
		switch req.FormValue("response") {
		case "used":
			if calls > 1 {
				body = `{"success":false}`
			}
		case "bad":
			body += "trailing"
		case "down":
			status = 503
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	router := gin.New()
	router.GET("/", TurnstileCheck(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	request := func(token string, status int) {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/?turnstile="+token, nil))
		require.Equal(t, status, w.Code)
	}
	request("used", 204)
	request("used", 200)
	request("bad", 200)
	request("down", 200)
	request("fresh", 204)
	request("", 200)
	request(strings.Repeat("x", 2049), 200)
	common.TurnstileCheckEnabled = false
	request("", 204)
	require.Equal(t, 5, calls)
}
