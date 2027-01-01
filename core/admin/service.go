// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package admin

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	stdmail "net/mail"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/0xmattg/go-press/config"
	"github.com/0xmattg/go-press/core/audit"
	"github.com/0xmattg/go-press/core/comment"
	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/extension"
	coreMail "github.com/0xmattg/go-press/core/mail"
	coreMedia "github.com/0xmattg/go-press/core/media"
	"github.com/0xmattg/go-press/core/mfa"
	"github.com/0xmattg/go-press/core/option"
	"github.com/0xmattg/go-press/core/taxonomy"
	"github.com/0xmattg/go-press/core/user"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Service provides admin business logic using GoPress core subsystems.
type Service struct {
	db            *gorm.DB
	contentRepo   *content.Repository
	taxRepo       *taxonomy.Repository
	userRepo      *user.Repository
	mediaRepo     *coreMedia.Repository
	options       *option.Store
	auth          *user.Auth
	rbac          *user.RBAC
	siteName      string
	siteTimezone  string
	config        *config.Config
	configPath    string
	mailer        *coreMail.Service
	sitePublicDir string
	registry      *content.Registry
	comments      CommentService
	audit         *audit.Service
	commands      *content.CommandService
	taxCommands   *taxonomy.CommandService

	mediaVariantJobMu sync.Mutex
	mediaVariantJob   MediaVariantJob

	// secondFactor is two-step verification; nil without a database.
	secondFactor *mfa.Service
}

// CommentService is the narrow comment capability required by admin. Keeping
// it as an interface makes permission tests independent from a real database.
type CommentService interface {
	AdminList(status string, page, perPage int) (*comment.Page, error)
	Moderate(ctx context.Context, id uint, status string) (*comment.Comment, error)
	DeleteByContentIDs(tx *gorm.DB, ids []uint) error
}

// MediaVariantJob tracks the in-memory status of a media variant rebuild task.
type MediaVariantJob struct {
	Running    bool
	Completed  bool
	Force      bool
	OKCount    int
	FailCount  int
	Error      string
	StartedAt  time.Time
	FinishedAt time.Time
}

// NewService creates an admin Service.
func NewService(
	db *gorm.DB,
	contentRepo *content.Repository,
	taxRepo *taxonomy.Repository,
	userRepo *user.Repository,
	mediaRepo *coreMedia.Repository,
	options *option.Store,
	auth *user.Auth,
	rbac *user.RBAC,
	siteName string,
	siteTimezone string,
	cfg *config.Config,
	configPath string,
	mailer *coreMail.Service,
	sitePublicDir string,
	registry *content.Registry,
) *Service {
	return &Service{
		db:            db,
		contentRepo:   contentRepo,
		taxRepo:       taxRepo,
		userRepo:      userRepo,
		mediaRepo:     mediaRepo,
		options:       options,
		auth:          auth,
		rbac:          rbac,
		siteName:      siteName,
		siteTimezone:  strings.TrimSpace(siteTimezone),
		config:        cfg,
		configPath:    configPath,
		mailer:        mailer,
		sitePublicDir: sitePublicDir,
		registry:      registry,
		audit:         audit.NewService(db),
		commands:      content.NewCommandService(db, registry),
		taxCommands:   taxonomy.NewCommandService(db, registry),
	}
}

func (s *Service) SetCommentService(service CommentService) { s.comments = service }
func (s *Service) SetAuditService(service *audit.Service)   { s.audit = service }
func (s *Service) SetContentCommandService(service *content.CommandService) {
	s.commands = service
}
func (s *Service) SetTaxonomyCommandService(service *taxonomy.CommandService) {
	s.taxCommands = service
}

func (s *Service) SiteName() string {
	if s.options != nil {
		if name := strings.TrimSpace(s.options.Get("site_name")); name != "" {
			return name
		}
	}
	if name := strings.TrimSpace(s.siteName); name != "" {
		return name
	}
	return "GoPress"
}

// ==================== Auth ====================

func (s *Service) Login(username, password string) (*user.User, string, error) {
	token, u, err := s.auth.Login(username, password)
	if err != nil {
		return nil, "", fmt.Errorf("invalid username or password")
	}
	return u, token, nil
}

// secureCookies reports whether admin session cookies must be marked Secure,
// derived from the site scheme via the shared Auth handler.
func (s *Service) secureCookies() bool {
	return s != nil && s.auth != nil && s.auth.SecureCookies()
}

func (s *Service) CreateUser(username, email, password, displayName, role string) error {
	hash, err := user.HashPassword(password)
	if err != nil {
		return err
	}
	u := &user.User{
		Username:     username,
		Email:        user.EmailPointer(email),
		PasswordHash: hash,
		DisplayName:  displayName,
		Role:         role,
		IsActive:     true,
	}
	return s.userRepo.CreateAccount(u)
}

func (s *Service) UpdateUserPassword(id uint, newPassword string) error {
	u, err := s.userRepo.FindByID(id)
	if err != nil {
		return err
	}
	hash, err := user.HashPassword(newPassword)
	if err != nil {
		return err
	}
	u.PasswordHash = hash
	return s.userRepo.Update(u)
}

// ==================== Content CRUD ====================

func (s *Service) ListContent(contentType, orderField, orderDir string) ([]content.Content, error) {
	return content.NewQuery(s.db).
		Type(contentType).
		OrderBy(orderField, orderDir).
		Get()
}

// ListContentScoped is like ListContent but also applies any request-scoped
// content filters registered via content.AddContentScope (e.g. the multilang
// plugin's language-based filter). When no scopes are present, the result is
// identical to ListContent.
func (s *Service) ListContentScoped(c *gin.Context, contentType, orderField, orderDir string) ([]content.Content, error) {
	return s.ListContentContext(content.RequestContext(c), contentType, orderField, orderDir)
}

func (s *Service) ListContentContext(ctx context.Context, contentType, orderField, orderDir string) ([]content.Content, error) {
	db := content.ScopedDBContext(ctx, s.db)
	return content.NewQuery(db).
		Type(contentType).
		OrderBy(orderField, orderDir).
		Get()
}

func (s *Service) ListContentPageScoped(c *gin.Context, contentType, orderField, orderDir string, page, perPage int, search string, taxonomyName string, termSlug string, dateMonth string, dateField string) (*content.PaginatedResult, error) {
	return s.ListContentPageContext(content.RequestContext(c), contentType, orderField, orderDir, page, perPage, search, taxonomyName, termSlug, dateMonth, dateField)
}

