package atelierslate

import (
	"errors"
	"html/template"
	"log"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/0xmattg/go-press/core/content"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
	"github.com/0xmattg/go-press/core/menu"
	coreTheme "github.com/0xmattg/go-press/core/theme"

	"github.com/gin-gonic/gin"
)

// Handler processes all front-end HTTP requests for the Atelier Slate theme.
type Handler struct {
	pageService *PageService
	templates   map[string]*template.Template
	templateDir string
	menuStore   *menu.Store
	i18nMgr     *coreI18n.Manager
}

// NewHandler creates a Handler. Templates are NOT loaded here — call
// LoadPageTemplates(theme) once the theme has been fully initialized so the
// shared funcmap (BaseFuncMap) includes engine-aware helpers.
func NewHandler(pageService *PageService, themeDir string, menuStore *menu.Store, i18nMgr *coreI18n.Manager) *Handler {
	return &Handler{
		pageService: pageService,
		templates:   make(map[string]*template.Template),
		templateDir: filepath.Join(themeDir, "templates"),
		menuStore:   menuStore,
		i18nMgr:     i18nMgr,
	}
}

// pageNames is the canonical list of pages this theme renders.
var pageNames = []string{
	"home", "about", "products", "services", "showcase", "blog", "contact",
	"product-detail", "service-detail", "showcase-detail", "post-detail", "taxonomy-archive",
}

// LoadPageTemplates compiles all page templates via the core page bundle
// loader. Funcmap is sourced from theme.TemplateFuncs() (== BaseFuncMap),
// so helpers added in core (T, langPrefixURL, currentLang, etc.) are
// uniformly available without per-handler duplication.
func (h *Handler) LoadPageTemplates(t coreTheme.Theme) error {
	bundle, err := coreTheme.LoadPageBundle(t, pageNames)
	if err != nil {
		return err
	}
	h.templates = bundle
	log.Printf("[atelier-slate] Loaded %d page templates", len(bundle))
	return nil
}

func (h *Handler) render(c *gin.Context, page string, data interface{}) {
	tmpl, ok := h.templates[page]
	if !ok {
		c.String(http.StatusInternalServerError, "Template not found: "+page)
		return
	}

	// Inject gin.Context so templates can call {{T .Ctx "key"}}
	type ctxSetter interface{ SetCtx(*gin.Context) }
	if s, ok := data.(ctxSetter); ok {
		s.SetCtx(c)
	}

	// Translate settings map for current language (non-default → use DB overrides)
	type settingsHolder interface {
		TranslateSettings(*gin.Context, *coreI18n.Manager)
	}
	if sh, ok := data.(settingsHolder); ok && h.i18nMgr != nil {
		sh.TranslateSettings(c, h.i18nMgr)
	}

	c.Status(http.StatusOK)
	c.Header("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(c.Writer, "base", data); err != nil {
		log.Printf("[atelier-slate] Template render error [%s]: %v", page, err)
	}
}

// Home renders the homepage.
func (h *Handler) Home(c *gin.Context) {
	data, err := h.pageService.ForRequest(c).GetHomeData()
	if err != nil {
		log.Printf("[atelier-slate] Error getting home data: %v", err)
		c.String(http.StatusInternalServerError, "Internal server error")
		return
	}
	h.render(c, "home", data)
}

// About renders the about page.
func (h *Handler) About(c *gin.Context) {
	data, err := h.pageService.GetAboutData()
	if err != nil {
		log.Printf("[atelier-slate] Error getting about data: %v", err)
		c.String(http.StatusInternalServerError, "Internal server error")
		return
	}
	h.render(c, "about", data)
}

// Contact renders the contact page.
func (h *Handler) Contact(c *gin.Context) {
	data, err := h.pageService.GetContactData()
	if err != nil {
		log.Printf("[atelier-slate] Error getting contact data: %v", err)
		c.String(http.StatusInternalServerError, "Internal server error")
		return
	}
	h.render(c, "contact", data)
}

// ContactSubmit handles contact form submission.
func (h *Handler) ContactSubmit(c *gin.Context) {
	name := strings.TrimSpace(c.PostForm("name"))
	email := strings.TrimSpace(c.PostForm("email"))
	phone := strings.TrimSpace(c.PostForm("phone"))
	message := strings.TrimSpace(c.PostForm("message"))

	if name == "" || email == "" || message == "" {
		data, _ := h.pageService.GetContactData()
		data.Error = "Please fill in all required fields."
		h.render(c, "contact", data)
		return
	}

	if !strings.Contains(email, "@") || !strings.Contains(email, ".") {
		data, _ := h.pageService.GetContactData()
		data.Error = "Please provide a valid email address."
		h.render(c, "contact", data)
		return
	}

	if err := h.pageService.SubmitContact(c, name, email, phone, message); err != nil {
		log.Printf("[atelier-slate] Error saving contact message: %v", err)
		data, _ := h.pageService.GetContactData()
		if errors.Is(err, content.ErrContactMessageRateLimited) {
			data.Error = "Too many messages were submitted from your network. Please try again later."
		} else {
			data.Error = "Failed to send message. Please try again."
		}
		h.render(c, "contact", data)
		return
	}

	data, _ := h.pageService.GetContactData()
	data.Success = true
	data.Title = "Message Sent"
	h.render(c, "contact", data)
}
