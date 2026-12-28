// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package admin

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/hook"
	"github.com/0xmattg/go-press/core/option"
	"github.com/0xmattg/go-press/core/user"
)

func TestEnsurePublishedAtForPublishedSetsMissingTime(t *testing.T) {
	item := &content.Content{Status: content.StatusPublished}

	ensurePublishedAtForPublished(item)

	if item.PublishedAt == nil {
		t.Fatal("PublishedAt should be set for published content")
	}
}

func TestEnsurePublishedAtForPublishedPreservesExistingTime(t *testing.T) {
	item := &content.Content{Status: content.StatusPublished}
	ensurePublishedAtForPublished(item)
	first := item.PublishedAt

	ensurePublishedAtForPublished(item)

	if item.PublishedAt != first {
		t.Fatal("PublishedAt should not be replaced when already set")
	}
}

func TestEnsurePublishedAtForPublishedLeavesDraftUnset(t *testing.T) {
	item := &content.Content{Status: content.StatusDraft}

	ensurePublishedAtForPublished(item)

	if item.PublishedAt != nil {
		t.Fatal("PublishedAt should remain nil for draft content")
	}
}

func TestContentMatchesTypeRejectsForgedRouteID(t *testing.T) {
	item := &content.Content{ID: 9, Type: "service"}
	if contentMatchesType(item, "post") {
		t.Fatal("a service ID must not be accepted by a post route")
	}
	if !contentMatchesType(item, "service") {
		t.Fatal("matching content type should be accepted")
	}
}

func TestAdminDateTimeInputRoundTripsInLocalTime(t *testing.T) {
	svc := &Service{siteTimezone: "Asia/Shanghai"}

	parsed, err := svc.ParseAdminDateTimeInput("2026-05-25T07:56")
	if err != nil {
		t.Fatalf("parse admin datetime input: %v", err)
	}

	if got := parsed.Location(); got != time.UTC {
		t.Fatalf("expected UTC storage location, got %v", got)
	}
	if got := parsed.Format("2006-01-02 15:04"); got != "2026-05-24 23:56" {
		t.Fatalf("unexpected UTC instant: %s", got)
	}
	if got := svc.FormatAdminDateTimeInput(parsed); got != "2026-05-25T07:56" {
		t.Fatalf("datetime-local value should round trip, got %q", got)
	}
	if got := svc.FormatAdminDateTime(parsed); got != "2026-05-25 07:56" {
		t.Fatalf("admin display time should use local time, got %q", got)
	}
}