func (s *Service) ListContentPageContext(ctx context.Context, contentType, orderField, orderDir string, page, perPage int, search string, taxonomyName string, termSlug string, dateMonth string, dateField string) (*content.PaginatedResult, error) {
	db := content.ScopedDBContext(ctx, s.db)
	q := content.NewQuery(db).Type(contentType)
	if strings.TrimSpace(search) != "" {
		q.SearchTitle(search)
	}
	if strings.TrimSpace(taxonomyName) != "" && strings.TrimSpace(termSlug) != "" {
		q.Taxonomy(taxonomyName, termSlug)
	}
	if start, end, ok := parseAdminListMonth(dateMonth); ok {
		q.DateRange(adminListDateField(dateField), start, end)
	}
	return q.OrderBy(orderField, orderDir).Paginate(page, perPage)
}

func (s *Service) ListContentMonthsScoped(c *gin.Context, contentType, dateField string) ([]string, error) {
	return s.ListContentMonthsContext(content.RequestContext(c), contentType, dateField)
}

func (s *Service) ListContentMonthsContext(ctx context.Context, contentType, dateField string) ([]string, error) {
	db := content.ScopedDBContext(ctx, s.db)
	items, err := content.NewQuery(db).
		Type(contentType).
		OrderBy(adminListDateField(dateField), "DESC").
		Get()
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var months []string
	for _, item := range items {
		t := item.CreatedAt
		if adminListDateField(dateField) == "published_at" && item.PublishedAt != nil {
			t = *item.PublishedAt
		}
		key := t.Format("2006-01")
		if !seen[key] {
			seen[key] = true
			months = append(months, key)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(months)))
	return months, nil
}

func adminListDateField(field string) string {
	if field == "published_at" {
		return "published_at"
	}
	return "created_at"
}

func parseAdminListMonth(value string) (time.Time, time.Time, bool) {
	t, err := time.Parse("2006-01", strings.TrimSpace(value))
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	return t, t.AddDate(0, 1, 0), true
}

func (s *Service) GetContent(id uint) (*content.Content, error) {
	return s.contentRepo.FindByID(id)
}

func (s *Service) CreateContent(c *content.Content) error {
	return s.CreateContentContext(context.Background(), c, nil)
}

func (s *Service) UpdateContent(c *content.Content) error {
	if c == nil {
		return content.ErrContentNotFound
	}
	return s.UpdateContentContext(context.Background(), c.Type, c, nil)
}

func (s *Service) DeleteContent(id uint) error {
	item, err := s.GetContent(id)
	if err != nil {
		return err
	}
	return s.DeleteContentContext(context.Background(), item.Type, id)
}

func (s *Service) CreateContentContext(ctx context.Context, item *content.Content, meta map[string]string, opts ...content.MutationOption) error {
	if s == nil || s.commands == nil {
		return content.ErrCommandUnavailable
	}
	return s.commands.Create(ctx, item, meta, opts...)
}

func (s *Service) UpdateContentContext(ctx context.Context, contentType string, item *content.Content, meta map[string]string, opts ...content.MutationOption) error {
	if s == nil || s.commands == nil {
		return content.ErrCommandUnavailable
	}
	return s.commands.Update(ctx, contentType, item, meta, opts...)
}

func (s *Service) DeleteContentContext(ctx context.Context, contentType string, id uint) error {
	if s == nil || s.commands == nil {
		return content.ErrCommandUnavailable
	}
	return s.commands.Delete(ctx, contentType, id)
}

// BulkHardDeleteContent permanently removes content rows of the given type and
// clears core-owned relationship rows. IDs from other content types are ignored
// so forged form submissions cannot affect unrelated resources.
func (s *Service) BulkHardDeleteContent(contentType string, ids []uint) (int, error) {
	return s.BulkHardDeleteContentContext(context.Background(), contentType, ids)
}

func (s *Service) BulkHardDeleteContentContext(ctx context.Context, contentType string, ids []uint) (int, error) {
	if s == nil || s.commands == nil {
		return 0, content.ErrCommandUnavailable
	}
	return s.commands.HardDelete(ctx, contentType, ids, func(tx *gorm.DB, matched []uint) error {
		if s.comments != nil {
			if err := s.comments.DeleteByContentIDs(tx, matched); err != nil {
				return err
			}
		}
		return tx.Where("content_id IN ?", matched).Delete(&taxonomy.TermRelationship{}).Error
	})
}

func (s *Service) ListComments(status string, page, perPage int) (*comment.Page, error) {
	if s.comments == nil {
		return nil, errors.New("comment service unavailable")
	}
	return s.comments.AdminList(status, page, perPage)
}

func (s *Service) ModerateComment(ctx context.Context, id uint, status string) (*comment.Comment, error) {
	if s.comments == nil {
		return nil, errors.New("comment service unavailable")
	}
	return s.comments.Moderate(ctx, id, status)
}

// BulkPublishContent publishes selected rows of the given type. Existing
// publish timestamps are preserved; rows without one receive the current UTC
// instant so they become visible to public queries immediately.
func (s *Service) BulkPublishContent(contentType string, ids []uint) (int, error) {
	return s.BulkPublishContentContext(context.Background(), contentType, ids)
}

func (s *Service) BulkPublishContentContext(ctx context.Context, contentType string, ids []uint) (int, error) {
	if s == nil || s.commands == nil {
		return 0, content.ErrCommandUnavailable
	}
	return s.commands.Publish(ctx, contentType, ids)
}

// BulkUnpublishContent moves selected rows of the given type back to draft
// without changing their publish timestamp. Bulk status changes are visibility
// controls; operators can edit publish time explicitly from the content form.
func (s *Service) BulkUnpublishContent(contentType string, ids []uint) (int, error) {
	return s.BulkUnpublishContentContext(context.Background(), contentType, ids)
}

func (s *Service) BulkUnpublishContentContext(ctx context.Context, contentType string, ids []uint) (int, error) {
	if s == nil || s.commands == nil {
		return 0, content.ErrCommandUnavailable
	}
	return s.commands.Unpublish(ctx, contentType, ids)
}

func normalizeBulkContentIDs(ids []uint) []uint {
	return content.NormalizeIDs(ids)
}

// ReorderContent assigns sort_order = 1..N to the given IDs in sequence,
// inside a single transaction. The type filter protects against stray IDs
// from other content types accidentally hijacking sort slots.
func (s *Service) ReorderContent(contentType string, ids []uint, offset int) error {
	return s.ReorderContentContext(context.Background(), contentType, ids, offset)
}

