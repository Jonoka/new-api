package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/oauth"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/console_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/semaphore"
)

func TestStatus(c *gin.Context) {
	err := model.PingDB()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"success": false,
			"message": "数据库连接失败",
		})
		return
	}
	// 获取HTTP统计信息
	httpStats := middleware.GetStats()
	c.JSON(http.StatusOK, gin.H{
		"success":    true,
		"message":    "Server is running",
		"http_stats": httpStats,
	})
	return
}

func getSidebarModulesAdminStatusValue(raw string) string {
	defaultConfig := map[string]any{
		"chat": map[string]any{
			"enabled":      true,
			"playground":   true,
			"canvas":       true,
			"chat":         true,
			"canvasOrigin": "https://canvas.maolaoapi.com",
			"canvasIcon":   "Brush",
		},
		"console": map[string]any{
			"enabled":     true,
			"detail":      true,
			"token":       true,
			"log":         true,
			"midjourney":  true,
			"task":        true,
			"game_center": true,
		},
		"personal": map[string]any{
			"enabled":   true,
			"topup":     true,
			"affiliate": true,
			"invoice":   true,
			"personal":  true,
		},
		"admin": map[string]any{
			"enabled":         true,
			"channel":         true,
			"models":          true,
			"deployment":      true,
			"redemption":      true,
			"user":            true,
			"subscription":    true,
			"game_management": true,
			"invoice_admin":   true,
			"affiliate_admin": true,
			"extension_admin": true,
			"setting":         true,
		},
	}

	mergeConfig := func(saved map[string]any) map[string]any {
		merged := map[string]any{}
		for sectionKey, rawSection := range defaultConfig {
			if section, ok := rawSection.(map[string]any); ok {
				copiedSection := map[string]any{}
				for moduleKey, moduleValue := range section {
					copiedSection[moduleKey] = moduleValue
				}
				merged[sectionKey] = copiedSection
				continue
			}
			merged[sectionKey] = rawSection
		}

		for sectionKey, rawSection := range saved {
			if sectionKey == "customItems" {
				if items, ok := rawSection.([]any); ok {
					merged[sectionKey] = items
				}
				continue
			}
			section, ok := rawSection.(map[string]any)
			if !ok {
				continue
			}
			defaultSection, ok := merged[sectionKey].(map[string]any)
			if !ok {
				merged[sectionKey] = section
				continue
			}
			for moduleKey, moduleValue := range section {
				defaultSection[moduleKey] = moduleValue
			}
		}
		return merged
	}

	var savedConfig map[string]any
	if strings.TrimSpace(raw) != "" {
		if err := common.UnmarshalJsonStr(raw, &savedConfig); err != nil {
			savedConfig = nil
		}
	}

	configBytes, err := common.Marshal(mergeConfig(savedConfig))
	if err != nil {
		return raw
	}
	return string(configBytes)
}

func GetGitHubLatestRelease(c *gin.Context) {
	release, err := service.GetLatestSelfUpdateRelease(c.Request.Context())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, release)
}

type SelfUpdateRequest struct {
	TagName string `json:"tag_name"`
}

func SelfUpdate(c *gin.Context) {
	var req SelfUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiError(c, err)
		return
	}

	result, err := service.RunSelfUpdate(c.Request.Context(), req.TagName)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, result)
}

