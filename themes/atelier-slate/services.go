package atelierslate

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/0xmattg/go-press/core"
	"github.com/0xmattg/go-press/core/content"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
	"github.com/0xmattg/go-press/core/option"
	coreTheme "github.com/0xmattg/go-press/core/theme"
)

// ======== View Models ========
// These match the field names expected by templates, so template files need zero changes.

// PageData is the base data shared by all pages.
type PageData struct {
	Ctx         *gin.Context `json:"-"`
	Title       string
	ActivePage  string
	Settings    map[string]string
	RecentPosts []PostView
}

// SetCtx injects the gin.Context so templates can use {{T .Ctx "key"}}.
func (p *PageData) SetCtx(c *gin.Context) { p.Ctx = c }

// TranslateSettings replaces translatable option values with translated versions
// for the current request language.
func (p *PageData) TranslateSettings(c *gin.Context, mgr *coreI18n.Manager) {
	p.Settings = mgr.TranslateSettings(c, p.Settings, option.IsTranslatable, option.AllTranslatableKeys())
}

type ProductView struct {
	ID            uint
	Title         string
	Slug          string
	Description   string
	Excerpt       string
	ImageURL      string
	GalleryImages []string
	SortOrder     int
}

type ServiceView struct {
	ID          uint
	Title       string
	Slug        string
	Description string
	Excerpt     string
	ImageURL    string
	SortOrder   int
}

type CategoryView struct {
	ID   uint
	Name string
	Slug string
}

type TagView struct {
	ID   uint
	Name string
	Slug string
}

type PostView struct {
	ID          uint
	Title       string
	Slug        string
	Content     string
	Excerpt     string
	ImageURL    string
	Category    CategoryView
	Tags        []TagView
	PublishedAt *time.Time
	CreatedAt   time.Time
}

// ======== Page Data Structs ========

type HomeData struct {
	PageData
	Products []ProductView
	Services []ServiceView
	Partners []PartnerView
	// PartnersTop / PartnersBottom split the partner list for the two-row
	// marquee that kicks in when the visible count exceeds 12. Templates pick
	// based on len(Partners): ≤6 static grid, 7–12 single-row marquee, ≥13
	// two-row marquee using these halves.
	PartnersTop    []PartnerView
	PartnersBottom []PartnerView
}

// PartnerView represents one logo on the homepage "Trusted by" strip. The slot
// list comes from theme settings (home_partners_<i>_image / _name / _link).
type PartnerView struct {
	ImageURL string
	Name     string
	Link     string
}

type AboutData struct {
	PageData
}

type ContactData struct {
	PageData
	Success bool
	Error   string
}

// ======== PageService ========

// PageService assembles page data using the GoPress core engine.
type PageService struct {
	coreTheme.BasePageService
}

// NewPageService creates a PageService backed by the full Engine.
func NewPageService(engine *core.Engine) *PageService {
	return &PageService{coreTheme.NewBasePageService(engine.DB, engine.Content, engine.Taxonomy, engine.Options)}
}

// NewPageServiceDB creates a PageService backed only by a DB connection.
func NewPageServiceDB(db *gorm.DB) *PageService {
	return &PageService{coreTheme.NewBasePageServiceDB(db)}
}

// ForRequest returns a clone of PageService with request-scoped content filters applied.
// Core plugins can register content scopes (e.g. language filtering) via content.AddContentScope.
// The clone also carries the gin.Context so per-row lookups (FindBySlugScoped) can
// honor the same scopes — critical for WPML-style same-slug-across-languages routing.
// This is a core pattern — no plugin-specific logic here.
func (s *PageService) ForRequest(c *gin.Context) *PageService {
	return &PageService{s.BasePageService.ForRequest(c)}
}

// ======== Helpers ========

func (s *PageService) getRecentPosts(n int) []PostView {
	posts, _ := content.NewQuery(s.DB).
		Type("post").Published().
		OrderBy("published_at", "DESC").
		Limit(n).Get()
	views := make([]PostView, len(posts))
	for i, c := range posts {
		views[i] = toPostView(c)
	}
	return views
}

func (s *PageService) buildPageData(title, activePage string) PageData {
	return PageData{
		Title:       title,
		ActivePage:  activePage,
		Settings:    s.Settings(),
		RecentPosts: s.getRecentPosts(3),
	}
}

// ======== Page Data Methods ========