func TestContentFormHookReceivesStableCoreArgs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	_, ctx := gin.CreateTestContext(httptest.NewRecorder())

	h := NewHandler(
		&Service{rbac: user.NewRBAC()},
		content.NewRegistry(),
		filepath.Join("templates"),
	)

	var captured []interface{}
	bus := hook.New()
	bus.AddFilter(hook.AdminContentFormFields, func(value interface{}, args ...interface{}) interface{} {
		captured = append([]interface{}{}, args...)
		return template.HTML(`<div id="hook-output"></div>`)
	}, 10)
	h.SetHookBus(bus)

	tmpl, err := template.New("content_form_test").Funcs(h.funcMap).ParseFiles(filepath.Join("templates", "pages", "content_form.tmpl"))
	if err != nil {
		t.Fatalf("parse content form template: %v", err)
	}

	typeDef := &content.ContentTypeDef{
		Name:     "post",
		Label:    "Post",
		Supports: []string{"title"},
		Rewrite:  content.RewriteRule{Slug: "blog"},
	}
	item := &content.Content{ID: 42, Type: "post", Title: "SEO Post", Slug: "seo-post"}
	view := DynamicContentView{ID: item.ID, Title: item.Title, Slug: item.Slug}
	data := gin.H{
		"Ctx":           ctx,
		"Title":         "Edit Post",
		"TypeDef":       typeDef,
		"TypeName":      "post",
		"Slug":          "posts",
		"Item":          view,
		"Permalink":     "/blog/seo-post",
		"HookItem":      item,
		"BackURL":       "/admin/posts",
		"BackQuery":     "",
		"AdminLanguage": defaultAdminLanguage,
	}

	var out bytes.Buffer
	if err := tmpl.ExecuteTemplate(&out, "content", data); err != nil {
		t.Fatalf("execute content form template: %v", err)
	}
	rendered := out.String()
	if !strings.Contains(rendered, `id="hook-output"`) {
		t.Fatal("expected hook output to render")
	}
	sidebarAt := strings.Index(rendered, `class="content-edit-sidebar"`)
	if sidebarAt < 0 {
		t.Fatal("content edit sidebar was not rendered")
	}
	if titleAt := strings.Index(rendered, `id="title"`); titleAt < 0 || titleAt > sidebarAt {
		t.Fatal("title field should remain in the main edit column")
	}
	for _, marker := range []string{`id="status"`, `id="hook-output"`, `class="form-actions"`} {
		if markerAt := strings.Index(rendered, marker); markerAt < sidebarAt {
			t.Fatalf("secondary control %q should render in the edit sidebar", marker)
		}
	}
	actionsAt := strings.Index(rendered, `class="form-actions"`)
	statusAt := strings.Index(rendered, `id="status"`)
	if actionsAt < 0 || statusAt < 0 || actionsAt > statusAt {
		t.Fatal("save actions should render above publishing controls")
	}
	if len(captured) != 3 || captured[0] != ctx || captured[1] != item || captured[2] != typeDef {
		t.Fatalf("unexpected hook args: %#v", captured)
	}
}

func TestAttachAdminContentPermalinksUsesEachRowsExtensionContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	registry := content.NewRegistry()
	registry.RegisterType(content.ContentTypeDef{
		Name: "post", Rewrite: content.RewriteRule{Slug: "blog"},
	})
	bus := hook.New()
	bus.AddFilter(HookContentPermalinkPrefix, func(value interface{}, args ...interface{}) interface{} {
		item := args[1].(*content.Content)
		if item.ID == 2 {
			return "/zh"
		}
		return value
	}, 10)
	h := &Handler{registry: registry, hooks: bus}
	items := []content.Content{
		{ID: 1, Type: "post", Slug: "english"},
		{ID: 2, Type: "post", Slug: "zhongwen"},
	}
	views := []DynamicContentView{{ID: 1}, {ID: 2}}

	h.attachAdminContentPermalinks(ctx, items, views)

	if views[0].Permalink != "/blog/english" {
		t.Fatalf("default-language permalink = %q", views[0].Permalink)
	}
	if views[1].Permalink != "/zh/blog/zhongwen" {
		t.Fatalf("translated permalink = %q", views[1].Permalink)
	}
}