func (s *Service) ReorderContentContext(ctx context.Context, contentType string, ids []uint, offset int) error {
	if s == nil || s.commands == nil {
		return content.ErrCommandUnavailable
	}
	return s.commands.Reorder(ctx, contentType, ids, offset)
}

// ==================== Generic View Model Builders ====================

// ToDynamicContentView converts a content.Content to a DynamicContentView
// using the ContentTypeDef to load relevant meta fields and taxonomies.
func (s *Service) ToDynamicContentView(c content.Content, typeDef *content.ContentTypeDef) DynamicContentView {
	return s.ToDynamicContentViewContext(context.Background(), c, typeDef)
}

func (s *Service) ToDynamicContentViewContext(ctx context.Context, c content.Content, typeDef *content.ContentTypeDef) DynamicContentView {
	view := DynamicContentView{
		ID:            c.ID,
		Title:         c.Title,
		AuthorID:      c.AuthorID,
		AuthorName:    "-",
		Slug:          c.Slug,
		Content:       c.Content,
		Excerpt:       c.Excerpt,
		ImageURL:      c.ImageURL,
		Status:        c.Status,
		CommentStatus: c.CommentStatus,
		SortOrder:     c.SortOrder,
		PublishedAt:   c.PublishedAt,
		CreatedAt:     c.CreatedAt,
		UpdatedAt:     c.UpdatedAt,
		Meta:          make(map[string]string),
		Taxonomies:    make(map[string][]TaxonomyItemView),
	}

	// Load meta fields defined in the ContentTypeDef + gallery_images
	needsMeta := len(typeDef.MetaFields) > 0 || hasSupport(typeDef.Supports, "thumbnail")
	if needsMeta {
		meta, _ := s.contentRepo.GetMeta(c.ID)
		for _, mf := range typeDef.MetaFields {
			view.Meta[mf.Key] = meta[mf.Key]
		}
		// Always load gallery_images for types that support thumbnails
		if hasSupport(typeDef.Supports, "thumbnail") {
			view.Meta["gallery_images"] = meta["gallery_images"]
		}
	}

	// Load taxonomy data for each taxonomy associated with this type
	for _, taxName := range typeDef.Taxonomies {
		items, _ := s.taxRepo.GetContentTaxonomiesContext(ctx, c.ID, taxName)
		taxViews := make([]TaxonomyItemView, len(items))
		for i, t := range items {
			taxViews[i] = TaxonomyItemView{ID: t.ID, Name: t.Term.Name, Slug: t.Term.Slug}
		}
		view.Taxonomies[taxName] = taxViews
	}

	return view
}

// ToDynamicContentViews batch-converts content items.
func (s *Service) ToDynamicContentViews(items []content.Content, typeDef *content.ContentTypeDef) []DynamicContentView {
	return s.ToDynamicContentViewsContext(context.Background(), items, typeDef)
}

func (s *Service) ToDynamicContentViewsContext(ctx context.Context, items []content.Content, typeDef *content.ContentTypeDef) []DynamicContentView {
	views := make([]DynamicContentView, len(items))
	authorIDs := make(map[uint]struct{})
	for i, c := range items {
		views[i] = s.ToDynamicContentViewContext(ctx, c, typeDef)
		if c.AuthorID > 0 {
			authorIDs[c.AuthorID] = struct{}{}
		}
	}

	if len(authorIDs) == 0 {
		return views
	}

	ids := make([]uint, 0, len(authorIDs))
	for id := range authorIDs {
		ids = append(ids, id)
	}

	var users []user.User
	if err := s.db.Select("id", "username", "display_name").Where("id IN ?", ids).Find(&users).Error; err != nil {
		return views
	}

	authorNames := make(map[uint]string, len(users))
	for _, u := range users {
		name := strings.TrimSpace(u.DisplayName)
		if name == "" {
			name = strings.TrimSpace(u.Username)
		}
		if name == "" {
			name = "-"
		}
		authorNames[u.ID] = name
	}

	for i := range views {
		if views[i].AuthorID == 0 {
			continue
		}
		if name, ok := authorNames[views[i].AuthorID]; ok {
			views[i].AuthorName = name
		}
	}

	// Fallback: if author_id points to a missing user (e.g. old/stale account),
	// show creator username from audit logs rather than "-".
	unresolvedByContentID := make(map[uint]int)
	unresolvedContentIDs := make([]uint, 0)
	for i := range views {
		if views[i].AuthorID == 0 || views[i].AuthorName != "-" {
			continue
		}
		unresolvedByContentID[views[i].ID] = i
		unresolvedContentIDs = append(unresolvedContentIDs, views[i].ID)
	}
	if len(unresolvedContentIDs) > 0 {
		actorNames := map[uint]string{}
		if s.audit != nil {
			actorNames, _ = s.audit.LatestUsernamesByResource(context.Background(), "create", typeDef.Name, unresolvedContentIDs)
		}
		for resourceID, username := range actorNames {
			idx, ok := unresolvedByContentID[resourceID]
			if !ok {
				continue
			}
			views[idx].AuthorName = username
		}
	}

	return views
}

// SetContentTaxonomiesTx writes a content item's taxonomy relationships inside
// the caller's transaction, typically the content save itself.
func (s *Service) SetContentTaxonomiesTx(ctx context.Context, tx *gorm.DB, contentID uint, allowedTypes []string, taxonomyIDs []uint) error {
	if s == nil || s.taxCommands == nil {
		return taxonomy.ErrCommandUnavailable
	}
	return s.taxCommands.SetContentTaxonomiesTx(ctx, tx, contentID, allowedTypes, taxonomyIDs)
}

func (s *Service) ValidateContentTaxonomiesContext(ctx context.Context, allowedTypes []string, taxonomyIDs []uint) error {
	if s == nil || s.taxCommands == nil {
		return taxonomy.ErrCommandUnavailable
	}
	return s.taxCommands.ValidateContentTaxonomies(ctx, allowedTypes, taxonomyIDs)
}

// ToTaxonomyItemViews converts taxonomy.Taxonomy slice to generic views.
func (s *Service) ToTaxonomyItemViews(items []taxonomy.Taxonomy) []TaxonomyItemView {
	views := make([]TaxonomyItemView, len(items))
	names := make(map[uint]string, len(items))
	for _, item := range items {
		names[item.ID] = item.Term.Name
	}
	for i, t := range items {
		views[i] = TaxonomyItemView{ID: t.ID, Name: t.Term.Name, Slug: t.Term.Slug, Description: t.Description}
		if t.ParentID != nil {
			views[i].ParentID = *t.ParentID
			views[i].ParentName = names[*t.ParentID]
		}
	}
	return views
}

