// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package admin

import (
	"context"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xmattg/go-press/config"
	"github.com/0xmattg/go-press/core/hook"
	"github.com/0xmattg/go-press/core/option"
	"github.com/0xmattg/go-press/core/user"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type settingsSaveFixture struct {
	t       *testing.T
	db      *gorm.DB
	opts    *option.Store
	svc     *Service
	favicon string
	updates int // times OptionsBulkUpdated fired
	flushes int // times the page cache was flushed
	role    string
	router  *gin.Engine
}

func newSettingsSaveFixture(t *testing.T) *settingsSaveFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	_, _, db := extensionTestDB(t)
	root := t.TempDir()
	f := &settingsSaveFixture{t: t, db: db, role: user.RoleSuperAdmin, favicon: filepath.Join(root, "public", "favicon.ico")}
	f.opts = option.NewStore(db)
	if err := f.opts.SetMany(map[string]string{
		"site_name": "Demo Site", "site_timezone": "UTC", "admin_language": "en",
		"powered_by_gopress": "1", "active_theme": "demo",
	}); err != nil {
		t.Fatal(err)
	}
	f.svc = &Service{
		rbac: user.NewRBAC(), db: db, options: f.opts, sitePublicDir: filepath.Dir(f.favicon),
		config: &config.Config{CMS: config.CMSConfig{UploadDir: filepath.Join(root, "uploads")}},
	}
	for _, name := range []string{"old.png", "new.png"} {
		path := filepath.Join(root, "uploads", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		size := 32
		if name == "new.png" {
			size = 64
		}
		if err := png.Encode(file, image.NewRGBA(image.Rect(0, 0, size, size))); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	bus := hook.New()
	bus.AddAction(hook.OptionsBulkUpdated, func(context.Context, ...interface{}) { f.updates++ }, 10)
	handler := &Handler{svc: f.svc, hooks: bus, cacheCallbacks: &CacheCallbacks{FlushPageFn: func() { f.flushes++ }}}
	f.router = gin.New()
	f.router.POST("/admin/settings", func(c *gin.Context) {
		c.Set("admin_user_id", uint(1))
		c.Set("admin_username", "operator")
		c.Set("admin_role", f.role)
		handler.SettingUpdate(c)
	})
	return f
}

// form returns what the settings page submits when nothing was changed.
func (f *settingsSaveFixture) form() url.Values {
	form := url.Values{}
	for _, item := range f.svc.GetAllSettings("en") {
		if item.ReadOnly || (item.InputType == "checkbox" && item.Value != "1") {
			continue
		}
		form.Set(item.Key, item.Value)
	}
	return form
}

func (f *settingsSaveFixture) post(form url.Values) string {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/admin/settings", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		f.t.Fatalf("status = %d, want a redirect", rec.Code)
	}
	return rec.Header().Get("Location")
}

// stored returns every option in the database and checks that the cached
// values the site runs on are the same.
func (f *settingsSaveFixture) stored() map[string]string {
	f.t.Helper()
	var rows []option.Option
	if err := f.db.Find(&rows).Error; err != nil {
		f.t.Fatal(err)
	}
	stored := make(map[string]string, len(rows))
	for _, row := range rows {
		stored[row.Name] = row.Value
		if got := f.opts.Get(row.Name); got != row.Value {
			f.t.Errorf("%s: cached %q, stored %q", row.Name, got, row.Value)
		}
	}
	return stored
}

func (f *settingsSaveFixture) wantUnchanged(before map[string]string) {
	f.t.Helper()
	after := f.stored()
	for key, value := range before {
		if after[key] != value {
			f.t.Errorf("%s = %q, want it unchanged (%q)", key, after[key], value)
		}
	}
	for key := range after {
		if _, ok := before[key]; !ok {
			f.t.Errorf("%s was added by a save that failed", key)
		}
	}
	if f.updates != 0 || f.flushes != 0 {
		f.t.Errorf("a save that failed announced %d updates and flushed the cache %d times", f.updates, f.flushes)
	}
}

func (f *settingsSaveFixture) faviconBytes() string {
	f.t.Helper()
	raw, err := os.ReadFile(f.favicon)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(raw)
}

func TestSettingUpdateSavesNothingWhenOneValueIsInvalid(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(url.Values)
	}{
		{"invalid timezone", func(form url.Values) { form.Set("site_timezone", "Mars/Olympus") }},
		{"invalid registration role", func(form url.Values) { form.Set(option.KeyNewUserDefaultRole, user.RoleSuperAdmin) }},
		// A request that leaves fields out used to blank the ones listed
		// before the first field that failed.
		{"only one field sent", func(form url.Values) {
			for key := range form {
				if key != "admin_language" {
					form.Del(key)
				}
			}
		}},
		{"unusable site icon", func(form url.Values) { form.Set("site_icon", "https://example.com/icon.png") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newSettingsSaveFixture(t)
			if err := f.opts.Set("site_icon", "/uploads/old.png"); err != nil {
				t.Fatal(err)
			}
			if err := f.svc.SyncSiteIcon("/uploads/old.png"); err != nil {
				t.Fatal(err)
			}
			before, icon := f.stored(), f.faviconBytes()
			form := f.form()
			form.Set("site_name", "Renamed")
			form.Set("site_icon", "/uploads/new.png")
			form.Set("admin_email", "new@example.com")
			form.Set("new_key", "custom_note")
			form.Set("new_value", "hello")
			test.edit(form)

			if location := f.post(form); !strings.HasPrefix(location, "/admin/settings?error=") {
				t.Fatalf("location = %q, want an error", location)
			}
			f.wantUnchanged(before)
			if f.faviconBytes() != icon {
				t.Error("favicon.ico was replaced by a save that failed")
			}
		})
	}
}