func TestContentListTemplateUsesResolvedPermalink(t *testing.T) {
	registry := content.NewRegistry()
	typeDef := &content.ContentTypeDef{
		Name: "post", Label: "Post", LabelPlural: "Posts", Rewrite: content.RewriteRule{Slug: "blog"},
	}
	registry.RegisterType(*typeDef)
	h := &Handler{svc: &Service{rbac: user.NewRBAC()}, registry: registry}
	h.buildFuncMap()
	tmpl, err := template.New("content_list_test").Funcs(h.funcMap).
		ParseFiles(filepath.Join("templates", "pages", "content_list.tmpl"))
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err = tmpl.ExecuteTemplate(&out, "content", gin.H{
		"AdminLanguage": defaultAdminLanguage,
		"CurrentRole":   user.RoleSuperAdmin,
		"Title":         "Posts",
		"TypeDef":       typeDef,
		"TypeName":      "post",
		"Slug":          "posts",
		"VisibleColumns": map[string]bool{
			"title": true,
		},
		"TableColumnCount": 1,
		"Items": []DynamicContentView{{
			ID: 2, Title: "中文文章", Slug: "zhongwen", Permalink: "/zh/blog/zhongwen",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rendered := out.String()
	if !strings.Contains(rendered, `href="/zh/blog/zhongwen"`) {
		t.Fatalf("resolved multilingual permalink missing from content list: %s", rendered)
	}
	if strings.Contains(rendered, `href="/blog/zhongwen"`) {
		t.Fatalf("content list reconstructed an unprefixed permalink: %s", rendered)
	}
}

func TestAdminContentSavedPropagatesExtensionError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	want := errors.New("extension save failed")
	bus := hook.New()
	bus.AddAction(hook.AdminContentSaved, func(_ context.Context, args ...interface{}) {
		args[0].(*gin.Context).Error(want).SetType(gin.ErrorTypePrivate)
	}, 10)

	err := runAdminContentSaved(bus, ctx, &content.Content{ID: 42, Type: "product"})
	if !errors.Is(err, want) {
		t.Fatalf("runAdminContentSaved error = %v, want %v", err, want)
	}
}

func TestContentBulkActionRejectsSubscriberBeforeMutation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registry := content.NewRegistry()
	registry.RegisterType(content.ContentTypeDef{
		Name:       "post",
		Label:      "Post",
		HasArchive: true,
	})
	h := &Handler{
		svc:      &Service{rbac: user.NewRBAC()},
		registry: registry,
	}

	form := url.Values{
		"bulk_action": {"delete"},
		"ids":         {"1", "2"},
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/posts/bulk", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Set("content_type", "post")
	c.Set("admin_role", user.RoleSubscriber)

	h.ContentBulkAction(c)

	if !c.IsAborted() {
		t.Fatal("request should be aborted when permission is denied")
	}
}

func TestContentBulkPermissionMapsActions(t *testing.T) {
	if action, ok := contentBulkPermission(contentBulkActionDelete); !ok || action != "delete" {
		t.Fatalf("delete permission = %q, %v", action, ok)
	}
	if action, ok := contentBulkPermission(contentBulkActionPublish); !ok || action != "publish" {
		t.Fatalf("publish permission = %q, %v", action, ok)
	}
	if action, ok := contentBulkPermission(contentBulkActionUnpublish); !ok || action != "update" {
		t.Fatalf("unpublish permission = %q, %v", action, ok)
	}
	if _, ok := contentBulkPermission("publish-now"); ok {
		t.Fatal("unexpected permission for unknown bulk action")
	}
}

func TestPublishingTransitionAndRBACUseDedicatedCapability(t *testing.T) {
	if !publishingTransition(content.StatusDraft, content.StatusPublished) ||
		publishingTransition(content.StatusPublished, content.StatusPublished) ||
		publishingTransition(content.StatusDraft, content.StatusPending) {
		t.Fatal("publishing transition detection is incorrect")
	}
	rbac := user.NewRBAC()
	if rbac.Can(user.RoleAuthor, "content", "publish") || !rbac.Can(user.RoleEditor, "content", "publish") {
		t.Fatal("publish capability must deny authors and allow editors")
	}

	gin.SetMode(gin.TestMode)
	handler := &Handler{svc: &Service{rbac: rbac}, registry: content.NewRegistry()}
	for _, test := range []struct {
		role    string
		allowed bool
	}{{user.RoleAuthor, false}, {user.RoleEditor, true}} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodPost, "/admin/posts/new", nil)
		ctx.Set("admin_role", test.role)
		allowed := handler.checkPermission(ctx, "content", "publish")
		if allowed != test.allowed {
			t.Fatalf("role=%s allowed=%v", test.role, allowed)
		}
	}
}

func TestNormalizeBulkContentIDsDropsZeroAndDuplicates(t *testing.T) {
	got := normalizeBulkContentIDs([]uint{0, 3, 2, 3, 0, 2, 9})
	want := []uint{3, 2, 9}
	if len(got) != len(want) {
		t.Fatalf("ids = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ids = %#v, want %#v", got, want)
		}
	}
}

