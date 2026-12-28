// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package admin

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/hook"
	"github.com/0xmattg/go-press/core/rewrite"
	"github.com/0xmattg/go-press/core/taxonomy"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// getContentType reads the content type from the gin context (set by middleware).
func (h *Handler) getContentType(c *gin.Context) (*content.ContentTypeDef, string) {
	typeName := c.GetString("content_type")
	typeDef := h.registry.GetType(typeName)
	return typeDef, typeName
}

// listFilterQuery returns the request's query string with flash params stripped,
// so it can be round-tripped through edit forms — letting users return to the
// same filter tab (e.g. ?lang=zh) after saving instead of dropping back to the
// default list.
//
// Returned as template.URL so html/template won't percent-encode "=" / "&" when
// the value is interpolated inside an href query string.
func listFilterQuery(c *gin.Context) template.URL {
	q := c.Request.URL.Query()
	q.Del("success")
	q.Del("error")
	return template.URL(q.Encode())
}

// listURLWithFilter joins the list path with the preserved filter query.
func listURLWithFilter(slug string, filterQuery template.URL) template.URL {
	url := "/admin/" + slug
	if filterQuery != "" {
		url += "?" + string(filterQuery)
	}
	return template.URL(url)
}

// listRedirectURL builds a list-page redirect that preserves the filter and
// appends a success/error flash param. Returns a plain string for c.Redirect.
func listRedirectURL(slug string, filterQuery template.URL, flashKey, flashValue string) string {
	u := "/admin/" + slug
	sep := "?"
	if filterQuery != "" {
		u += "?" + string(filterQuery)
		sep = "&"
	}
	u += sep + flashKey + "=" + url.QueryEscape(flashValue)
	return u
}

// runAdminContentSaved runs extension-owned field persistence and turns any
// errors reported through gin.Context into a regular handler error. The hook
// signature stays generic and backward compatible while save failures can no
// longer be mistaken for a successful content update.
func runAdminContentSaved(hooks *hook.Bus, c *gin.Context, item *content.Content) error {
	if hooks == nil {
		return nil
	}
	before := len(c.Errors)
	hooks.DoAction(context.Background(), hook.AdminContentSaved, c, item)
	if len(c.Errors) <= before {
		return nil
	}
	reported := make([]error, 0, len(c.Errors)-before)
	for _, ginErr := range c.Errors[before:] {
		reported = append(reported, ginErr.Err)
	}
	return errors.Join(reported...)
}

func cleanListQuery(c *gin.Context, dropPage bool) url.Values {
	q := c.Request.URL.Query()
	q.Del("success")
	q.Del("error")
	q.Del("screen_options")
	q.Del("columns")
	q.Del("per_page")
	if dropPage {
		q.Del("page")
	}
	return q
}

func cleanListQueryString(c *gin.Context, dropPage bool) string {
	return cleanListQuery(c, dropPage).Encode()
}

func redirectToCleanList(c *gin.Context, slug string) {
	q := cleanListQueryString(c, true)
	target := "/admin/" + slug
	if q != "" {
		target += "?" + q
	}
	c.Redirect(http.StatusFound, target)
}

func hiddenInputsFromQuery(q url.Values) []AdminHiddenInput {
	return hiddenInputsFromQueryExcept(q, nil)
}

func hiddenInputsFromQueryExcept(q url.Values, omit map[string]bool) []AdminHiddenInput {
	var inputs []AdminHiddenInput
	for key, values := range q {
		if key == "" {
			continue
		}
		if omit != nil && omit[key] {
			continue
		}
		for _, value := range values {
			inputs = append(inputs, AdminHiddenInput{Name: key, Value: value})
		}
	}
	return inputs
}

func parseAdminPage(c *gin.Context) int {
	page, err := strconv.Atoi(c.Query("page"))
	if err != nil || page < 1 {
		return 1
	}
	return page
}

func (h *Handler) contentListColumns(lang string, typeName string, typeDef *content.ContentTypeDef, taxDefs []*content.TaxonomyDef) []AdminListColumn {
	columns := []AdminListColumn{
		{Key: "title", Label: adminT(lang, "content.title")},
		{Key: "status", Label: adminT(lang, "content.status")},
	}
	if hasSupport(typeDef.Supports, "sort_order") {
		columns = append(columns, AdminListColumn{Key: "sort_order", Label: adminT(lang, "content.sort_order")})
	}
	columns = append(columns, AdminListColumn{Key: "author", Label: adminT(lang, "content.author")})
	for _, field := range typeDef.MetaFields {
		columns = append(columns, AdminListColumn{
			Key:   "meta:" + field.Key,
			Label: h.metaFieldLabel(lang, typeName, field.Key, field.Label),
		})
	}
	for _, tax := range taxDefs {
		columns = append(columns, AdminListColumn{
			Key:   "tax:" + tax.Name,
			Label: adminTaxonomyLabel(lang, tax.Name, tax.Label),
		})
	}
	if hasSupport(typeDef.Supports, "publish_date") {
		columns = append(columns, AdminListColumn{Key: "published_at", Label: adminT(lang, "content.publish_at")})
	} else {
		columns = append(columns, AdminListColumn{Key: "created_at", Label: adminT(lang, "content.created_at")})
	}
	columns = append(columns,
		AdminListColumn{Key: "updated_at", Label: adminT(lang, "content.updated_at")},
		AdminListColumn{Key: "actions", Label: adminT(lang, "field.actions")},
	)
	return columns
}

func contentListDateField(typeDef *content.ContentTypeDef) string {
	if hasSupport(typeDef.Supports, "publish_date") {
		return "published_at"
	}
	return "created_at"
}

func contentListFilterTaxonomy(taxDefs []*content.TaxonomyDef) *content.TaxonomyDef {
	if len(taxDefs) == 0 {
		return nil
	}
	for _, tax := range taxDefs {
		if tax.Hierarchical {
			return tax
		}
	}
	return taxDefs[0]
}

