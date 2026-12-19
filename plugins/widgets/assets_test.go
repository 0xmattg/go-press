package widgets

import (
	"fmt"
	"html/template"
	"io"
	"strings"
	"testing"

	"github.com/0xmattg/go-press/core/assets"
	"github.com/0xmattg/go-press/core/widget"
)

// stubFuncs mirrors the admin helpers the fragments use.
var stubFuncs = template.FuncMap{
	"X": func(_ any, _ string, fallback string, args ...any) string {
		if len(args) > 0 {
			return fmt.Sprintf(fallback, args...)
		}
		return fallback
	},
}

func execFragment(t *testing.T, fragment string, data map[string]any) string {
	t.Helper()
	p := New()
	ref := p.adminTemplate(fragment)
	if !ref.Valid() || !assets.Exists(ref.FS, ref.Name) {
		t.Fatalf("fragment %s not embedded", fragment)
	}
	tmpl, err := template.New("").Funcs(stubFuncs).ParseFS(ref.FS, ref.Name)
	if err != nil {
		t.Fatalf("parse %s: %v", fragment, err)
	}
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(io.Writer(&b), "content", data); err != nil {
		t.Fatalf("execute %s: %v", fragment, err)
	}
	return b.String()
}

func TestAdminFragmentsRender(t *testing.T) {
	p := New()
	p.registerTypes()
	areas := []areaView{{Name: "sidebar", Label: "Sidebar", Widgets: []rowView{{ID: 7, Title: "<x>", TypeLabel: "Text", Active: true, Known: true}}}}

	list := execFragment(t, "widgets", map[string]any{"Areas": areas, "Types": p.registry().List()})
	for _, want := range []string{`/admin/widgets/7/delete`, "&lt;x&gt;", `value="recent_posts"`} {
		if !strings.Contains(list, want) {
			t.Errorf("list page missing %q", want)
		}
	}

	typ, _ := p.registry().Get("recent_posts")
	fields := []fieldView{}
	for _, f := range typ.Fields {
		fields = append(fields, fieldView{Field: f, Value: f.Default})
	}
	fields = append(fields, fieldView{Field: widget.Field{Name: "style", Label: "Style", Kind: widget.FieldSelect,
		Options: []widget.Option{{Value: "a", Label: "A"}}}, Value: "a"})
	edit := execFragment(t, "widget-edit", map[string]any{
		"Widget": &Widget{ID: 7, Area: "sidebar", Title: "Recent", Active: true},
		"Type":   typ, "Known": true, "Fields": fields, "Areas": areas,
	})
	for _, want := range []string{`name="setting_limit"`, `type="number"`, `name="setting_show_date"`, `<option value="a" selected>`} {
		if !strings.Contains(edit, want) {
			t.Errorf("edit page missing %q", want)
		}
	}
	if got := adminCatalog.T("en", "plugin.widgets.title"); got == "plugin.widgets.title" {
		t.Error("admin catalog must load embedded locales")
	}
}