func TestContentMetaFromFormUsesDeclaredCoreKeys(t *testing.T) {
	gin.SetMode(gin.TestMode)
	form := url.Values{
		"subtitle":       {""},
		"gallery_images": {`["/one.jpg"]`},
		"page_template":  {" landing "},
		"embed_code":     {" <iframe></iframe> "},
		"private_key":    {"forged"},
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/pages", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req
	definition := &content.ContentTypeDef{
		Name: "page", Supports: []string{"thumbnail"},
		MetaFields: []content.MetaFieldDef{{Key: "subtitle"}}, Rewrite: content.RewriteRule{Rootless: true},
	}
	meta := contentMetaFromForm(c, definition, false)
	if _, exists := meta["subtitle"]; exists {
		t.Fatal("empty custom meta should be omitted during create")
	}
	if meta["gallery_images"] != `["/one.jpg"]` || meta["page_template"] != "landing" || meta["embed_code"] != "<iframe></iframe>" {
		t.Fatalf("unexpected core meta: %#v", meta)
	}
	if _, exists := meta["private_key"]; exists {
		t.Fatal("undeclared form meta must not be collected")
	}
}

func TestNormalizeContentStatusAcceptsPendingAndRejectsForgedValues(t *testing.T) {
	if got := normalizeContentStatus(content.StatusPending, content.StatusDraft); got != content.StatusPending {
		t.Fatalf("pending status = %q, want %q", got, content.StatusPending)
	}
	if got := normalizeContentStatus("owner_approved", content.StatusDraft); got != content.StatusDraft {
		t.Fatalf("forged status = %q, want fallback %q", got, content.StatusDraft)
	}
	if got := normalizeContentStatus(content.StatusTrash, content.StatusPending); got != content.StatusPending {
		t.Fatalf("trash must not be accepted through the editor, got %q", got)
	}
}

func TestContactMessageDetailShowsTheTextAsTyped(t *testing.T) {
	_, _, db := extensionTestDB(t)
	for _, statement := range []string{
		`CREATE TABLE gp_contents (id INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT, status TEXT, title TEXT, slug TEXT,
			content TEXT, excerpt TEXT, image_url TEXT, author_id INTEGER, parent_id INTEGER, sort_order INTEGER DEFAULT 0,
			comment_status TEXT, published_at DATETIME, created_at DATETIME, updated_at DATETIME, deleted_at DATETIME)`,
		`CREATE TABLE gp_content_meta (id INTEGER PRIMARY KEY AUTOINCREMENT, content_id INTEGER, meta_key TEXT, meta_value TEXT)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	registry := content.NewRegistry()
	registry.RegisterType(content.ContentTypeDef{Name: content.ContactMessageType, Label: "Message", ReadOnly: true})
	messages := content.NewRepository(db)
	h := NewHandler(&Service{
		contentRepo: messages, commands: content.NewCommandService(db, registry), rbac: user.NewRBAC(),
		options: option.NewMemoryStore(map[string]string{"admin_language": "en"}),
	}, registry, filepath.Join("templates"))
	if err := messages.CreateContactMessage(context.Background(), content.ContactMessageInput{
		Name: "Jane", Message: "What's the price for <5 mm>?<script>alert(1)</script>",
	}); err != nil {
		t.Fatal(err)
	}

	detail := func(c *gin.Context) {
		c.Set("content_type", content.ContactMessageType)
		c.Params = gin.Params{{Key: "id", Value: "1"}}
		h.ContentDetail(c)
	}
	// html/template escapes the text once, so the browser shows what was typed.
	body := serveAs(h, user.RoleSuperAdmin, detail).Body.String()
	if want := "What&#39;s the price for &lt;5 mm&gt;?&lt;script&gt;alert(1)&lt;/script&gt;"; !strings.Contains(body, want) {
		t.Errorf("page lacks %s:\n%s", want, body)
	}
	if body := serveAs(h, user.RoleSubscriber, detail).Body.String(); strings.Contains(body, "the price for") {
		t.Error("a role without permission can read the message")
	}
}