func monthOptionLabel(lang, value string) string {
	t, err := time.Parse("2006-01", value)
	if err != nil {
		return value
	}
	if strings.HasPrefix(lang, "zh") {
		return fmt.Sprintf("%d年 %d月", t.Year(), int(t.Month()))
	}
	return t.Format("January 2006")
}

func (h *Handler) contentListFilters(c *gin.Context, slug string, typeName string, dateField string, taxDef *content.TaxonomyDef) AdminContentListFilters {
	lang := h.svc.AdminLanguage()
	selectedDate := strings.TrimSpace(c.Query("date"))
	filters := AdminContentListFilters{
		ActionURL: "/admin/" + slug,
		DateOptions: []AdminListFilterOption{{
			Value:    "",
			Label:    adminT(lang, "screen.all_dates"),
			Selected: selectedDate == "",
		}},
	}
	if months, err := h.svc.ListContentMonthsScoped(c, typeName, dateField); err == nil {
		for _, month := range months {
			filters.DateOptions = append(filters.DateOptions, AdminListFilterOption{
				Value:    month,
				Label:    monthOptionLabel(lang, month),
				Selected: selectedDate == month,
			})
		}
	}

	if taxDef != nil {
		selectedTerm := strings.TrimSpace(c.Query("term"))
		filters.TaxonomyLabel = adminT(lang, "screen.all_categories")
		if taxDef.LabelPlural != "" {
			filters.TaxonomyLabel = adminT(lang, "screen.all_taxonomy", adminTaxonomyLabel(lang, taxDef.Name, taxDef.LabelPlural))
		}
		filters.TaxonomyOptions = append(filters.TaxonomyOptions, AdminListFilterOption{
			Value:    "",
			Label:    filters.TaxonomyLabel,
			Selected: selectedTerm == "",
		})
		if items, err := h.svc.ListTaxonomyContext(taxonomy.RequestContext(c), taxDef.Name); err == nil {
			for _, item := range h.svc.ToTaxonomyItemViews(items) {
				filters.TaxonomyOptions = append(filters.TaxonomyOptions, AdminListFilterOption{
					Value:    item.Slug,
					Label:    item.Name,
					Selected: selectedTerm == item.Slug,
				})
			}
		}
	}

	return filters
}

func buildAdminPagination(c *gin.Context, result *content.PaginatedResult) AdminPaginationView {
	totalPages := result.TotalPages
	if totalPages < 1 {
		totalPages = 1
	}
	page := result.Page
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}

	buildURL := func(targetPage int) string {
		if targetPage < 1 {
			targetPage = 1
		}
		if targetPage > totalPages {
			targetPage = totalPages
		}
		q := cleanListQuery(c, false)
		q.Set("page", strconv.Itoa(targetPage))
		path := c.Request.URL.Path
		if enc := q.Encode(); enc != "" {
			return path + "?" + enc
		}
		return path
	}

	var from, to int64
	if result.Total > 0 && len(result.Items) > 0 {
		from = int64((page-1)*result.PerPage) + 1
		to = from + int64(len(result.Items)) - 1
	}

	return AdminPaginationView{
		Total:      result.Total,
		Page:       page,
		PerPage:    result.PerPage,
		TotalPages: totalPages,
		From:       from,
		To:         to,
		Offset:     (page - 1) * result.PerPage,
		FirstURL:   buildURL(1),
		PrevURL:    buildURL(page - 1),
		NextURL:    buildURL(page + 1),
		LastURL:    buildURL(totalPages),
	}
}

func (h *Handler) resolveCurrentAdminUserID(c *gin.Context) uint {
	var userID uint
	if uid, exists := c.Get("admin_user_id"); exists {
		switch v := uid.(type) {
		case uint:
			userID = v
		case uint64:
			userID = uint(v)
		case uint32:
			userID = uint(v)
		case int:
			if v > 0 {
				userID = uint(v)
			}
		case int64:
			if v > 0 {
				userID = uint(v)
			}
		case int32:
			if v > 0 {
				userID = uint(v)
			}
		case string:
			if parsed, err := strconv.ParseUint(v, 10, 32); err == nil {
				userID = uint(parsed)
			}
		}
	}

	if userID > 0 {
		if _, err := h.svc.userRepo.FindByID(userID); err == nil {
			return userID
		}
	}

	username := c.GetString("admin_username")
	if username != "" {
		if u, err := h.svc.userRepo.FindByUsername(username); err == nil {
			return u.ID
		}
	}

	return 0
}

// ==================== Content List ====================