func (s *PageService) GetHomeData() (*HomeData, error) {
	products, err := s.getContentList("product", "sort_order", "ASC")
	if err != nil {
		return nil, err
	}
	services, err := s.getContentList("service", "sort_order", "ASC")
	if err != nil {
		return nil, err
	}

	// Limit products/services based on homepage settings
	pViews := toProductViews(products)
	sViews := toServiceViews(services)
	if maxStr := s.Options.Get("home_products_max"); maxStr != "" {
		if max, err := strconv.Atoi(maxStr); err == nil && max > 0 && max < len(pViews) {
			pViews = pViews[:max]
		}
	}
	if maxStr := s.Options.Get("home_services_max"); maxStr != "" {
		if max, err := strconv.Atoi(maxStr); err == nil && max > 0 && max < len(sViews) {
			sViews = sViews[:max]
		}
	}

	// Build the partners strip from settings: 24 numbered slots, skip empties.
	const partnerSlots = 24
	partners := make([]PartnerView, 0, partnerSlots)
	for i := 1; i <= partnerSlots; i++ {
		img := strings.TrimSpace(s.Options.Get("home_partners_" + strconv.Itoa(i) + "_image"))
		if img == "" {
			continue
		}
		partners = append(partners, PartnerView{
			ImageURL: img,
			Name:     strings.TrimSpace(s.Options.Get("home_partners_" + strconv.Itoa(i) + "_name")),
			Link:     strings.TrimSpace(s.Options.Get("home_partners_" + strconv.Itoa(i) + "_link")),
		})
	}
	if maxStr := s.Options.Get("home_partners_max"); maxStr != "" {
		if max, err := strconv.Atoi(maxStr); err == nil && max > 0 && max < len(partners) {
			partners = partners[:max]
		}
	}

	// Split for two-row marquee when there are enough logos. Top row gets the
	// ceiling half so an odd count puts the extra logo on top.
	var partnersTop, partnersBottom []PartnerView
	if len(partners) > 12 {
		half := (len(partners) + 1) / 2
		partnersTop = partners[:half]
		partnersBottom = partners[half:]
	}

	return &HomeData{
		PageData:       s.buildPageData("Home", "home"),
		Products:       pViews,
		Services:       sViews,
		Partners:       partners,
		PartnersTop:    partnersTop,
		PartnersBottom: partnersBottom,
	}, nil
}

func (s *PageService) GetAboutData() (*AboutData, error) {
	return &AboutData{
		PageData: s.buildPageData("About Us", "about"),
	}, nil
}

func (s *PageService) GetContactData() (*ContactData, error) {
	return &ContactData{
		PageData: s.buildPageData("Contact", "contact"),
	}, nil
}

// SubmitContact saves a contact message as a Content entry with meta.
func (s *PageService) SubmitContact(c *gin.Context, name, email, phone, message string) error {
	ctx := context.Background()
	remoteIP := ""
	if c != nil {
		ctx = c.Request.Context()
		remoteIP = c.ClientIP()
	}
	return s.Content.CreateContactMessage(ctx, content.ContactMessageInput{
		Name:     name,
		Email:    email,
		Phone:    phone,
		Message:  message,
		RemoteIP: remoteIP,
	})
}

// ======== Internal Helpers ========

func (s *PageService) getContentList(contentType, orderField, orderDir string) ([]content.Content, error) {
	return content.NewQuery(s.DB).
		Type(contentType).
		Status(content.StatusPublished).
		OrderBy(orderField, orderDir).
		Get()
}

// ======== Model Converters ========

func toPostView(c content.Content) PostView {
	return PostView{
		ID:          c.ID,
		Title:       c.Title,
		Slug:        c.Slug,
		Content:     c.Content,
		Excerpt:     c.Excerpt,
		ImageURL:    c.ImageURL,
		PublishedAt: c.PublishedAt,
		CreatedAt:   c.CreatedAt,
	}
}

func toProductViews(items []content.Content) []ProductView {
	views := make([]ProductView, len(items))
	for i, c := range items {
		views[i] = ProductView{
			ID:          c.ID,
			Title:       c.Title,
			Slug:        c.Slug,
			Description: c.Content,
			Excerpt:     c.Excerpt,
			ImageURL:    c.ImageURL,
			SortOrder:   c.SortOrder,
		}
	}
	return views
}

func toServiceViews(items []content.Content) []ServiceView {
	views := make([]ServiceView, len(items))
	for i, c := range items {
		views[i] = ServiceView{
			ID:          c.ID,
			Title:       c.Title,
			Slug:        c.Slug,
			Description: c.Content,
			Excerpt:     c.Excerpt,
			ImageURL:    c.ImageURL,
			SortOrder:   c.SortOrder,
		}
	}
	return views
}