func GetStatus(c *gin.Context) {
	generalSetting := operation_setting.GetGeneralSetting()
	displayExchangeRate := service.ResolveDisplayExchangeRate(
		c.Request.Context(),
		generalSetting.AutoUSDExchangeRate,
		operation_setting.USDExchangeRate,
	)
	cs := console_setting.GetConsoleSetting()
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()

	passkeySetting := system_setting.GetPasskeySettings()
	legalSetting := system_setting.GetLegalSettings()

	data := gin.H{
		"version":                     common.Version,
		"start_time":                  common.StartTime,
		"email_verification":          common.EmailVerificationEnabled,
		"github_oauth":                common.GitHubOAuthEnabled,
		"github_client_id":            common.GitHubClientId,
		"discord_oauth":               system_setting.GetDiscordSettings().Enabled,
		"discord_client_id":           system_setting.GetDiscordSettings().ClientId,
		"linuxdo_oauth":               common.LinuxDOOAuthEnabled,
		"linuxdo_client_id":           common.LinuxDOClientId,
		"linuxdo_minimum_trust_level": common.LinuxDOMinimumTrustLevel,
		"telegram_oauth":              common.TelegramOAuthEnabled,
		"telegram_bot_name":           common.TelegramBotName,
		"theme":                       system_setting.GetThemeSettings().Frontend,
		"system_name":                 common.SystemName,
		"logo":                        common.Logo,
		"footer_html":                 common.Footer,
		"wechat_qrcode":               common.WeChatAccountQRCodeImageURL,
		"wechat_login":                common.WeChatAuthEnabled,
		"server_address":              system_setting.ServerAddress,
		"turnstile_check":             common.TurnstileCheckEnabled,
		"turnstile_site_key":          common.TurnstileSiteKey,
		"docs_link":                   generalSetting.DocsLink,
		"quota_per_unit":              common.QuotaPerUnit,
		// 兼容旧前端：保留 display_in_currency，同时提供新的 quota_display_type
		"display_in_currency":           operation_setting.IsCurrencyDisplay(),
		"quota_display_type":            operation_setting.GetQuotaDisplayType(),
		"custom_currency_symbol":        generalSetting.CustomCurrencySymbol,
		"custom_currency_exchange_rate": generalSetting.CustomCurrencyExchangeRate,
		"enable_batch_update":           common.BatchUpdateEnabled,
		"enable_drawing":                common.DrawingEnabled,
		"enable_task":                   common.TaskEnabled,
		"enable_data_export":            common.DataExportEnabled,
		"data_export_default_time":      common.DataExportDefaultTime,
		"default_collapse_sidebar":      common.DefaultCollapseSidebar,
		"mj_notify_enabled":             setting.MjNotifyEnabled,
		"chats":                         setting.Chats,
		"demo_site_enabled":             operation_setting.DemoSiteEnabled,
		"self_use_mode_enabled":         operation_setting.SelfUseModeEnabled,
		"register_enabled":              common.RegisterEnabled,
		"password_login_enabled":        common.PasswordLoginEnabled,
		"password_register_enabled":     common.PasswordRegisterEnabled,
		"default_use_auto_group":        setting.DefaultUseAutoGroup,

		"usd_exchange_rate":                 displayExchangeRate.Rate,
		"usd_exchange_rate_source":          displayExchangeRate.Source,
		"usd_exchange_rate_last_updated_at": displayExchangeRate.LastUpdatedAt,
		"usd_exchange_rate_is_fallback":     displayExchangeRate.IsFallback,
		"auto_usd_exchange_rate":            generalSetting.AutoUSDExchangeRate,
		"price":                             operation_setting.Price,
		"stripe_unit_price":                 setting.StripeUnitPrice,

		// 面板启用开关
		"api_info_enabled":      cs.ApiInfoEnabled,
		"uptime_kuma_enabled":   cs.UptimeKumaEnabled,
		"announcements_enabled": cs.AnnouncementsEnabled,
		"faq_enabled":           cs.FAQEnabled,

		// 模块管理配置
		"HeaderNavModules":    common.OptionMap["HeaderNavModules"],
		"SidebarModulesAdmin": getSidebarModulesAdminStatusValue(common.OptionMap["SidebarModulesAdmin"]),

		"oidc_enabled":                system_setting.GetOIDCSettings().Enabled,
		"oidc_client_id":              system_setting.GetOIDCSettings().ClientId,
		"oidc_authorization_endpoint": system_setting.GetOIDCSettings().AuthorizationEndpoint,
		"passkey_login":               passkeySetting.Enabled,
		"passkey_display_name":        passkeySetting.RPDisplayName,
		"passkey_rp_id":               passkeySetting.RPID,
		"passkey_origins":             passkeySetting.Origins,
		"passkey_allow_insecure":      passkeySetting.AllowInsecureOrigin,
		"passkey_user_verification":   passkeySetting.UserVerification,
		"passkey_attachment":          passkeySetting.AttachmentPreference,
		"setup":                       constant.Setup,
		"user_agreement_enabled":      legalSetting.UserAgreement != "",
		"privacy_policy_enabled":      legalSetting.PrivacyPolicy != "",
		"checkin_enabled":             operation_setting.GetCheckinSetting().Enabled,
	}

	// 根据启用状态注入可选内容
	if cs.ApiInfoEnabled {
		data["api_info"] = console_setting.GetApiInfo()
	}
	if cs.AnnouncementsEnabled {
		data["announcements"] = console_setting.GetAnnouncements()
	}
	if cs.FAQEnabled {
		data["faq"] = console_setting.GetFAQ()
	}

	// Add enabled custom OAuth providers
	customProviders := oauth.GetEnabledCustomProviders()
	if len(customProviders) > 0 {
		type CustomOAuthInfo struct {
			Id                    int    `json:"id"`
			Name                  string `json:"name"`
			Slug                  string `json:"slug"`
			Icon                  string `json:"icon"`
			ClientId              string `json:"client_id"`
			AuthorizationEndpoint string `json:"authorization_endpoint"`
			Scopes                string `json:"scopes"`
		}
		providersInfo := make([]CustomOAuthInfo, 0, len(customProviders))
		for _, p := range customProviders {
			config := p.GetConfig()
			providersInfo = append(providersInfo, CustomOAuthInfo{
				Id:                    config.Id,
				Name:                  config.Name,
				Slug:                  config.Slug,
				Icon:                  config.Icon,
				ClientId:              config.ClientId,
				AuthorizationEndpoint: config.AuthorizationEndpoint,
				Scopes:                config.Scopes,
			})
		}
		data["custom_oauth_providers"] = providersInfo
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    data,
	})
	return
}