func (h *Handler) ContentList(c *gin.Context) {
	typeDef, typeName := h.getContentType(c)
	if typeDef == nil {
		c.String(http.StatusNotFound, "Unknown content type")
		return
	}
	if !h.checkPermission(c, typeName, "read") {
		return
	}

	orderField := "created_at"
	orderDir := "DESC"
	if hasSupport(typeDef.Supports, "sort_order") {
		orderField = "sort_order"
		orderDir = "ASC"
	}

	slug := AdminSlug(typeName)

	// Collect taxonomy definitions for table header
	var taxDefs []*content.TaxonomyDef
	for _, taxName := range typeDef.Taxonomies {
		if td := h.registry.GetTaxonomy(taxName); td != nil {
			taxDefs = append(taxDefs, td)
		}
	}

	lang := h.svc.AdminLanguage()
	screenKey := "content." + typeName
	columns := h.contentListColumns(lang, typeName, typeDef, taxDefs)
	if c.Query("screen_options") == "1" {
		if err := h.svc.SaveAdminListOptions(screenKey, columns, c.QueryArray("columns"), c.Query("per_page"), defaultAdminListPerPage); err != nil {
			c.Redirect(http.StatusFound, "/admin/"+slug+"?error="+url.QueryEscape(err.Error()))
			return
		}
		redirectToCleanList(c, slug)
		return
	}

	screenOptions := h.svc.LoadAdminListOptions(screenKey, columns, defaultAdminListPerPage)
	screenOptions.ActionURL = "/admin/" + slug
	visibleColumns := adminVisibleColumnMap(screenOptions.Columns)
	visibleColumnCount := adminVisibleColumnCount(screenOptions.Columns)
	tableColumnCount := visibleColumnCount
	if hasSupport(typeDef.Supports, "sort_order") {
		tableColumnCount++
	}
	role := c.GetString("admin_role")
	canBulkDelete := h.svc.rbac.Can(role, h.mapResource(typeName), "delete")
	canBulkPublish := typeDef.HasPublicRoute() && h.svc.rbac.Can(role, h.mapResource(typeName), "publish")
	canBulkUnpublish := typeDef.HasPublicRoute() && h.svc.rbac.Can(role, h.mapResource(typeName), "update")
	canBulkActions := canBulkDelete || canBulkPublish || canBulkUnpublish
	if canBulkActions {
		tableColumnCount++
	}

	searchQuery := strings.TrimSpace(c.Query("q"))
	dateField := contentListDateField(typeDef)
	filterTax := contentListFilterTaxonomy(taxDefs)
	filterTaxName := ""
	if filterTax != nil {
		filterTaxName = filterTax.Name
	}
	selectedTerm := strings.TrimSpace(c.Query("term"))
	selectedDate := strings.TrimSpace(c.Query("date"))
	page := parseAdminPage(c)
	result, err := h.svc.ListContentPageScoped(c, typeName, orderField, orderDir, page, screenOptions.PerPage, searchQuery, filterTaxName, selectedTerm, selectedDate, dateField)
	if err != nil {
		c.String(http.StatusInternalServerError, err.Error())
		return
	}
	if result.TotalPages > 0 && result.Page > result.TotalPages {
		q := cleanListQuery(c, false)
		q.Set("page", strconv.Itoa(result.TotalPages))
		target := c.Request.URL.Path
		if enc := q.Encode(); enc != "" {
			target += "?" + enc
		}
		c.Redirect(http.StatusFound, target)
		return
	}

	views := h.svc.ToDynamicContentViewsContext(content.RequestContext(c), result.Items, typeDef)
	h.attachAdminContentPermalinks(c, result.Items, views)
	pagination := buildAdminPagination(c, result)
	filters := h.contentListFilters(c, slug, typeName, dateField, filterTax)
	reorderQuery := cleanListQuery(c, false)
	reorderQuery.Set("offset", strconv.Itoa(pagination.Offset))

	// Collect filter tabs from any plugin that hooks admin.content_list.tabs
	// (e.g. multilang contributes per-language tabs). Empty when no plugin
	// contributes, and the template then renders nothing.
	var tabs []ContentListTab
	if h.hooks != nil {
		if v := h.hooks.ApplyFilter(HookContentListTabs, tabs, c, typeName); v != nil {
			if arr, ok := v.([]ContentListTab); ok {
				tabs = arr
			}
		}
	}

	h.render(c, "content_list", gin.H{
		"Title":               h.contentTypeLabel(lang, typeName, typeDef.LabelPlural),
		"Active":              slug,
		"Items":               views,
		"TypeDef":             typeDef,
		"TypeName":            typeName,
		"Slug":                slug,
		"TaxDefs":             taxDefs,
		"Tabs":                tabs,
		"BackQuery":           listFilterQuery(c),
		"SearchQuery":         searchQuery,
		"ScreenOptions":       screenOptions,
		"VisibleColumns":      visibleColumns,
		"VisibleColumnCount":  visibleColumnCount,
		"TableColumnCount":    tableColumnCount,
		"CanBulkActions":      canBulkActions,
		"CanBulkDelete":       canBulkDelete,
		"CanBulkPublish":      canBulkPublish,
		"CanBulkUnpublish":    canBulkUnpublish,
		"Pagination":          pagination,
		"SearchHiddenInputs":  hiddenInputsFromQueryExcept(cleanListQuery(c, true), map[string]bool{"q": true}),
		"OptionsHiddenInputs": hiddenInputsFromQuery(cleanListQuery(c, true)),
		"PageHiddenInputs":    hiddenInputsFromQuery(cleanListQuery(c, true)),
		"Filters":             filters,
		"FilterHiddenInputs":  hiddenInputsFromQueryExcept(cleanListQuery(c, true), map[string]bool{"date": true, "term": true}),
		"ReorderQuery":        template.URL(reorderQuery.Encode()),
	})
}

// attachAdminContentPermalinks builds each row URL from the registered rewrite
// definition and the row's own extension context. A multilingual extension can
// therefore prefix every item according to its stored language even when the
// list currently displays multiple languages at once.
func (h *Handler) attachAdminContentPermalinks(c *gin.Context, items []content.Content, views []DynamicContentView) {
	limit := len(items)
	if len(views) < limit {
		limit = len(views)
	}
	for i := 0; i < limit; i++ {
		views[i].Permalink = h.adminPublicContentURL(c, &items[i])
	}
}

// ==================== Content New ====================

// ParentPageOption is one selectable parent in the hierarchical page editor.
type ParentPageOption struct {
	ID    uint
	Title string
}