// ==================== Taxonomy ====================

func (s *Service) ListTaxonomy(taxType string) ([]taxonomy.Taxonomy, error) {
	return s.ListTaxonomyContext(context.Background(), taxType)
}

func (s *Service) ListTaxonomyContext(ctx context.Context, taxType string) ([]taxonomy.Taxonomy, error) {
	return s.taxRepo.ListByTaxonomyContext(ctx, taxType)
}

// ListTaxonomyItemViews returns admin taxonomy rows with a live, batched count
// of active content references. The stable sort preserves the repository order
// for equal counts while putting the most-used terms first.
func (s *Service) ListTaxonomyItemViews(taxType string) ([]TaxonomyItemView, error) {
	return s.ListTaxonomyItemViewsContext(context.Background(), taxType)
}

func (s *Service) ListTaxonomyItemViewsContext(ctx context.Context, taxType string) ([]TaxonomyItemView, error) {
	items, err := s.ListTaxonomyContext(ctx, taxType)
	if err != nil {
		return nil, err
	}
	counts, err := s.taxRepo.ContentReferenceCountsContext(ctx, taxType)
	if err != nil {
		return nil, err
	}

	views := s.ToTaxonomyItemViews(items)
	applyTaxonomyReferenceCounts(views, counts)
	return views, nil
}

func applyTaxonomyReferenceCounts(views []TaxonomyItemView, counts map[uint]int64) {
	for i := range views {
		views[i].ReferenceCount = counts[views[i].ID]
	}
	sort.SliceStable(views, func(i, j int) bool {
		return views[i].ReferenceCount > views[j].ReferenceCount
	})
}

func (s *Service) CreateTaxonomyTerm(name, slug, taxType string) error {
	return s.CreateTaxonomyTermContext(context.Background(), name, slug, taxType)
}

func (s *Service) CreateTaxonomyTermContext(ctx context.Context, name, slug, taxType string) error {
	return s.CreateTaxonomyContext(ctx, &taxonomy.Taxonomy{Taxonomy: taxType, Term: taxonomy.Term{Name: name, Slug: slug}})
}

func (s *Service) CreateTaxonomyContext(ctx context.Context, item *taxonomy.Taxonomy) error {
	if s == nil || s.taxCommands == nil {
		return taxonomy.ErrCommandUnavailable
	}
	return s.taxCommands.Create(ctx, item)
}

func (s *Service) UpdateTaxonomyTerm(taxID uint, taxType, name, slug string) error {
	return s.UpdateTaxonomyTermContext(context.Background(), taxID, taxType, name, slug)
}

func (s *Service) UpdateTaxonomyTermContext(ctx context.Context, taxID uint, taxType, name, slug string) error {
	stored, err := s.taxRepo.GetTaxonomyContext(ctx, taxID)
	if err != nil || stored.Taxonomy != taxType {
		return gorm.ErrRecordNotFound
	}
	stored.Term.Name = name
	stored.Term.Slug = slug
	return s.UpdateTaxonomyContext(ctx, taxType, stored)
}

func (s *Service) UpdateTaxonomyContext(ctx context.Context, taxType string, item *taxonomy.Taxonomy) error {
	if s == nil || s.taxCommands == nil {
		return taxonomy.ErrCommandUnavailable
	}
	return s.taxCommands.Update(ctx, taxType, item)
}

func (s *Service) DeleteTaxonomyTerm(taxID uint, taxType string) error {
	return s.DeleteTaxonomyTermContext(context.Background(), taxID, taxType)
}

func (s *Service) DeleteTaxonomyTermContext(ctx context.Context, taxID uint, taxType string) error {
	if s == nil || s.taxCommands == nil {
		return taxonomy.ErrCommandUnavailable
	}
	return s.taxCommands.Delete(ctx, taxType, taxID)
}

func taxonomyMatchesType(item *taxonomy.Taxonomy, taxType string) bool {
	return item != nil && taxType != "" && item.Taxonomy == taxType
}

// ==================== Settings ====================

var settingLabelMap = map[string]string{
	"footer_text":         "Footer Text",
	"company_name":        "Company Name",
	"company_description": "Company Description",
	"company_email":       "Company Email",
	"company_phone":       "Company Phone",
	"company_whatsapp":    "WhatsApp",
	"company_address":     "Company Address",
	"company_hours":       "Business Hours",
	"company_year":        "Company Year",
	"social_facebook":     "Facebook Link",
	"social_x":            "X / Twitter Link",
	"social_youtube":      "YouTube Link",
	"social_linkedin":     "LinkedIn Link",
	"social_wechat":       "WeChat Link or QR Code URL",
}

var settingDescriptionMap = map[string]string{
	"demo_imported": "help.demo_imported",
}

func (s *Service) settingDisplayLabel(key, lang string) string {
	if def, ok := option.SystemDefinition(key); ok {
		if def.LabelKey != "" {
			return adminT(lang, def.LabelKey)
		}
		if def.Label != "" {
			return def.Label
		}
	}
	if label, ok := settingLabelMap[key]; ok {
		return adminT(lang, label)
	}

	switch {
	case strings.HasPrefix(key, "demo_imported_"):
		themeSlug := strings.TrimPrefix(key, "demo_imported_")
		return adminT(lang, "field.demo_imported_status", s.humanizeSettingKey(themeSlug))
	case strings.HasPrefix(key, "plugin_active_"):
		pluginName := strings.TrimPrefix(key, "plugin_active_")
		return adminT(lang, "field.plugin_active_status", s.humanizeSettingKey(pluginName))
	default:
		return s.humanizeSettingKey(key)
	}
}

func (s *Service) settingDescription(key string) string {
	if def, ok := option.SystemDefinition(key); ok {
		return def.DescriptionKey
	}
	if desc, ok := settingDescriptionMap[key]; ok {
		return desc
	}
	if strings.HasPrefix(key, "demo_imported_") {
		return settingDescriptionMap["demo_imported"]
	}
	return ""
}

func (s *Service) isSettingReadOnly(key string) bool {
	if def, ok := option.SystemDefinition(key); ok {
		return def.ReadOnly
	}
	// Plugins are switched on the plugins page, which checks plugin.update
	// and the active theme's dependencies; the settings form only shows the
	// state.
	if strings.HasPrefix(key, "demo_imported_") || strings.HasPrefix(key, "plugin_active_") {
		return true
	}
	return false
}