func GetNotice(c *gin.Context) {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    common.OptionMap["Notice"],
	})
	return
}

func GetAbout(c *gin.Context) {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    common.OptionMap["About"],
	})
	return
}

func GetUserAgreement(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    system_setting.GetLegalSettings().UserAgreement,
	})
	return
}

func GetPrivacyPolicy(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    system_setting.GetLegalSettings().PrivacyPolicy,
	})
	return
}

func GetMidjourney(c *gin.Context) {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    common.OptionMap["Midjourney"],
	})
	return
}

func GetHomePageContent(c *gin.Context) {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    common.OptionMap["HomePageContent"],
	})
	return
}

const maxAccountEmails = 32

var accountEmailSlots = semaphore.NewWeighted(maxAccountEmails)
var sendAccountEmail = common.SendEmail

// Drain after HTTP shutdown, before closing the database.
func WaitForAccountEmails(ctx context.Context) error {
	if err := accountEmailSlots.Acquire(ctx, maxAccountEmails); err != nil {
		return err
	}
	accountEmailSlots.Release(maxAccountEmails)
	return nil
}

// Do not expose account existence or provider latency through the response.
// Workers receive only copied values, never the pooled Gin context.
func dispatchAccountEmail(c *gin.Context, deliver func()) {
	if !accountEmailSlots.TryAcquire(1) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "message": i18n.T(c, i18n.MsgRetryLater)})
		return
	}
	go func() {
		defer accountEmailSlots.Release(1)
		defer func() {
			if recover() != nil {
				common.SysError("Account email worker panicked")
			}
		}()
		deliver()
	}()
	c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
}

func emailBindPurpose(userID int) string {
	return fmt.Sprintf("bind:%d:", userID)
}

func SendEmailBindVerification(c *gin.Context) {
	if c.GetInt("id") <= 0 {
		common.ApiErrorI18n(c, i18n.MsgAuthNotLoggedIn)
		return
	}
	sendVerification(c, emailBindPurpose(c.GetInt("id")))
}

func SendEmailVerification(c *gin.Context) {
	required, disabled := passwordRegistrationPolicy()
	if disabled != "" {
		common.ApiErrorI18n(c, disabled)
		return
	}
	if !required {
		common.ApiErrorI18n(c, i18n.MsgFeatureDisabled)
		return
	}
	sendVerification(c, common.EmailVerificationPurpose)
}