// addPageAttributesData injects the parent-page and page-template editor
// controls for hierarchical / rootless (page-like) content types. It is a no-op
// for ordinary types, so the shared content form is unchanged for
// posts/products/etc. On a POST re-render (validation error) it honors the
// just-submitted selection; on a GET edit it reflects the stored value.
func (h *Handler) addPageAttributesData(c *gin.Context, typeName string, typeDef *content.ContentTypeDef, item *content.Content, data gin.H) {
	if typeDef == nil {
		return
	}

	if typeDef.Hierarchical {
		var currentID, currentParent uint
		if item != nil {
			currentID = item.ID
			if item.ParentID != nil {
				currentParent = *item.ParentID
			}
		}
		if v := strings.TrimSpace(c.PostForm("parent_id")); v != "" {
			if pid, err := strconv.ParseUint(v, 10, 64); err == nil {
				currentParent = uint(pid)
			}
		}
		items, _ := h.svc.ListContent(typeName, "title", "ASC")
		opts := make([]ParentPageOption, 0, len(items))
		for _, it := range items {
			if currentID != 0 && it.ID == currentID {
				continue // a page cannot be its own parent
			}
			opts = append(opts, ParentPageOption{ID: it.ID, Title: it.Title})
		}
		data["ParentOptions"] = opts
		data["CurrentParentID"] = currentParent
		data["ShowParentField"] = true
	}

	if typeDef.Rewrite.Rootless && h.themeManager != nil {
		if tpls := h.themeManager.PageTemplates(); len(tpls) > 0 {
			current := ""
			if item != nil {
				current = strings.TrimSpace(item.GetMeta("page_template"))
			}
			if v, ok := c.GetPostForm("page_template"); ok {
				current = strings.TrimSpace(v)
			}
			data["PageTemplateOptions"] = tpls
			data["CurrentPageTemplate"] = current
			data["ShowPageTemplateField"] = true
		}
	}

	// Per-page embed code (rootless pages). Stored raw in the embed_code meta and
	// sanitized at render through the iframe-allowlist policy (embedHTML).
	if typeDef.Rewrite.Rootless {
		embed := ""
		if item != nil {
			embed = item.GetMeta("embed_code")
		}
		if v, ok := c.GetPostForm("embed_code"); ok {
			embed = v
		}
		data["CurrentEmbedCode"] = embed
		data["ShowEmbedField"] = true
	}
}

// applyParentFromForm sets item.ParentID from the submitted parent_id for
// hierarchical types, guarding against a page being its own parent.
func applyParentFromForm(c *gin.Context, typeDef *content.ContentTypeDef, item *content.Content) {
	if typeDef == nil || !typeDef.Hierarchical {
		return
	}
	item.ParentID = nil
	if pid, err := strconv.ParseUint(strings.TrimSpace(c.PostForm("parent_id")), 10, 64); err == nil && pid > 0 {
		p := uint(pid)
		if p != item.ID { // a page cannot be its own parent
			item.ParentID = &p
		}
	}
}

// isReservedPageSlug reports whether slug collides with a system route, a
// content-type archive prefix, or a taxonomy prefix — any of which would make a
// rootless page at /{slug} unreachable because those routes resolve first.
func (h *Handler) isReservedPageSlug(slug string) bool {
	return content.IsReservedRootlessSlug(h.registry, slug)
}

func (h *Handler) ContentNew(c *gin.Context) {
	typeDef, typeName := h.getContentType(c)
	if typeDef == nil {
		c.String(http.StatusNotFound, "Unknown content type")
		return
	}
	if !h.checkPermission(c, typeName, "create") {
		return
	}

	slug := AdminSlug(typeName)
	lang := h.svc.AdminLanguage()
	label := h.contentTypeLabel(lang, typeName, typeDef.Label)
	filterQuery := listFilterQuery(c)
	data := gin.H{
		"Title":      adminT(lang, "content.new", label),
		"Active":     slug,
		"TypeDef":    typeDef,
		"TypeName":   typeName,
		"Slug":       slug,
		"HookItem":   (*content.Content)(nil),
		"BackURL":    listURLWithFilter(slug, filterQuery),
		"BackQuery":  filterQuery,
		"CanPublish": h.svc.rbac.Can(c.GetString("admin_role"), h.mapResource(typeName), "publish"),
	}

	// Load taxonomy forms for selectors
	h.loadTaxonomyForms(c, typeDef, nil, data)
	h.addPageAttributesData(c, typeName, typeDef, nil, data)

	h.render(c, "content_form", data)
}

// ==================== Content Create ====================