// coreOwnedOption reports options the generic settings save must not create
// or overwrite through new_key: core's system settings (active_theme among
// them), plugin activation and demo import flags, and developer mode, which
// only its own endpoint writes, each user's notice dismissals, which only
// the notice center writes, and the roles that must use two-step
// verification, which only the account security page writes after a code.
func coreOwnedOption(key string) bool {
	return option.IsSystemSetting(key) ||
		strings.HasPrefix(key, "plugin_active_") ||
		strings.HasPrefix(key, "demo_imported_") ||
		strings.HasPrefix(key, noticeDismissedOptionPrefix) ||
		key == OptionSecondFactorRoles ||
		key == extension.OptionDeveloperMode
}

func (s *Service) humanizeSettingKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return "Unnamed Setting"
	}

	normalized := strings.NewReplacer("_", " ", "-", " ").Replace(key)
	parts := strings.Fields(normalized)
	if len(parts) == 0 {
		return key
	}

	for i, p := range parts {
		lower := strings.ToLower(p)
		switch lower {
		case "id":
			parts[i] = "ID"
		case "url":
			parts[i] = "URL"
		case "api":
			parts[i] = "API"
		case "seo":
			parts[i] = "SEO"
		case "cms":
			parts[i] = "CMS"
		case "ip":
			parts[i] = "IP"
		case "db":
			parts[i] = "DB"
		case "cdn":
			parts[i] = "CDN"
		case "oauth":
			parts[i] = "OAuth"
		default:
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}

	return strings.Join(parts, " ")
}

// isCoreOrSystemSetting returns true if the key should be shown on the
// site-wide Settings page (core keys + system-managed keys such as
// demo_imported_* and plugin_active_*).
func isCoreOrSystemSetting(key string) bool {
	if option.IsSystemSetting(key) {
		return true
	}
	if strings.HasPrefix(key, "demo_imported_") ||
		strings.HasPrefix(key, "plugin_active_") {
		return true
	}
	return false
}

func (s *Service) AdminLanguage() string {
	if s.options == nil {
		return defaultAdminLanguage
	}
	return normalizeAdminLanguage(s.options.GetDefault("admin_language", defaultAdminLanguage))
}

func (s *Service) GetAllSettings(lang string) []SettingItemView {
	lang = normalizeAdminLanguage(lang)
	var opts []option.Option
	s.db.Order("name ASC").Find(&opts)

	// Ensure essential keys always appear even if missing from DB.
	essentialDefaults := option.SystemDefaults()
	if _, ok := essentialDefaults["site_timezone"]; ok {
		essentialDefaults["site_timezone"] = s.defaultSiteTimezone()
	}
	if _, ok := essentialDefaults["admin_language"]; ok {
		essentialDefaults["admin_language"] = defaultAdminLanguage
	}
	existing := make(map[string]bool, len(opts))
	for _, o := range opts {
		existing[o.Name] = true
	}
	for key, value := range essentialDefaults {
		if !existing[key] {
			opts = append(opts, option.Option{Name: key, Value: value})
		}
	}

	var views []SettingItemView
	for _, o := range opts {
		if !isCoreOrSystemSetting(o.Name) {
			continue
		}
		desc := s.settingDescription(o.Name)
		if desc != "" {
			desc = adminT(lang, desc)
		}
		views = append(views, SettingItemView{
			Key:         o.Name,
			Label:       s.settingDisplayLabel(o.Name, lang),
			Description: desc,
			ReadOnly:    s.isSettingReadOnly(o.Name),
			Value:       o.Value,
			Group:       settingGroup(o.Name),
			InputType:   settingInputType(o.Name),
			Options:     s.settingOptions(o.Name, lang),
		})
	}
	definitionOrder := make(map[string]int)
	for index, definition := range option.AllSystemDefinitions() {
		definitionOrder[definition.Key] = index
	}
	sort.SliceStable(views, func(i, j int) bool {
		left, leftKnown := definitionOrder[views[i].Key]
		right, rightKnown := definitionOrder[views[j].Key]
		if leftKnown && rightKnown {
			return left < right
		}
		if leftKnown != rightKnown {
			return leftKnown
		}
		return views[i].Key < views[j].Key
	})
	return views
}

func settingGroup(key string) string {
	if def, ok := option.SystemDefinition(key); ok && def.Section != "" {
		return def.Section
	}
	return "site"
}

func settingInputType(key string) string {
	if def, ok := option.SystemDefinition(key); ok && def.InputType != "" {
		return def.InputType
	}
	return "text"
}

func (s *Service) settingOptions(key, lang string) []SettingOptionView {
	if key == "admin_language" {
		return adminSupportedLanguages()
	}
	if key == "site_timezone" {
		return supportedTimezones()
	}
	if key == option.KeyNewUserDefaultRole {
		var result []SettingOptionView
		for _, role := range s.rbac.AllRoles() {
			if user.IsAllowedPublicRegistrationRole(s.rbac, role.Name) {
				result = append(result, SettingOptionView{Value: role.Name, Label: adminT(lang, "role."+role.Name)})
			}
		}
		sort.Slice(result, func(i, j int) bool { return result[i].Value < result[j].Value })
		return result
	}
	return nil
}

func (s *Service) IsValidSystemSettingValue(key, value string) bool {
	if key == option.KeyNewUserDefaultRole {
		return user.IsAllowedPublicRegistrationRole(s.rbac, strings.TrimSpace(value))
	}
	return true
}

func (s *Service) MailSettings(lang string) MailSettingsView {
	cfg := config.MailConfig{}
	if s.mailer != nil {
		cfg = s.mailer.Config()
	} else if s.config != nil {
		cfg = s.config.Mail
	}
	adminEmail := ""
	if s.options != nil {
		adminEmail = strings.TrimSpace(s.options.Get("admin_email"))
	}
	recipients := adminEmail
	notify := true
	if s.options != nil {
		if v := strings.TrimSpace(s.options.Get("mail.notify_contact_message")); v != "" {
			notify = v == "1"
		}
		if v := strings.TrimSpace(s.options.Get("mail.notify_contact_message_recipients")); v != "" {
			recipients = v
		}
	}
	testRecipient := firstRecipient(recipients)
	if testRecipient == "" {
		testRecipient = adminEmail
	}
	return MailSettingsView{
		Driver:                   coreMail.NormalizeDriver(cfg.Driver),
		DriverOptions:            mailDriverOptions(lang),
		Enabled:                  cfg.Enabled,
		Host:                     cfg.Host,
		Port:                     cfg.Port,
		Encryption:               normalizeMailEncryption(cfg.Encryption),
		EncryptionOptions:        mailEncryptionOptions(lang),
		Username:                 cfg.Username,
		HasMailKey:               cfg.MailKey != "",
		FromEmail:                cfg.FromEmail,
		FromName:                 cfg.FromName,
		ReplyTo:                  cfg.ReplyTo,
		TimeoutSeconds:           cfg.TimeoutSeconds,
		ContactMessageNotify:     notify,
		ContactMessageRecipients: recipients,
		DefaultContactRecipients: adminEmail,
		TestRecipient:            testRecipient,
	}
}

