// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package user

import (
	"embed"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	coreI18n "github.com/0xmattg/go-press/core/i18n"
)

const (
	CtxKeyPublicUser    = "gopress_public_user"
	CtxKeyPublicSession = "gopress_public_session"
	// authDialogReturnParam is an opt-in marker used by theme-owned login
	// dialogs. Core keeps rendering its standalone login page unless a theme
	// explicitly includes this marker in the provider return URL.
	authDialogReturnParam = "auth_dialog"
	authDialogErrorParam  = "auth_error"
)

//go:embed templates/login.tmpl
var publicAuthTemplates embed.FS

//go:embed locales/*.json
var publicAuthLocales embed.FS

var (
	publicAuthMessages = coreI18n.LoadFlatMessages(publicAuthLocales, "locales")
	publicAuthCatalog  = coreI18n.NewCatalog(coreI18n.DefaultUILanguage, publicAuthMessages)
)

type PublicAuth struct {
	broker        *IdentityBroker
	sessions      *SessionManager
	providers     *ProviderRegistry
	policy        *RegistrationPolicy
	secureCookies bool
	siteName      func() string
	template      *template.Template
}

// PublicUserView is the template-safe account projection. Credential hashes,
// metadata and administrative timestamps never cross the template boundary.
type PublicUserView struct {
	ID          uint
	Username    string
	Email       string
	DisplayName string
	AvatarURL   string
	Role        string
	CreatedAt   time.Time
}

func NewPublicAuth(broker *IdentityBroker, sessions *SessionManager, providers *ProviderRegistry, policy *RegistrationPolicy, secureCookies bool, siteName func() string) *PublicAuth {
	tmpl := template.Must(template.ParseFS(publicAuthTemplates, "templates/login.tmpl"))
	return &PublicAuth{
		broker: broker, sessions: sessions, providers: providers, policy: policy,
		secureCookies: secureCookies, siteName: siteName, template: tmpl,
	}
}

func (a *PublicAuth) Providers() *ProviderRegistry { return a.providers }

func (a *PublicAuth) ExternalLoginEnabled() bool {
	return a != nil && a.policy != nil && a.policy.ExternalLoginEnabled()
}

// LinkVerifiedIdentity binds to the authenticated context user only. Provider
// routes never accept a user ID from URL or form input for this operation.
func (a *PublicAuth) LinkVerifiedIdentity(c *gin.Context, verified VerifiedIdentity) (*UserIdentity, error) {
	if a == nil || a.broker == nil || c == nil {
		return nil, ErrAuthenticationRequired
	}
	account := CurrentUser(c)
	if account == nil {
		return nil, ErrAuthenticationRequired
	}
	return a.broker.LinkIdentity(c.Request.Context(), account.ID, verified)
}

// UnlinkIdentity removes only an identity owned by the authenticated user.
func (a *PublicAuth) UnlinkIdentity(c *gin.Context, identityID uint) error {
	if a == nil || a.broker == nil || c == nil {
		return ErrAuthenticationRequired
	}
	account := CurrentUser(c)
	if account == nil {
		return ErrAuthenticationRequired
	}
	return a.broker.UnlinkIdentity(c.Request.Context(), account.ID, identityID)
}

// LoginVerifiedIdentity is the provider-facing completion point. Protocol
// plugins verify their assertion, then core applies policy and creates session.
func (a *PublicAuth) LoginVerifiedIdentity(c *gin.Context, verified VerifiedIdentity) (*IdentityResult, error) {
	return a.LoginVerifiedIdentityWithOptions(c, verified, IdentityLoginOptions{AllowRegistration: true})
}

func (a *PublicAuth) LoginVerifiedIdentityWithOptions(c *gin.Context, verified VerifiedIdentity, options IdentityLoginOptions) (*IdentityResult, error) {
	if c == nil {
		return nil, ErrInvalidIdentity
	}
	if a == nil || a.broker == nil || a.sessions == nil {
		return nil, ErrExternalLoginDisabled
	}
	result, err := a.broker.LoginOrRegisterWithOptions(c.Request.Context(), verified, options)
	if err != nil {
		return nil, err
	}
	identityID := result.Identity.ID
	token, err := a.sessions.Create(c.Request.Context(), result.User.ID, SessionMetadata{
		IdentityID: &identityID,
		IPAddress:  c.ClientIP(),
		UserAgent:  c.Request.UserAgent(),
	})
	if err != nil {
		return nil, err
	}
	a.setSessionCookie(c, token)
	return result, nil
}

