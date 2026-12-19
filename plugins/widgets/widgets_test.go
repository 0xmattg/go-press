package widgets

import (
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/0xmattg/go-press/core/widget"
	"github.com/0xmattg/go-press/pkg/dbprefix"
)

func testFields() []widget.Field {
	return []widget.Field{
		{Name: "content", Label: "Content", Kind: widget.FieldTextarea},
		{Name: "limit", Label: "Limit", Kind: widget.FieldNumber, Default: "5"},
		{Name: "show_date", Label: "Show date", Kind: widget.FieldCheckbox},
		{Name: "style", Label: "Style", Kind: widget.FieldSelect, Options: []widget.Option{{Value: "a"}, {Value: "b"}}},
		{Name: "label", Label: "Label"},
	}
}

func baseForm() url.Values {
	return url.Values{"area": {"sidebar"}, "title": {"Hello"}, "language": {""}, "active": {"1"}}
}

func TestParseEditForm(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(url.Values)
		wantErr error
		check   func(*testing.T, editInput)
	}{
		{name: "valid with defaults", mutate: func(url.Values) {}, check: func(t *testing.T, in editInput) {
			if in.Settings["limit"] != "5" || in.Settings["show_date"] != "0" || !in.Active {
				t.Fatalf("unexpected input %+v", in)
			}
		}},
		{name: "values kept", mutate: func(f url.Values) {
			f.Set("setting_limit", "12")
			f.Set("setting_show_date", "1")
			f.Set("setting_style", "b")
			f.Set("setting_label", "  Go  ")
			f.Set("language", "zh-CN")
		}, check: func(t *testing.T, in editInput) {
			s := in.Settings
			if s["limit"] != "12" || s["show_date"] != "1" || s["style"] != "b" || s["label"] != "Go" || in.Language != "zh-CN" {
				t.Fatalf("unexpected settings %+v", in)
			}
		}},
		{name: "undeclared keys dropped", mutate: func(f url.Values) { f.Set("setting_evil", "x") }, check: func(t *testing.T, in editInput) {
			if _, ok := in.Settings["evil"]; ok {
				t.Fatal("undeclared setting stored")
			}
		}},
		{name: "inactive", mutate: func(f url.Values) { f.Del("active") }, check: func(t *testing.T, in editInput) {
			if in.Active {
				t.Fatal("expected inactive")
			}
		}},
		{name: "bad area", mutate: func(f url.Values) { f.Set("area", "../x") }, wantErr: errInvalidArea},
		{name: "bad language", mutate: func(f url.Values) { f.Set("language", "en<script>") }, wantErr: errInvalidLanguage},
		{name: "title too long", mutate: func(f url.Values) { f.Set("title", strings.Repeat("a", 256)) }, wantErr: errTitleTooLong},
		{name: "bad number", mutate: func(f url.Values) { f.Set("setting_limit", "-1") }, wantErr: errInvalidNumber},
		{name: "unknown option", mutate: func(f url.Values) { f.Set("setting_style", "z") }, wantErr: errInvalidOption},
		{name: "textarea too long", mutate: func(f url.Values) { f.Set("setting_content", strings.Repeat("a", maxTextValueLen+1)) }, wantErr: errValueTooLong},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			form := baseForm()
			tt.mutate(form)
			in, err := parseEditForm(form, testFields())
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tt.check(t, in)
		})
	}
}

func TestRenderOneBuiltins(t *testing.T) {
	p := New()
	p.registerTypes()
	tests := []struct {
		name     string
		in       widget.Instance
		contains []string
		absent   []string
		empty    bool
	}{
		{name: "text sanitized", in: widget.Instance{ID: 1, Type: "text", Title: "About", Settings: widget.Settings{"content": "<p>Hi</p><script>alert(1)</script>"}},
			contains: []string{"<p>Hi</p>", "About", `widget-text`}, absent: []string{"<script>"}},
		{name: "title escaped", in: widget.Instance{ID: 2, Type: "custom_html", Title: "<b>x</b>", Settings: widget.Settings{"html": "<em>ok</em>"}},
			contains: []string{"&lt;b&gt;x&lt;/b&gt;", "<em>ok</em>"}},
		{name: "search defaults", in: widget.Instance{ID: 3, Type: "search"},
			contains: []string{`action="/search"`, `name="q"`}},
		{name: "empty body skipped", in: widget.Instance{ID: 4, Type: "text"}, empty: true},
		{name: "unknown type skipped", in: widget.Instance{ID: 5, Type: "nope"}, empty: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := string(p.renderOne(&widget.RenderContext{}, tt.in))
			if tt.empty {
				if out != "" {
					t.Fatalf("expected empty, got %q", out)
				}
				return
			}
			for _, s := range tt.contains {
				if !strings.Contains(out, s) {
					t.Errorf("output missing %q:\n%s", s, out)
				}
			}
			for _, s := range tt.absent {
				if strings.Contains(out, s) {
					t.Errorf("output contains %q:\n%s", s, out)
				}
			}
		})
	}
}

func TestClampLimit(t *testing.T) {
	for in, want := range map[int]int{0: 5, -3: 5, 7: 7, 500: maxListLimit} {
		if got := clampLimit(in); got != want {
			t.Errorf("clampLimit(%d) = %d, want %d", in, got, want)
		}
	}
}

func testRepo(t *testing.T) *Repository {
	t.Helper()
	dbprefix.Set(dbprefix.DefaultPrefix)
	dsn := "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared"
	sqlDB, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	sqlDB.SetMaxOpenConns(1)
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB, WithoutReturning: true}),
		&gorm.Config{DisableAutomaticPing: true, SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	ddl := `CREATE TABLE ` + tbl(tableWidgets) + ` (id INTEGER PRIMARY KEY AUTOINCREMENT, area TEXT, type TEXT, title TEXT,
		settings TEXT, sort_order INTEGER, language TEXT, active BOOLEAN, created_at DATETIME, updated_at DATETIME)`
	if err := db.Exec(ddl).Error; err != nil {
		if strings.Contains(err.Error(), "requires cgo") || strings.Contains(err.Error(), "unknown driver") {
			t.Skip("repository tests require CGO-backed SQLite")
		}
		t.Fatal(err)
	}
	return NewRepository(db)
}

func TestRepositoryOrderingAndCache(t *testing.T) {
	r := testRepo(t)
	mk := func(title, lang string) *Widget {
		w := &Widget{Area: "sidebar", Type: "text", Title: title, Language: lang, Active: true}
		if err := r.Create(w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	a, b := mk("a", ""), mk("b", "vi")
	mk("c", "en")

	titles := func(lang string) string {
		rows, err := r.ActiveInArea("sidebar", lang)
		if err != nil {
			t.Fatal(err)
		}
		var s []string
		for _, w := range rows {
			s = append(s, w.Title)
		}
		return strings.Join(s, ",")
	}
	if got := titles("vi"); got != "a,b" {
		t.Fatalf("vi = %q", got)
	}
	if err := r.Move(b.ID, true); err != nil {
		t.Fatal(err)
	}
	if got := titles("vi"); got != "b,a" {
		t.Fatalf("after move = %q (cache not invalidated?)", got)
	}
	a.Active = false
	if err := r.Update(a); err != nil {
		t.Fatal(err)
	}
	if got := titles("en"); got != "c" {
		t.Fatalf("en = %q", got)
	}
	if err := r.Delete(b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Get(b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get deleted = %v", err)
	}
}