func (h *Handler) ContentCreate(c *gin.Context) {
	typeDef, typeName := h.getContentType(c)
	if typeDef == nil {
		c.String(http.StatusNotFound, "Unknown content type")
		return
	}
	if !h.checkPermission(c, typeName, "create") {
		return
	}

	slug := AdminSlug(typeName)
	lang := h.svc.AdminLanguage()
	label := h.contentTypeLabel(lang, typeName, typeDef.Label)

	item := &content.Content{
		Type:   typeName,
		Status: content.StatusDraft,
		Title:  c.PostForm("title"),
		Slug:   c.PostForm("slug"),
	}
	item.AuthorID = h.resolveCurrentAdminUserID(c)

	// Set status from form
	if st := c.PostForm("status"); st != "" {
		item.Status = normalizeContentStatus(st, item.Status)
	}
	if publishingTransition("", item.Status) && !h.checkPermission(c, typeName, "publish") {
		return
	}
	if hasSupport(typeDef.Supports, "comments") {
		item.CommentStatus = commentStatusFromForm(c.PostForm("comment_status"))
	}

	// Standard fields based on Supports
	if hasSupport(typeDef.Supports, "content") {
		item.Content = c.PostForm("content")
	}
	if hasSupport(typeDef.Supports, "excerpt") {
		item.Excerpt = c.PostForm("excerpt")
	}
	if hasSupport(typeDef.Supports, "thumbnail") {
		item.ImageURL = c.PostForm("image_url")
	}
	if hasSupport(typeDef.Supports, "sort_order") {
		item.SortOrder, _ = strconv.Atoi(c.PostForm("sort_order"))
	}
	if hasSupport(typeDef.Supports, "publish_date") {
		if pubDate := c.PostForm("published_at"); pubDate != "" {
			t, err := h.svc.ParseAdminDateTimeInput(pubDate)
			if err == nil {
				item.PublishedAt = &t
			}
		} else if item.Status == content.StatusPublished {
			// Auto-set publish time when status is published but no date given
			now := time.Now().UTC()
			item.PublishedAt = &now
		}
	}
	ensurePublishedAtForPublished(item)
	applyParentFromForm(c, typeDef, item)

	filterQuery := listFilterQuery(c)

	renderCreateError := func(msg string) {
		view := h.svc.ToDynamicContentViewContext(content.RequestContext(c), *item, typeDef)
		data := gin.H{
			"Title": adminT(lang, "content.new", label), "Active": slug,
			"TypeDef": typeDef, "TypeName": typeName, "Slug": slug,
			"Item":       view,
			"Permalink":  h.adminPublicContentURL(c, item),
			"Error":      msg,
			"HookItem":   item,
			"BackURL":    listURLWithFilter(slug, filterQuery),
			"BackQuery":  filterQuery,
			"CanPublish": h.svc.rbac.Can(c.GetString("admin_role"), h.mapResource(typeName), "publish"),
		}
		h.loadTaxonomyForms(c, typeDef, &view, data)
		h.addPageAttributesData(c, typeName, typeDef, item, data)
		h.render(c, "content_form", data)
	}

	meta := contentMetaFromForm(c, typeDef, false)
	taxonomyIDs := submittedTaxonomyIDs(c, typeDef, h.registry)
	if err := h.svc.ValidateContentTaxonomiesContext(taxonomy.RequestContext(c), typeDef.Taxonomies, taxonomyIDs); err != nil {
		renderCreateError(adminT(lang, "error.create_failed", err.Error()))
		return
	}
	// The row, its core meta, and its taxonomy relationships commit together;
	// on any failure nothing is persisted and the form is shown again.
	opts := append(slugReservation("", item.Slug), h.taxonomyRelations(c, typeDef, taxonomyIDs)...)
	if err := h.svc.CreateContentContext(content.RequestContext(c), item, meta, opts...); err != nil {
		if errors.Is(err, content.ErrReservedSlug) {
			renderCreateError(adminT(lang, "error.slug_reserved", item.Slug))
			return
		}
		renderCreateError(adminT(lang, "error.create_failed", err.Error()))
		return
	}

	// Fire admin.content.saved so plugins can persist their own meta fields.
	hookErr := runAdminContentSaved(h.hooks, c, item)
	// The core content row changed even when an extension-owned field failed.
	// Always invalidate the public cache and retain an audit trail of that write.
	h.invalidatePageCache()
	h.logAction(c, "create", typeName, item.ID, item.Title)
	if hookErr != nil {
		// The core row already exists, so return to its edit screen instead of
		// re-rendering the create form and risking a duplicate on retry.
		message := adminT(lang, "error.update_failed", hookErr.Error())
		target := fmt.Sprintf("/admin/%s/%d/edit?error=%s", slug, item.ID, url.QueryEscape(message))
		c.Redirect(http.StatusFound, target)
		return
	}

	c.Redirect(http.StatusFound, listRedirectURL(slug, filterQuery, "success", adminT(lang, "notice.created")))
}

func commentStatusFromForm(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), "closed") {
		return "closed"
	}
	return "open"
}

// slugReservation asks the command service to make a new or edited slug unique
// within the request's content scopes, appending -1, -2, ... like WordPress.
// Unchanged slugs are left alone so saving an existing item never renames it.
func slugReservation(previous, submitted string) []content.MutationOption {
	if submitted == "" || submitted == previous {
		return nil
	}
	return []content.MutationOption{content.WithUniqueSlug()}
}

func ensurePublishedAtForPublished(item *content.Content) {
	if item == nil || item.Status != content.StatusPublished || item.PublishedAt != nil {
		return
	}
	now := time.Now()
	now = now.UTC()
	item.PublishedAt = &now
}

const (
	contentBulkActionDelete    = "delete"
	contentBulkActionPublish   = "publish"
	contentBulkActionUnpublish = "unpublish"
)

func contentBulkPermission(action string) (string, bool) {
	switch action {
	case contentBulkActionDelete:
		return "delete", true
	case contentBulkActionPublish:
		return "publish", true
	case contentBulkActionUnpublish:
		return "update", true
	default:
		return "", false
	}
}

// ==================== Content Bulk Actions ====================

func (h *Handler) ContentBulkAction(c *gin.Context) {
	typeDef, typeName := h.getContentType(c)
	if typeDef == nil {
		c.String(http.StatusNotFound, "Unknown content type")
		return
	}

	slug := AdminSlug(typeName)
	lang := h.svc.AdminLanguage()
	filterQuery := listFilterQuery(c)
	redirectWith := func(key, msg string) {
		c.Redirect(http.StatusFound, listRedirectURL(slug, filterQuery, key, msg))
	}

	action := strings.TrimSpace(c.PostForm("bulk_action"))
	requiredAction, ok := contentBulkPermission(action)
	if !ok {
		redirectWith("error", adminT(lang, "error.bulk_action_required"))
		return
	}
	if (action == contentBulkActionPublish || action == contentBulkActionUnpublish) && !typeDef.HasPublicRoute() {
		redirectWith("error", adminT(lang, "error.bulk_action_unavailable"))
		return
	}
	if !h.checkPermission(c, typeName, requiredAction) {
		return
	}

	ids := parseUintSlice(c.PostFormArray("ids"))
	if len(ids) == 0 {
		redirectWith("error", adminT(lang, "error.bulk_selection_required"))
		return
	}

	var (
		count int
		err   error
	)
	switch action {
	case contentBulkActionDelete:
		count, err = h.svc.BulkHardDeleteContentContext(content.RequestContext(c), typeName, ids)
	case contentBulkActionPublish:
		count, err = h.svc.BulkPublishContentContext(content.RequestContext(c), typeName, ids)
	case contentBulkActionUnpublish:
		count, err = h.svc.BulkUnpublishContentContext(content.RequestContext(c), typeName, ids)
	}
	if err != nil {
		redirectWith("error", adminT(lang, "error.bulk_action_failed", err.Error()))
		return
	}

	if count > 0 {
		h.invalidatePageCache()
		h.logAction(c, action, typeName, 0, fmt.Sprintf("bulk %s %d items", action, count))
	}

	switch action {
	case contentBulkActionDelete:
		redirectWith("success", adminT(lang, "notice.bulk_deleted", count))
	case contentBulkActionPublish:
		redirectWith("success", adminT(lang, "notice.bulk_published", count))
	case contentBulkActionUnpublish:
		redirectWith("success", adminT(lang, "notice.bulk_unpublished", count))
	}
}