func (a *PublicAuth) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if a == nil || a.sessions == nil {
			c.Next()
			return
		}
		token, err := c.Cookie(PublicSessionCookie)
		if err != nil || token == "" {
			c.Next()
			return
		}
		account, session, err := a.sessions.Authenticate(c.Request.Context(), token)
		if err != nil {
			a.clearSessionCookie(c)
			c.Next()
			return
		}
		c.Set(CtxKeyPublicUser, account)
		c.Set(CtxKeyPublicSession, session)
		c.Next()
	}
}

func (a *PublicAuth) RegisterRoutes(r *gin.Engine) {
	r.GET("/login", a.loginPage)
	r.POST("/logout", a.logout)
}

func (a *PublicAuth) loginPage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	returnTo := SafeReturnTo(c.Query("return_to"), coreI18n.URLLanguagePrefix(c.Request)+"/")
	errorCode := strings.TrimSpace(c.Query("error"))
	if target, ok := authDialogErrorReturnTo(returnTo, errorCode); ok {
		c.Redirect(http.StatusSeeOther, target)
		return
	}
	providers := []providerView{}
	if a.policy != nil && a.policy.ExternalLoginEnabled() && a.providers != nil {
		for _, provider := range a.providers.All() {
			providers = append(providers, providerView{
				Label:   provider.Label,
				URL:     appendReturnTo(provider.BeginURL, returnTo),
				IconURL: provider.IconURL,
			})
		}
	}
	name := "GoPress"
	if a.siteName != nil && strings.TrimSpace(a.siteName()) != "" {
		name = strings.TrimSpace(a.siteName())
	}
	data := loginPageData{
		SiteName: name, ReturnTo: returnTo, Providers: providers, User: CurrentUserView(c),
		ErrorKey: publicLoginErrorKey(errorCode), Lang: loginPageLanguage(c, returnTo),
	}
	c.Status(http.StatusOK)
	c.Header("Content-Type", "text/html; charset=utf-8")
	_ = a.template.ExecuteTemplate(c.Writer, "login", data)
}

type loginPageData struct {
	SiteName  string
	ReturnTo  string
	Providers []providerView
	User      *PublicUserView
	ErrorKey  string
	Lang      string
}

// T translates the login page, which is core's own and has no theme.
func (d loginPageData) T(key string, args ...interface{}) string {
	return publicAuthCatalog.T(d.Lang, key, args...)
}

// loginPageLanguage is the language of the request, if core has the page in
// it. Identity providers send visitors back to /login without a language
// prefix; the page they came from then tells the language.
func loginPageLanguage(c *gin.Context, returnTo string) string {
	candidates := []string{c.GetString(coreI18n.CtxKeyLang)}
	if coreI18n.URLLanguagePrefix(c.Request) == "" {
		code, _ := coreI18n.SplitURLLanguage(returnTo)
		candidates = append([]string{code}, candidates...)
	}
	for _, code := range candidates {
		lang := coreI18n.NormalizeLanguage(code, coreI18n.DefaultUILanguage)
		if _, ok := publicAuthMessages[lang]; ok && code != "" {
			return lang
		}
	}
	return coreI18n.DefaultUILanguage
}

func (a *PublicAuth) logout(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !sameOriginRequest(c.Request) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if token, err := c.Cookie(PublicSessionCookie); err == nil && token != "" && a.sessions != nil {
		err = a.sessions.Revoke(c.Request.Context(), token)
		if err != nil && !errors.Is(err, ErrSessionNotFound) {
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}
	}
	a.clearSessionCookie(c)
	c.Redirect(http.StatusSeeOther, SafeReturnTo(c.PostForm("return_to"), "/"))
}

