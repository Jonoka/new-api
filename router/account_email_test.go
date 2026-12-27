package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAccountEmailRouteLimits(t *testing.T) {
	redis, enabled := common.RedisEnabled, common.TurnstileCheckEnabled
	t.Cleanup(func() { common.RedisEnabled, common.TurnstileCheckEnabled = redis, enabled })
	common.RedisEnabled, common.TurnstileCheckEnabled = false, true
	engine := gin.New()
	engine.Use(sessions.Sessions("session", cookie.NewStore([]byte(common.GetUUID()))))
	SetApiRouter(engine)
	request := func(method, path string, status int) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = "192.0.2.184:13000"
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		require.Equal(t, status, w.Code)
		require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
		require.Contains(t, w.Body.String(), `"success":false`)
	}
	request(http.MethodGet, "/api/oauth/email/bind/start", http.StatusUnauthorized)
	request(http.MethodPost, "/api/oauth/email/bind", http.StatusUnauthorized)
	request(http.MethodGet, "/api/verification", http.StatusOK)
	request(http.MethodGet, "/api/reset_password", http.StatusOK)
	request(http.MethodGet, "/api/reset_password", http.StatusTooManyRequests)
}