func mailEncryptionOptions(lang string) []SettingOptionView {
	return []SettingOptionView{
		{Value: coreMail.EncryptionStartTLS, Label: adminT(lang, "mail.encryption.starttls")},
		{Value: coreMail.EncryptionSSL, Label: adminT(lang, "mail.encryption.ssl")},
		{Value: coreMail.EncryptionNone, Label: adminT(lang, "mail.encryption.none")},
	}
}

func mailDriverOptions(lang string) []SettingOptionView {
	return []SettingOptionView{
		{Value: coreMail.DriverGoMail, Label: adminT(lang, "mail.driver.go_mail")},
		{Value: coreMail.DriverStdlib, Label: adminT(lang, "mail.driver.stdlib")},
	}
}

func (s *Service) UpdateMailSettings(form map[string]string) error {
	if s.config == nil || s.configPath == "" {
		return fmt.Errorf("site config is not available")
	}
	cfg := s.config.Mail
	cfg.Driver = coreMail.NormalizeDriver(form["driver"])
	cfg.Enabled = form["enabled"] == "1"
	cfg.Host = strings.TrimSpace(form["host"])
	cfg.Port = parseIntDefault(form["port"], cfg.Port)
	if cfg.Port <= 0 {
		cfg.Port = 587
	}
	cfg.Encryption = normalizeMailEncryption(form["encryption"])
	cfg.Username = strings.TrimSpace(form["username"])
	if form["clear_mail_key"] == "1" {
		cfg.MailKey = ""
	} else if key := strings.TrimSpace(form["mail_key"]); key != "" {
		cfg.MailKey = key
	}
	cfg.FromEmail = strings.TrimSpace(form["from_email"])
	cfg.FromName = strings.TrimSpace(form["from_name"])
	cfg.ReplyTo = strings.TrimSpace(form["reply_to"])
	cfg.TimeoutSeconds = parseIntDefault(form["timeout_seconds"], cfg.TimeoutSeconds)
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = 10
	}
	if cfg.TimeoutSeconds > 120 {
		cfg.TimeoutSeconds = 120
	}
	if cfg.Enabled {
		if err := validateMailAddresses(cfg.FromEmail, cfg.ReplyTo, form["contact_message_recipients"]); err != nil {
			return err
		}
	}
	// The running configuration changes only once the file is written, so a
	// failed save cannot reach the file through a later one.
	next := *s.config
	next.Mail = cfg
	if err := config.Save(s.configPath, &next); err != nil {
		return err
	}
	s.config.Mail = cfg
	if s.mailer != nil {
		s.mailer.SetConfig(cfg)
	}
	if s.options != nil {
		notify := "0"
		if form["contact_message_notify"] == "1" {
			notify = "1"
		}
		if err := s.options.SetMany(map[string]string{
			"mail.notify_contact_message":            notify,
			"mail.notify_contact_message_recipients": strings.TrimSpace(form["contact_message_recipients"]),
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) SendTestMail(ctx context.Context, recipient string) error {
	if s.mailer == nil {
		return fmt.Errorf("mail service is not available")
	}
	recipient = strings.TrimSpace(recipient)
	if recipient == "" {
		return fmt.Errorf("recipient email is required")
	}
	if _, err := stdmail.ParseAddress(recipient); err != nil {
		return fmt.Errorf("invalid recipient email: %w", err)
	}
	site := s.SiteName()
	return s.mailer.Send(ctx, coreMail.Message{
		To:      []string{recipient},
		Subject: fmt.Sprintf("[%s] GoPress test email", site),
		Text:    fmt.Sprintf("This is a test email from %s.\n\nIf you received it, the GoPress mail settings are working.", site),
	})
}

func validateMailAddresses(fromEmail, replyTo, recipients string) error {
	if strings.TrimSpace(fromEmail) == "" {
		return fmt.Errorf("from email is required")
	}
	if _, err := stdmail.ParseAddress(fromEmail); err != nil {
		return fmt.Errorf("invalid from email: %w", err)
	}
	if strings.TrimSpace(replyTo) != "" {
		if _, err := stdmail.ParseAddress(replyTo); err != nil {
			return fmt.Errorf("invalid reply-to email: %w", err)
		}
	}
	if strings.TrimSpace(recipients) != "" {
		if _, err := stdmail.ParseAddressList(recipients); err != nil {
			return fmt.Errorf("invalid notification recipients: %w", err)
		}
	}
	return nil
}

func normalizeMailEncryption(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case coreMail.EncryptionNone:
		return coreMail.EncryptionNone
	case coreMail.EncryptionSSL, "tls":
		return coreMail.EncryptionSSL
	default:
		return coreMail.EncryptionStartTLS
	}
}

func parseIntDefault(value string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return fallback
	}
	return n
}

