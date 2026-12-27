package controller

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/oauth"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func setupAccountEmail(t *testing.T) {
	t.Helper()
	setupUserRoleManagementTestDB(t)
	register, password, verify := common.RegisterEnabled, common.PasswordRegisterEnabled, common.EmailVerificationEnabled
	login, send := common.PasswordLoginEnabled, sendAccountEmail
	aliases, domains := common.EmailAliasRestrictionEnabled, common.EmailDomainRestrictionEnabled
	generate, quota := constant.GenerateDefaultToken, common.QuotaForNewUser
	t.Cleanup(func() {
		drainAccountEmail(t)
		common.RegisterEnabled, common.PasswordRegisterEnabled, common.EmailVerificationEnabled = register, password, verify
		common.PasswordLoginEnabled, sendAccountEmail = login, send
		common.EmailAliasRestrictionEnabled, common.EmailDomainRestrictionEnabled = aliases, domains
		constant.GenerateDefaultToken, common.QuotaForNewUser = generate, quota
	})
	common.RegisterEnabled, common.PasswordRegisterEnabled, common.EmailVerificationEnabled = true, true, true
	common.PasswordLoginEnabled = true
	common.EmailAliasRestrictionEnabled, common.EmailDomainRestrictionEnabled = false, false
	constant.GenerateDefaultToken, common.QuotaForNewUser = false, 0
	sendAccountEmail = func(string, string, string) error { panic("unexpected delivery") }
}

func drainAccountEmail(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, WaitForAccountEmails(ctx))
}

func accountRequest(t *testing.T, handler gin.HandlerFunc, userID int, email string, body any) string {
	t.Helper()
	ctx, w := newUserRoleManagementContext(t, userID, common.RoleCommonUser, body)
	ctx.Request.RemoteAddr = "127.0.0.1:1234"
	ctx.Request.URL.RawQuery = "email=" + url.QueryEscape(email)
	handler(ctx)
	require.Equal(t, http.StatusOK, w.Code)
	return w.Body.String()
}

func TestAccountEmailRegistrationAndBind(t *testing.T) {
	setupAccountEmail(t)
	owner := createUserRoleManagementFixture(t, model.DB, 1, common.RoleCommonUser)
	var html string
	sendAccountEmail = func(_, _, content string) error { html = content; return nil }
	const email = " Test+tag@Example.test "
	accepted := accountRequest(t, SendEmailVerification, 0, email, nil)
	drainAccountEmail(t)
	code := regexp.MustCompile(`<strong>([^<]+)</strong>`).FindStringSubmatch(html)
	require.Len(t, code, 2)
	bind := map[string]string{"email": email, "code": code[1]}
	require.Contains(t, accountRequest(t, EmailBind, owner.Id, "", bind), `"success":false`)
	registration := map[string]string{"username": owner.Username, "password": "example-pass", "email": email, "verification_code": code[1]}
	require.Contains(t, accountRequest(t, Register, 0, "", registration), `"success":false`)
	registration["username"] = "new-user"
	require.Contains(t, accountRequest(t, Register, 0, "", registration), `"success":true`)
	require.False(t, common.VerifyCodeWithKey(model.NormalizeEmail(email), code[1], common.EmailVerificationPurpose))
	html = ""
	require.Equal(t, accepted, accountRequest(t, SendEmailVerification, 0, email, nil))
	drainAccountEmail(t)
	require.Empty(t, html)
	for _, flag := range []*bool{&common.RegisterEnabled, &common.PasswordRegisterEnabled, &common.EmailVerificationEnabled} {
		*flag = false
		require.Contains(t, accountRequest(t, SendEmailVerification, 0, "other@example.test", nil), `"success":false`)
		*flag = true
	}
	common.EmailVerificationEnabled = false
	registration["username"] = "no-email"
	require.Contains(t, accountRequest(t, Register, 0, "", registration), `"success":true`)
	var user model.User
	require.NoError(t, model.DB.Where("username = ?", "no-email").First(&user).Error)
	require.Empty(t, user.Email)
	common.RegisterEnabled = false
	bind["email"] = "bind@example.test"
	require.Equal(t, accepted, accountRequest(t, SendEmailBindVerification, owner.Id, bind["email"], nil))
	drainAccountEmail(t)
	code = regexp.MustCompile(`<strong>([^<]+)</strong>`).FindStringSubmatch(html)
	require.Len(t, code, 2)
	bind["code"] = code[1]
	require.Contains(t, accountRequest(t, EmailBind, user.Id, "", bind), `"success":false`)
	require.Contains(t, accountRequest(t, EmailBind, owner.Id, "", bind), `"success":true`)
	require.Contains(t, accountRequest(t, EmailBind, owner.Id, "", bind), `"success":false`)
}