// ==================== Content Edit ====================

func (h *Handler) ContentEdit(c *gin.Context) {
	typeDef, typeName := h.getContentType(c)
	if typeDef == nil {
		c.String(http.StatusNotFound, "Unknown content type")
		return
	}
	if !h.checkPermission(c, typeName, "update") {
		return
	}

	slug := AdminSlug(typeName)
	lang := h.svc.AdminLanguage()
	label := h.contentTypeLabel(lang, typeName, typeDef.Label)
	filterQuery := listFilterQuery(c)
	item, err := h.svc.GetContent(getIDParam(c))
	if err != nil || !contentMatchesType(item, typeName) {
		c.Redirect(http.StatusFound, listRedirectURL(slug, filterQuery, "error", adminT(lang, "error.not_found")))
		return
	}

	view := h.svc.ToDynamicContentViewContext(content.RequestContext(c), *item, typeDef)

	data := gin.H{
		"Title":      adminT(lang, "content.edit", label),
		"Active":     slug,
		"TypeDef":    typeDef,
		"TypeName":   typeName,
		"Slug":       slug,
		"Item":       view,
		"Permalink":  h.adminPublicContentURL(c, item),
		"HookItem":   item,
		"BackURL":    listURLWithFilter(slug, filterQuery),
		"BackQuery":  filterQuery,
		"CanPublish": h.svc.rbac.Can(c.GetString("admin_role"), h.mapResource(typeName), "publish"),
	}
	if message := strings.TrimSpace(c.Query("error")); message != "" {
		data["Error"] = message
	}

	// Load taxonomy forms with selection state
	h.loadTaxonomyForms(c, typeDef, &view, data)
	h.addPageAttributesData(c, typeName, typeDef, item, data)

	h.render(c, "content_form", data)
}

// ==================== Content Update ====================

func (h *Handler) ContentUpdate(c *gin.Context) {
	typeDef, typeName := h.getContentType(c)
	if typeDef == nil {
		c.String(http.StatusNotFound, "Unknown content type")
		return
	}
	if !h.checkPermission(c, typeName, "update") {
		return
	}

	slug := AdminSlug(typeName)
	lang := h.svc.AdminLanguage()
	label := h.contentTypeLabel(lang, typeName, typeDef.Label)
	filterQuery := listFilterQuery(c)
	item, err := h.svc.GetContent(getIDParam(c))
	if err != nil || !contentMatchesType(item, typeName) {
		c.Redirect(http.StatusFound, listRedirectURL(slug, filterQuery, "error", adminT(lang, "error.not_found")))
		return
	}
	previousStatus := item.Status
	previousSlug := item.Slug

	item.Title = c.PostForm("title")
	item.Slug = c.PostForm("slug")

	// Set status from form
	if st := c.PostForm("status"); st != "" {
		item.Status = normalizeContentStatus(st, item.Status)
	}
	if publishingTransition(previousStatus, item.Status) && !h.checkPermission(c, typeName, "publish") {
		return
	}
	if hasSupport(typeDef.Supports, "comments") {
		item.CommentStatus = commentStatusFromForm(c.PostForm("comment_status"))
	}

	if hasSupport(typeDef.Supports, "content") {
		item.Content = c.PostForm("content")
	}
	if hasSupport(typeDef.Supports, "excerpt") {
		item.Excerpt = c.PostForm("excerpt")
	}
	if hasSupport(typeDef.Supports, "thumbnail") {
		item.ImageURL = c.PostForm("image_url")
	}
	if hasSupport(typeDef.Supports, "sort_order") {
		item.SortOrder, _ = strconv.Atoi(c.PostForm("sort_order"))
	}
	if hasSupport(typeDef.Supports, "publish_date") {
		if pubDate := c.PostForm("published_at"); pubDate != "" {
			t, err := h.svc.ParseAdminDateTimeInput(pubDate)
			if err == nil {
				item.PublishedAt = &t
			}
		} else if item.Status == content.StatusPublished {
			// Auto-set publish time when status is published but no date given
			if item.PublishedAt == nil {
				now := time.Now().UTC()
				item.PublishedAt = &now
			}
		} else {
			item.PublishedAt = nil
		}
	}
	ensurePublishedAtForPublished(item)
	applyParentFromForm(c, typeDef, item)

	renderUpdateError := func(msg string) {
		view := h.svc.ToDynamicContentViewContext(content.RequestContext(c), *item, typeDef)
		data := gin.H{
			"Title": adminT(lang, "content.edit", label), "Active": slug,
			"TypeDef": typeDef, "TypeName": typeName, "Slug": slug,
			"Item":       view,
			"Permalink":  h.adminPublicContentURL(c, item),
			"Error":      msg,
			"HookItem":   item,
			"BackURL":    listURLWithFilter(slug, filterQuery),
			"BackQuery":  filterQuery,
			"CanPublish": h.svc.rbac.Can(c.GetString("admin_role"), h.mapResource(typeName), "publish"),
		}
		h.loadTaxonomyForms(c, typeDef, &view, data)
		h.addPageAttributesData(c, typeName, typeDef, item, data)
		h.render(c, "content_form", data)
	}

	meta := contentMetaFromForm(c, typeDef, true)
	taxonomyIDs := submittedTaxonomyIDs(c, typeDef, h.registry)
	if err := h.svc.ValidateContentTaxonomiesContext(taxonomy.RequestContext(c), typeDef.Taxonomies, taxonomyIDs); err != nil {
		renderUpdateError(adminT(lang, "error.update_failed", err.Error()))
		return
	}
	// The row, its core meta, and its taxonomy relationships commit together.
	opts := append(slugReservation(previousSlug, item.Slug), h.taxonomyRelations(c, typeDef, taxonomyIDs)...)
	if err := h.svc.UpdateContentContext(content.RequestContext(c), typeName, item, meta, opts...); err != nil {
		if errors.Is(err, content.ErrReservedSlug) {
			renderUpdateError(adminT(lang, "error.slug_reserved", item.Slug))
			return
		}
		renderUpdateError(adminT(lang, "error.update_failed", err.Error()))
		return
	}

	// Fire admin.content.saved so plugins can persist their own meta fields
	// (e.g. seo-extras stores seo_title / seo_description / seo_image / seo_robots).
	hookErr := runAdminContentSaved(h.hooks, c, item)
	h.invalidatePageCache()
	h.logAction(c, "update", typeName, item.ID, item.Title)
	if hookErr != nil {
		renderUpdateError(adminT(lang, "error.update_failed", hookErr.Error()))
		return
	}

	c.Redirect(http.StatusFound, listRedirectURL(slug, filterQuery, "success", adminT(lang, "notice.updated")))
}