func firstRecipient(value string) string {
	for _, part := range strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	}) {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (s *Service) defaultSiteTimezone() string {
	if s == nil {
		return config.DefaultTimezoneName()
	}
	if tz := strings.TrimSpace(s.siteTimezone); tz != "" {
		return tz
	}
	return config.DefaultTimezoneName()
}

func (s *Service) SiteTimezone() string {
	if s == nil {
		return config.DefaultTimezoneName()
	}
	if s.options != nil {
		if tz := strings.TrimSpace(s.options.Get("site_timezone")); tz != "" && config.IsValidTimezone(tz) {
			return tz
		}
	}
	if tz := strings.TrimSpace(s.siteTimezone); tz != "" && config.IsValidTimezone(tz) {
		return tz
	}
	return config.DefaultTimezoneName()
}

func (s *Service) SiteLocation() *time.Location {
	loc, _ := config.LoadTimezone(s.SiteTimezone())
	return loc
}

func (s *Service) ParseAdminDateTimeInput(value string) (time.Time, error) {
	t, err := time.ParseInLocation("2006-01-02T15:04", value, s.SiteLocation())
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func (s *Service) FormatAdminDateTime(t time.Time) string {
	return t.In(s.SiteLocation()).Format("2006-01-02 15:04")
}

func (s *Service) FormatAdminDateTimeInput(t time.Time) string {
	return t.In(s.SiteLocation()).Format("2006-01-02T15:04")
}

// UpdateSettings writes all values in one transaction: either every one is
// saved or none is.
func (s *Service) UpdateSettings(values map[string]string) error {
	return s.options.SetMany(values)
}

// SyncSiteIcon generates public/favicon.ico from the uploaded image selected
// in the site_icon setting. Clearing the setting removes the generated file.
func (s *Service) SyncSiteIcon(publicURL string) error {
	outputPath := filepath.Join(s.sitePublicDir, "favicon.ico")
	publicURL = strings.TrimSpace(publicURL)
	if publicURL == "" {
		if err := os.Remove(outputPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if strings.HasPrefix(publicURL, "/uploads/") {
		publicURL = "/static" + publicURL
	}

	sourcePath, ok := s.mediaDiskPath(publicURL)
	if !ok {
		return fmt.Errorf("site icon must be an uploaded image")
	}
	return coreMedia.GenerateFaviconICO(sourcePath, outputPath)
}

// GetOption returns a single option value by key.
func (s *Service) GetOption(key string) string {
	return s.options.Get(key)
}

// GetAllOptions returns all options as a map.
func (s *Service) GetAllOptions() map[string]string {
	return s.options.All()
}

// ==================== Media ====================

func (s *Service) UploadFile(file *multipart.FileHeader, userID uint) (*coreMedia.Media, error) {
	maxSize := int64(s.config.CMS.UploadMaxSizeMB) * 1024 * 1024
	if file.Size > maxSize {
		return nil, fmt.Errorf("file size exceeds limit (%d MB)", s.config.CMS.UploadMaxSizeMB)
	}

	ext := strings.ToLower(filepath.Ext(file.Filename))
	allowedExts := map[string]bool{
		".jpg": true, ".jpeg": true, ".png": true, ".gif": true,
		".webp": true, ".svg": true, ".pdf": true, ".doc": true,
		".docx": true, ".xls": true, ".xlsx": true,
	}
	if !allowedExts[ext] {
		return nil, fmt.Errorf("unsupported file type: %s", ext)
	}

	filename := randomFilename(ext)
	dateDir := time.Now().Format("2006/01")
	uploadPath := filepath.Join(s.config.CMS.UploadDir, dateDir)
	if err := os.MkdirAll(uploadPath, 0755); err != nil {
		return nil, fmt.Errorf("failed to create upload directory: %w", err)
	}

	fullPath := filepath.Join(uploadPath, filename)
	src, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer src.Close()

	dst, err := os.Create(fullPath)
	if err != nil {
		return nil, err
	}

	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return nil, err
	}
	if err := dst.Close(); err != nil {
		return nil, err
	}

	urlPath := fmt.Sprintf("/static/uploads/%s/%s", dateDir, filename)
	mimeType := detectMimeType(fullPath, file.Header.Get("Content-Type"))
	width, height := 0, 0
	if isResizableMime(mimeType) {
		if w, h, err := coreMedia.GetImageDimensions(fullPath); err == nil {
			width, height = w, h
		}
	}
	media := &coreMedia.Media{
		Filename:     filename,
		OriginalName: file.Filename,
		MimeType:     mimeType,
		Size:         file.Size,
		Path:         urlPath,
		Width:        width,
		Height:       height,
		UploadedBy:   userID,
	}
	if err := s.mediaRepo.Create(media); err != nil {
		os.Remove(fullPath)
		return nil, err
	}
	if width > 0 && height > 0 && isResizableMime(mimeType) {
		if err := s.generateAndStoreVariants(media, fullPath, true); err != nil {
			// Variants are an optimization layer. Keep the uploaded original even
			// when derivative generation fails, so content editing is not blocked.
			fmt.Printf("warning: failed to generate variants for %s: %v\n", media.Path, err)
		}
	}
	return media, nil
}

func (s *Service) DeleteMediaFile(id uint) error {
	media, err := s.mediaRepo.FindByID(id)
	if err != nil {
		return err
	}
	variants, _ := s.mediaRepo.ListVariants(id)
	// Convert URL path back to physical path using config.UploadDir
	// URL is /static/uploads/{dateDir}/{file}, strip prefix to get relative path
	if filePath, ok := s.mediaDiskPath(media.Path); ok {
		os.Remove(filePath)
	}
	for _, v := range variants {
		if path, ok := s.mediaDiskPath(v.Path); ok {
			os.Remove(path)
		}
	}
	_ = s.mediaRepo.DeleteVariants(id)
	return s.mediaRepo.Delete(id)
}

// RegenerateMediaVariants rebuilds responsive image derivatives for existing media.
func (s *Service) RegenerateMediaVariants(force bool) (int, int, error) {
	items, err := s.mediaRepo.ListAllImages()
	if err != nil {
		return 0, 0, err
	}
	okCount, failCount := 0, 0
	canGenerateWebP := coreMedia.WebPEncoderAvailable()
	for i := range items {
		m := &items[i]
		if !isResizableMime(m.MimeType) {
			continue
		}
		if !force {
			if variants, err := s.mediaRepo.ListVariants(m.ID); err == nil && mediaVariantsComplete(m, variants, canGenerateWebP) {
				continue
			}
		}
		fullPath, ok := s.mediaDiskPath(m.Path)
		if !ok {
			failCount++
			continue
		}
		if _, err := os.Stat(fullPath); err != nil {
			failCount++
			continue
		}
		if err := s.generateAndStoreVariants(m, fullPath, force); err != nil {
			failCount++
			continue
		}
		okCount++
	}
	return okCount, failCount, nil
}

// StartMediaVariantRegeneration starts a rebuild task in the background.
func (s *Service) StartMediaVariantRegeneration(force bool) (MediaVariantJob, bool) {
	s.mediaVariantJobMu.Lock()
	if s.mediaVariantJob.Running {
		job := s.mediaVariantJob
		s.mediaVariantJobMu.Unlock()
		return job, false
	}
	s.mediaVariantJob = MediaVariantJob{
		Running:   true,
		Force:     force,
		StartedAt: time.Now(),
	}
	job := s.mediaVariantJob
	s.mediaVariantJobMu.Unlock()

	go func() {
		okCount, failCount, err := s.RegenerateMediaVariants(force)
		s.mediaVariantJobMu.Lock()
		defer s.mediaVariantJobMu.Unlock()
		s.mediaVariantJob.Running = false
		s.mediaVariantJob.Completed = true
		s.mediaVariantJob.OKCount = okCount
		s.mediaVariantJob.FailCount = failCount
		s.mediaVariantJob.FinishedAt = time.Now()
		if err != nil {
			s.mediaVariantJob.Error = err.Error()
		} else {
			s.mediaVariantJob.Error = ""
		}
	}()

	return job, true
}

// MediaVariantJobStatus returns the latest media variant rebuild task status.
func (s *Service) MediaVariantJobStatus() MediaVariantJob {
	s.mediaVariantJobMu.Lock()
	defer s.mediaVariantJobMu.Unlock()
	return s.mediaVariantJob
}

func (s *Service) generateAndStoreVariants(media *coreMedia.Media, fullPath string, force bool) error {
	if force {
		variants, _ := s.mediaRepo.ListVariants(media.ID)
		for _, v := range variants {
			if path, ok := s.mediaDiskPath(v.Path); ok {
				os.Remove(path)
			}
		}
		_ = s.mediaRepo.DeleteVariants(media.ID)
	}
	if media.Width == 0 || media.Height == 0 {
		if w, h, err := coreMedia.GetImageDimensions(fullPath); err == nil {
			media.Width, media.Height = w, h
			_ = s.mediaRepo.UpdateDimensions(media.ID, w, h)
		}
	}
	variants, err := coreMedia.GenerateResponsiveVariants(fullPath, media.Path, media.ID)
	if err != nil {
		return err
	}
	for i := range variants {
		if err := s.mediaRepo.UpsertVariant(&variants[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) mediaDiskPath(publicPath string) (string, bool) {
	relPath := strings.TrimPrefix(publicPath, "/static/uploads/")
	if relPath == publicPath || relPath == "" {
		return "", false
	}
	base, err := filepath.Abs(s.config.CMS.UploadDir)
	if err != nil {
		return "", false
	}
	fullPath, err := filepath.Abs(filepath.Join(s.config.CMS.UploadDir, relPath))
	if err != nil {
		return "", false
	}
	if fullPath != base && !strings.HasPrefix(fullPath, base+string(os.PathSeparator)) {
		return "", false
	}
	return fullPath, true
}

func detectMimeType(path, fallback string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	}
	f, err := os.Open(path)
	if err != nil {
		if fallback != "" {
			return fallback
		}
		return "application/octet-stream"
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	if n > 0 {
		detected := http.DetectContentType(buf[:n])
		if detected != "application/octet-stream" {
			return detected
		}
	}
	if fallback != "" {
		return fallback
	}
	return "application/octet-stream"
}

func isResizableMime(mimeType string) bool {
	return mimeType == "image/jpeg" || mimeType == "image/png"
}

func mediaVariantsComplete(media *coreMedia.Media, variants []coreMedia.MediaVariant, requireWebP bool) bool {
	if len(variants) == 0 {
		return false
	}
	if !requireWebP {
		return true
	}
	if media == nil || media.Width <= 0 {
		return false
	}
	for _, v := range variants {
		if v.Format == "webp" && v.Name == "full" && v.Width >= media.Width {
			return true
		}
	}
	return false
}

// UpdateMediaMeta updates SEO metadata for a media item.
func (s *Service) UpdateMediaMeta(id uint, altText, title, caption string) error {
	return s.mediaRepo.UpdateMeta(id, altText, title, caption)
}

// ==================== Audit ====================

func (s *Service) LogAction(userID uint, username, action, resource string, resourceID uint, details, ip string) {
	s.LogActionContext(context.Background(), userID, username, action, resource, resourceID, details, ip)
}

func (s *Service) LogActionContext(ctx context.Context, userID uint, username, action, resource string, resourceID uint, details, ip string) {
	if s == nil || s.audit == nil {
		return
	}
	entry := &audit.Event{
		UserID:     userID,
		Username:   username,
		Action:     action,
		Resource:   resource,
		ResourceID: resourceID,
		Details:    details,
		IPAddress:  ip,
	}
	_ = s.audit.Record(ctx, entry)
}

func (s *Service) ListRecentAuditLogs(limit int) []AuditLog {
	if s == nil || s.audit == nil {
		return nil
	}
	items, err := s.audit.ListRecent(context.Background(), limit)
	if err != nil {
		return nil
	}
	return items
}

// ==================== Dashboard ====================

func (s *Service) GetDashboardStats() *DashboardStats {
	stats := &DashboardStats{}

	allTypes := s.registry.AllTypes()
	sort.Slice(allTypes, func(i, j int) bool {
		if allTypes[i].MenuOrder != allTypes[j].MenuOrder {
			return allTypes[i].MenuOrder < allTypes[j].MenuOrder
		}
		return allTypes[i].Name < allTypes[j].Name
	})

	for _, typeDef := range allTypes {
		var count int64
		s.db.Model(&content.Content{}).Where("type = ? AND deleted_at IS NULL", typeDef.Name).Count(&count)
		stats.ContentStats = append(stats.ContentStats, ContentTypeStats{
			TypeDef: typeDef,
			Count:   count,
		})
	}

	s.db.Model(&user.User{}).Count(&stats.UserCount)
	s.db.Model(&coreMedia.Media{}).Count(&stats.MediaCount)

	return stats
}

// ==================== Users ====================

func (s *Service) GetRoles() []string {
	return []string{user.RoleSuperAdmin, user.RoleEditor, user.RoleAuthor, user.RoleContributor, user.RoleSubscriber}
}

// ==================== Helpers ====================

func randomFilename(ext string) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x%s", b, ext)
}

// AdminSlug computes the admin URL slug for a content type or taxonomy name.
func AdminSlug(name string) string {
	slug := strings.ReplaceAll(name, "_", "-")
	if strings.HasSuffix(slug, "y") && !strings.HasSuffix(slug, "ey") {
		return slug[:len(slug)-1] + "ies"
	}
	if strings.HasSuffix(slug, "s") || strings.HasSuffix(slug, "x") ||
		strings.HasSuffix(slug, "ch") || strings.HasSuffix(slug, "sh") {
		return slug + "es"
	}
	return slug + "s"
}