func TestSettingUpdateReportsAFailedWriteAndSavesNothing(t *testing.T) {
	f := newSettingsSaveFixture(t)
	if err := f.opts.Set("site_icon", "/uploads/old.png"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SyncSiteIcon("/uploads/old.png"); err != nil {
		t.Fatal(err)
	}
	before, icon := f.stored(), f.faviconBytes()
	form := f.form()
	form.Set("site_name", "Renamed")
	form.Set("site_icon", "/uploads/new.png")
	form.Set("new_key", "custom_note")
	form.Set("new_value", "hello")
	if err := f.db.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON gp_options WHEN NEW.name = 'custom_note'
		BEGIN SELECT RAISE(ABORT, 'write refused'); END`).Error; err != nil {
		t.Fatal(err)
	}

	location := f.post(form)
	if !strings.HasPrefix(location, "/admin/settings?error=") || !strings.Contains(location, "write+refused") {
		t.Fatalf("location = %q, want the write error", location)
	}
	f.wantUnchanged(before)
	if f.faviconBytes() != icon {
		t.Error("favicon.ico no longer matches the saved site icon")
	}
}

func TestSettingUpdateSavesTheWholeForm(t *testing.T) {
	f := newSettingsSaveFixture(t)
	form := f.form()
	form.Set("site_name", "Renamed")
	form.Set("site_timezone", "Asia/Shanghai")
	form.Set("site_icon", "/uploads/new.png")
	form.Set("active_theme", "other")
	form.Del("powered_by_gopress")
	form.Set(option.KeyUserRegistrationEnabled, "on")
	form.Set("new_key", "custom_note")
	form.Set("new_value", "hello")

	if location := f.post(form); !strings.HasPrefix(location, "/admin/settings?success=") {
		t.Fatalf("location = %q, want success", location)
	}
	stored := f.stored()
	for key, want := range map[string]string{
		"site_name": "Renamed", "site_timezone": "Asia/Shanghai", "site_icon": "/uploads/new.png",
		"admin_language": "en", "powered_by_gopress": "0", option.KeyUserRegistrationEnabled: "1",
		"custom_note":  "hello",
		"active_theme": "demo", // read-only here
	} {
		if stored[key] != want {
			t.Errorf("%s = %q, want %q", key, stored[key], want)
		}
	}
	if f.faviconBytes() == "" {
		t.Error("favicon.ico is empty")
	}
	if f.updates != 1 || f.flushes != 1 {
		t.Errorf("updates announced = %d, cache flushes = %d, want 1 and 1", f.updates, f.flushes)
	}
}

func TestSettingUpdateRejectsRolesWithoutPermission(t *testing.T) {
	for _, role := range []string{user.RoleSubscriber, user.RoleEditor} {
		t.Run(role, func(t *testing.T) {
			f := newSettingsSaveFixture(t)
			f.role = role
			before := f.stored()
			form := f.form()
			form.Set("site_name", "Hijacked")
			if location := f.post(form); !strings.HasPrefix(location, "/admin/?error=") {
				t.Fatalf("location = %q, want permission denied", location)
			}
			f.wantUnchanged(before)
		})
	}
}