func sendVerification(c *gin.Context, purpose string) {
	email := model.NormalizeEmail(c.Query("email"))
	if err := common.Validate.Var(email, "required,email"); err != nil {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "无效的参数",
		})
		return
	}
	parts := strings.Split(email, "@")
	if len(parts) != 2 {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "无效的邮箱地址",
		})
		return
	}
	localPart := parts[0]
	domainPart := parts[1]
	common.OptionMapRWMutex.RLock()
	restrictDomain := common.EmailDomainRestrictionEnabled
	whitelist := append([]string(nil), common.EmailDomainWhitelist...)
	restrictAlias := common.EmailAliasRestrictionEnabled
	common.OptionMapRWMutex.RUnlock()
	if restrictDomain {
		allowed := false
		for _, domain := range whitelist {
			if strings.EqualFold(domainPart, strings.TrimSpace(domain)) {
				allowed = true
				break
			}
		}
		if !allowed {
			c.JSON(http.StatusOK, gin.H{
				"success": false,
				"message": "The administrator has enabled the email domain name whitelist, and your email address is not allowed due to special symbols or it's not in the whitelist.",
			})
			return
		}
	}
	if restrictAlias {
		containsSpecialSymbols := strings.Contains(localPart, "+") || strings.Contains(localPart, ".")
		if containsSpecialSymbols {
			c.JSON(http.StatusOK, gin.H{
				"success": false,
				"message": "管理员已启用邮箱地址别名限制，您的邮箱地址由于包含特殊符号而被拒绝。",
			})
			return
		}
	}

	dispatchAccountEmail(c, func() {
		count, err := model.CountUsersByEmail(email)
		if err != nil {
			common.SysError("Verification email lookup failed")
			return
		}
		if count > 0 {
			return
		}
		if purpose == common.EmailVerificationPurpose {
			if required, disabled := passwordRegistrationPolicy(); disabled != "" || !required {
				return
			}
		}
		common.OptionMapRWMutex.RLock()
		name := common.SystemName
		common.OptionMapRWMutex.RUnlock()
		code := common.GenerateVerificationCode(6)
		subject := fmt.Sprintf("%s邮箱验证邮件", name)
		content := fmt.Sprintf("<p>您好，你正在进行%s邮箱验证。</p>"+
			"<p>您的验证码为: <strong>%s</strong></p>"+
			"<p>验证码 %d 分钟内有效，如果不是本人操作，请忽略。</p>", name, code, common.VerificationValidMinutes)
		deliverAccountCode(email, email, purpose, code, subject, content)
	})
}

func deliverAccountCode(key, recipient, purpose, code, subject, content string) {
	common.RegisterVerificationCodeWithKey(key, code, purpose)
	// A failed delivery may already have been superseded by another request.
	delivered := false
	defer func() {
		if !delivered {
			common.ConsumeCodeWithKey(key, code, purpose)
		}
	}()
	if err := sendAccountEmail(subject, recipient, content); err != nil {
		common.SysError(fmt.Sprintf("Account email delivery failed (%T)", err))
		return
	}
	delivered = true
}

func SendPasswordResetEmail(c *gin.Context) {
	if !requirePasswordLogin(c) {
		return
	}
	email := model.NormalizeEmail(c.Query("email"))
	if err := common.Validate.Var(email, "required,email"); err != nil {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	dispatchAccountEmail(c, func() {
		user, err := model.GetUniqueUserByEmail(email)
		if err != nil {
			if !errors.Is(err, model.ErrEmailNotFound) {
				common.SysError("Password reset email lookup failed")
			}
			return
		}
		common.OptionMapRWMutex.RLock()
		enabled, address, name := common.PasswordLoginEnabled, system_setting.ServerAddress, common.SystemName
		common.OptionMapRWMutex.RUnlock()
		if !enabled {
			return
		}
		stored := model.NormalizeEmail(user.Email)
		code := common.GenerateVerificationCode(0)
		link := fmt.Sprintf("%s/user/reset?email=%s&token=%s", address, url.QueryEscape(stored), url.QueryEscape(code))
		subject := fmt.Sprintf("%s密码重置", name)
		content := fmt.Sprintf("<p>您好，你正在进行%s密码重置。</p>"+
			"<p>点击 <a href='%s'>此处</a> 进行密码重置。</p>"+
			"<p>如果链接无法点击，请尝试点击下面的链接或将其复制到浏览器中打开：<br> %s </p>"+
			"<p>重置链接 %d 分钟内有效，如果不是本人操作，请忽略。</p>", name, link, link, common.VerificationValidMinutes)
		deliverAccountCode(stored, strings.TrimSpace(user.Email), common.PasswordResetPurpose, code, subject, content)
	})
}

type PasswordResetRequest struct {
	Email string `json:"email"`
	Token string `json:"token"`
}

func ResetPassword(c *gin.Context) {
	if !requirePasswordLogin(c) {
		return
	}
	var req PasswordResetRequest
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	req.Email = model.NormalizeEmail(req.Email)
	if req.Email == "" || req.Token == "" || !common.ConsumeCodeWithKey(req.Email, req.Token, common.PasswordResetPurpose) {
		common.ApiErrorI18n(c, i18n.MsgUserPasswordResetLinkInvalid)
		return
	}
	password := common.GenerateVerificationCode(12)
	err := model.ResetUserPasswordByEmail(req.Email, password)
	if errors.Is(err, model.ErrEmailNotFound) || errors.Is(err, model.ErrEmailAmbiguous) {
		common.ApiErrorI18n(c, i18n.MsgUserPasswordResetLinkInvalid)
		return
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    password,
	})
	return
}