func TestAccountEmailResetDelivery(t *testing.T) {
	setupAccountEmail(t)
	const email = "Member+tag@Example.test"
	key := model.NormalizeEmail(email)
	user := model.User{Username: "member", Email: email}
	require.NoError(t, model.DB.Create(&user).Error)
	_, err := checkUpdatePassword("", "replacement", user.Id)
	require.ErrorIs(t, err, errUserPasswordUnset)
	var recipient, html string
	block := make(chan struct{})
	sendAccountEmail = func(_, to, content string) error {
		<-block
		recipient, html = to, content
		return nil
	}
	missing := accountRequest(t, SendPasswordResetEmail, 0, "absent@example.test", nil)
	drainAccountEmail(t)
	result := accountRequest(t, SendPasswordResetEmail, 0, key, nil)
	close(block)
	drainAccountEmail(t)
	require.Equal(t, missing, result)
	require.Equal(t, email, recipient)
	require.Contains(t, html, "email="+url.QueryEscape(key))
	match := regexp.MustCompile(`token=([a-f0-9]+)`).FindStringSubmatch(html)
	require.Len(t, match, 2)
	body := map[string]string{"email": email, "token": match[1]}
	common.PasswordLoginEnabled = false
	require.Contains(t, accountRequest(t, SendPasswordResetEmail, 0, key, nil), `"success":false`)
	require.Contains(t, accountRequest(t, ResetPassword, 0, "", body), `"success":false`)
	common.PasswordLoginEnabled = true
	require.Contains(t, accountRequest(t, ResetPassword, 0, "", body), `"success":true`)
	require.Contains(t, accountRequest(t, ResetPassword, 0, "", body), `"success":false`)
	sendAccountEmail = func(_, _, content string) error {
		html = content
		return errors.New("fixture failure")
	}
	require.Equal(t, result, accountRequest(t, SendPasswordResetEmail, 0, key, nil))
	drainAccountEmail(t)
	match = regexp.MustCompile(`token=([a-f0-9]+)`).FindStringSubmatch(html)
	require.Len(t, match, 2)
	require.False(t, common.VerifyCodeWithKey(key, match[1], common.PasswordResetPurpose))
	sendAccountEmail = func(_, _, _ string) error {
		common.RegisterVerificationCodeWithKey(key, "replacement", common.PasswordResetPurpose)
		return errors.New("late failure")
	}
	deliverAccountCode(key, email, common.PasswordResetPurpose, "old", "", "")
	require.True(t, common.ConsumeCodeWithKey(key, "replacement", common.PasswordResetPurpose))
}

func TestAccountEmailOAuth(t *testing.T) {
	setupAccountEmail(t)
	router := gin.New()
	router.Use(sessions.Sessions("session", cookie.NewStore([]byte(common.GetUUID()))))
	router.GET("/", func(c *gin.Context) {
		profile := &oauth.OAuthUser{ProviderUserID: "111", Email: " User@Example.test "}
		provider := &oauth.GitHubProvider{}
		user, err := findOrCreateOAuthUser(c, provider, profile, sessions.Default(c))
		require.NoError(t, err)
		require.Equal(t, "user@example.test", user.Email)
		profile.Email = strings.ToUpper(user.Email)
		known, err := findOrCreateOAuthUser(c, provider, profile, sessions.Default(c))
		require.NoError(t, err)
		require.Equal(t, user.Id, known.Id)
		profile.ProviderUserID = "222"
		_, err = findOrCreateOAuthUser(c, provider, profile, sessions.Default(c))
		require.ErrorIs(t, err, model.ErrEmailAlreadyTaken)
		c.Status(http.StatusNoContent)
	})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusNoContent, w.Code)
}