func (a *PublicAuth) setSessionCookie(c *gin.Context, token *SessionToken) {
	maxAge := int(time.Until(token.ExpiresAt).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name: PublicSessionCookie, Value: token.Token, Path: "/", MaxAge: maxAge,
		Expires: token.ExpiresAt, HttpOnly: true, Secure: a.secureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func (a *PublicAuth) clearSessionCookie(c *gin.Context) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: PublicSessionCookie, Value: "", Path: "/", MaxAge: -1,
		Expires: time.Unix(1, 0), HttpOnly: true, Secure: a.secureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func CurrentUser(c *gin.Context) *User {
	if c == nil {
		return nil
	}
	account, _ := c.Get(CtxKeyPublicUser)
	user, _ := account.(*User)
	return user
}

func CurrentSession(c *gin.Context) *UserSession {
	if c == nil {
		return nil
	}
	value, _ := c.Get(CtxKeyPublicSession)
	session, _ := value.(*UserSession)
	return session
}

func CurrentUserView(c *gin.Context) *PublicUserView {
	account := CurrentUser(c)
	if account == nil {
		return nil
	}
	return &PublicUserView{
		ID: account.ID, Username: account.Username, Email: account.EmailValue(),
		DisplayName: account.DisplayName, AvatarURL: account.AvatarURL, Role: account.Role,
		CreatedAt: account.CreatedAt,
	}
}

func IsLoggedIn(c *gin.Context) bool { return CurrentUser(c) != nil }

// LoginURL is the login page in the visitor's language. It returns them to the
// current page, in the same language.
func LoginURL(c *gin.Context) string {
	prefix := ""
	if c != nil {
		prefix = coreI18n.URLLanguagePrefix(c.Request)
	}
	return prefix + "/login?return_to=" + url.QueryEscape(currentPage(c))
}

// currentPage is the address of the request as the visitor sees it, or the
// home page when it is not one to return to.
func currentPage(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return "/"
	}
	prefix := coreI18n.URLLanguagePrefix(c.Request)
	return SafeReturnTo(prefix+c.Request.URL.RequestURI(), prefix+"/")
}

// LoginProviderURL adds the current same-site request as return_to to a
// registered identity provider's begin URL. Invalid or external provider URLs
// fall back to Core's standalone login page instead of becoming an open
// redirect surface in theme templates.
func LoginProviderURL(beginURL string, c *gin.Context) string {
	if !isLocalProviderPath(beginURL) {
		return LoginURL(c)
	}
	return appendReturnTo(beginURL, currentPage(c))
}

func LogoutURL() string { return "/logout" }

// publicLoginErrorKey returns the message for a known error code, or "".
func publicLoginErrorKey(code string) string {
	switch code = strings.TrimSpace(code); code {
	case "authentication_failed", "registration_disabled", "identity_conflict", "provider_unavailable":
		return "login.error." + code
	default:
		return ""
	}
}

// authDialogErrorReturnTo safely carries a known login error back to a
// theme-owned dialog. The behavior is deliberately opt-in so themes that do
// not implement an account dialog retain Core's standalone login page. The
// target has already passed SafeReturnTo, and the marker is removed to avoid
// redirect loops before the allow-listed error code is appended.
func authDialogErrorReturnTo(returnTo, errorCode string) (string, bool) {
	if publicLoginErrorKey(errorCode) == "" {
		return "", false
	}
	parsed, err := url.Parse(SafeReturnTo(returnTo, "/"))
	if err != nil {
		return "", false
	}
	query := parsed.Query()
	if query.Get(authDialogReturnParam) != "1" {
		return "", false
	}
	query.Del(authDialogReturnParam)
	query.Set(authDialogErrorParam, errorCode)
	parsed.RawQuery = query.Encode()
	return parsed.String(), true
}

// SafeReturnTo accepts only same-site absolute paths and rejects scheme-relative
// paths, auth endpoints (below a language prefix too) and control characters.
func SafeReturnTo(raw, fallback string) string {
	fallback = strings.TrimSpace(fallback)
	if fallback == "" || !strings.HasPrefix(fallback, "/") || strings.HasPrefix(fallback, "//") {
		fallback = "/"
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n") {
		return fallback
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") {
		return fallback
	}
	path := parsed.Path
	if code, rest := coreI18n.SplitURLLanguage(path); coreI18n.LooksLikeLanguageCode(code) {
		path = rest
	}
	if isAuthPath(path) {
		return fallback
	}
	return parsed.RequestURI()
}

func isAuthPath(path string) bool {
	return path == "/login" || path == "/logout" || strings.HasPrefix(path, "/auth/")
}

type providerView struct {
	Label   string
	URL     string
	IconURL string
}

func appendReturnTo(beginURL, returnTo string) string {
	parsed, err := url.Parse(beginURL)
	if err != nil {
		return beginURL
	}
	query := parsed.Query()
	query.Set("return_to", SafeReturnTo(returnTo, "/"))
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func sameOriginRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, header := range []string{"Origin", "Referer"} {
		raw := strings.TrimSpace(r.Header.Get(header))
		if raw == "" {
			continue
		}
		parsed, err := url.Parse(raw)
		return err == nil && strings.EqualFold(parsed.Host, r.Host)
	}
	return true
}