// ==================== Content Detail (read-only, e.g. messages) ====================

func (h *Handler) ContentDetail(c *gin.Context) {
	typeDef, typeName := h.getContentType(c)
	if typeDef == nil {
		c.String(http.StatusNotFound, "Unknown content type")
		return
	}
	if !h.checkPermission(c, typeName, "read") {
		return
	}

	slug := AdminSlug(typeName)
	filterQuery := listFilterQuery(c)
	lang := h.svc.AdminLanguage()
	label := h.contentTypeLabel(lang, typeName, typeDef.Label)
	item, err := h.svc.GetContent(getIDParam(c))
	if err != nil || !contentMatchesType(item, typeName) {
		c.Redirect(http.StatusFound, listRedirectURL(slug, filterQuery, "error", adminT(lang, "error.not_found")))
		return
	}

	// Mark as read (change status from draft to published)
	if item.Status != content.StatusPublished {
		item.Status = content.StatusPublished
		_ = h.svc.UpdateContentContext(content.RequestContext(c), typeName, item, nil)
	}

	view := h.svc.ToDynamicContentViewContext(content.RequestContext(c), *item, typeDef)
	if typeName == content.ContactMessageType {
		view.Content = content.ContactMessageText(item)
	}

	h.render(c, "content_detail", gin.H{
		"Title":     adminT(lang, "content.view", label),
		"Active":    slug,
		"TypeDef":   typeDef,
		"TypeName":  typeName,
		"Slug":      slug,
		"Item":      view,
		"BackURL":   listURLWithFilter(slug, filterQuery),
		"BackQuery": filterQuery,
	})
}

// ==================== Content Delete ====================

func (h *Handler) ContentDelete(c *gin.Context) {
	typeDef, typeName := h.getContentType(c)
	if typeDef == nil {
		c.String(http.StatusNotFound, "Unknown content type")
		return
	}
	if !h.checkPermission(c, typeName, "delete") {
		return
	}

	slug := AdminSlug(typeName)
	id := getIDParam(c)
	item, err := h.svc.GetContent(id)
	if err != nil || !contentMatchesType(item, typeName) {
		c.Redirect(http.StatusFound, listRedirectURL(slug, listFilterQuery(c), "error", adminT(h.svc.AdminLanguage(), "error.not_found")))
		return
	}
	_ = h.svc.DeleteContentContext(content.RequestContext(c), typeName, id)
	h.invalidatePageCache()
	h.logAction(c, "delete", typeName, id, "")
	c.Redirect(http.StatusFound, listRedirectURL(slug, listFilterQuery(c), "success", adminT(h.svc.AdminLanguage(), "notice.deleted")))
}

func contentMatchesType(item *content.Content, contentType string) bool {
	return item != nil && contentType != "" && item.Type == contentType
}

func normalizeContentStatus(value, fallback string) string {
	switch strings.TrimSpace(value) {
	case content.StatusPublished, content.StatusPending, content.StatusDraft, content.StatusArchived:
		return strings.TrimSpace(value)
	default:
		return fallback
	}
}

func publishingTransition(previousStatus, nextStatus string) bool {
	return nextStatus == content.StatusPublished && previousStatus != content.StatusPublished
}

// contentMetaFromForm collects only meta keys declared by the active content
// type. The domain command validates the same allow-list before persistence.
func contentMetaFromForm(c *gin.Context, typeDef *content.ContentTypeDef, includeEmpty bool) map[string]string {
	meta := make(map[string]string)
	if c == nil || typeDef == nil {
		return meta
	}
	for _, field := range typeDef.MetaFields {
		value := c.PostForm(field.Key)
		if includeEmpty || value != "" {
			meta[field.Key] = value
		}
	}
	if typeDef.SupportsFeature("thumbnail") {
		meta["gallery_images"] = c.PostForm("gallery_images")
	}
	if typeDef.Rewrite.Rootless {
		meta["page_template"] = strings.TrimSpace(c.PostForm("page_template"))
		meta["embed_code"] = strings.TrimSpace(c.PostForm("embed_code"))
	}
	return meta
}

// ==================== Content Reorder (drag & drop) ====================

// ContentReorder accepts a JSON body {"ids":[...]} with the desired final
// row order and rewrites sort_order to 1..N in a single transaction. Only
// types that declare Supports=["sort_order",...] get this route registered.
func (h *Handler) ContentReorder(c *gin.Context) {
	typeDef, typeName := h.getContentType(c)
	if typeDef == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Unknown content type"})
		return
	}
	if !hasSupport(typeDef.Supports, "sort_order") {
		c.JSON(http.StatusBadRequest, gin.H{"error": adminT(h.svc.AdminLanguage(), "error.reorder_unsupported")})
		return
	}
	if !h.checkPermission(c, typeName, "update") {
		return
	}

	var req struct {
		IDs []uint `json:"ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || len(req.IDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": adminT(h.svc.AdminLanguage(), "error.invalid_request_body")})
		return
	}

	offset, _ := strconv.Atoi(c.Query("offset"))
	if err := h.svc.ReorderContentContext(content.RequestContext(c), typeName, req.IDs, offset); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	h.invalidatePageCache()
	h.logAction(c, "reorder", typeName, 0, fmt.Sprintf("reordered %d items", len(req.IDs)))
	c.JSON(http.StatusOK, gin.H{"ok": true, "count": len(req.IDs)})
}

// ==================== Taxonomy Helpers ====================

// loadTaxonomyForms loads all taxonomy data for form selectors.
func (h *Handler) loadTaxonomyForms(c *gin.Context, typeDef *content.ContentTypeDef, view *DynamicContentView, data gin.H) {
	var forms []TaxonomyFormData
	for _, taxName := range typeDef.Taxonomies {
		taxDef := h.registry.GetTaxonomy(taxName)
		if taxDef == nil {
			continue
		}
		ctx := taxonomy.RequestContext(c)
		var itemViews []TaxonomyItemView
		if taxDef.Hierarchical {
			items, _ := h.svc.ListTaxonomyContext(ctx, taxName)
			itemViews = h.svc.ToTaxonomyItemViews(items)
		} else {
			// Non-hierarchical terms render as a searchable tag cloud. Use the
			// live scoped reference aggregate so popular choices are ordered first
			// and can be sized relative to their actual use in this language.
			if popularViews, err := h.svc.ListTaxonomyItemViewsContext(ctx, taxName); err == nil {
				itemViews = popularViews
			} else if items, listErr := h.svc.ListTaxonomyContext(ctx, taxName); listErr == nil {
				itemViews = h.svc.ToTaxonomyItemViews(items)
			}
		}
		fd := TaxonomyFormData{
			TaxDef:      taxDef,
			AllItems:    itemViews,
			SelectedMap: make(map[uint]bool),
		}
		// Populate selections if editing
		if view != nil {
			if taxDef.Hierarchical {
				items := view.Taxonomies[taxName]
				if len(items) > 0 {
					fd.SelectedID = items[0].ID
				}
			} else {
				for _, item := range view.Taxonomies[taxName] {
					fd.SelectedMap[item.ID] = true
				}
			}
		}
		forms = append(forms, fd)
	}
	data["TaxForms"] = forms
}

// saveTaxonomyRelations saves taxonomy relations from form submission.
func submittedTaxonomyIDs(c *gin.Context, typeDef *content.ContentTypeDef, registry *content.Registry) []uint {
	var allTaxIDs []uint
	for _, taxName := range typeDef.Taxonomies {
		taxDef := registry.GetTaxonomy(taxName)
		if taxDef == nil {
			continue
		}
		if taxDef.Hierarchical {
			// Category-like: single select
			catID, _ := strconv.ParseUint(c.PostForm(taxName+"_id"), 10, 32)
			if catID > 0 {
				allTaxIDs = append(allTaxIDs, uint(catID))
			}
		} else {
			// Tag-like: multi select
			tagIDs := parseUintSlice(c.PostFormArray(taxName + "_ids"))
			allTaxIDs = append(allTaxIDs, tagIDs...)
		}
	}
	return allTaxIDs
}

// taxonomyRelations makes the submitted taxonomy selection part of the content
// save transaction, so a failure leaves neither the row nor its relationships
// half written.
func (h *Handler) taxonomyRelations(c *gin.Context, typeDef *content.ContentTypeDef, taxonomyIDs []uint) []content.MutationOption {
	if len(typeDef.Taxonomies) == 0 {
		return nil
	}
	ctx := taxonomy.RequestContext(c)
	return []content.MutationOption{content.WithTxParticipant(func(tx *gorm.DB, item *content.Content) error {
		return h.svc.SetContentTaxonomiesTx(ctx, tx, item.ID, typeDef.Taxonomies, taxonomyIDs)
	})}
}

// adminPublicContentURL resolves the registered public rewrite and then lets
// extensions prepend a row-specific path segment such as a language code.
// Core remains unaware of what the prefix represents.
func (h *Handler) adminPublicContentURL(c *gin.Context, item *content.Content) string {
	if item == nil {
		return ""
	}
	base := "/" + strings.Trim(item.Type, "/") + "/" + strings.Trim(item.Slug, "/")
	if h.registry != nil {
		base = rewrite.NewEngine(h.registry).BuildURL(item.Type, item.Slug)
	}
	prefix := ""
	if h.hooks != nil {
		if value := h.hooks.ApplyFilter(HookContentPermalinkPrefix, "", c, item); value != nil {
			prefix, _ = value.(string)
		}
	}
	return strings.TrimRight(strings.TrimSpace(prefix), "/") + base
}
