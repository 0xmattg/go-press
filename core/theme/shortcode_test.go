// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package theme

import (
	"context"
	"html/template"
	"testing"

	"github.com/0xmattg/go-press/core/shortcode"
)

type stubShortcodeApp struct{ reg *shortcode.Registry }

func (s stubShortcodeApp) RenderShortcodes(ctx context.Context, content string, data any) template.HTML {
	return s.reg.Render(ctx, content, data)
}

func (s stubShortcodeApp) StripShortcodes(content string) string { return s.reg.Strip(content) }

func TestRenderShortcodesSanitizesBeforeExpanding(t *testing.T) {
	reg := shortcode.NewRegistry(nil)
	reg.MustRegister(shortcode.Definition{Name: "btn", Inline: true, Handler: func(_ *shortcode.Context, sc shortcode.Shortcode) (template.HTML, error) {
		return template.HTML(`<a class="btn" href="` + template.HTMLEscapeString(sc.Attrs.Get("url", "#")) + `">` +
			template.HTMLEscapeString(sc.Attrs.Get("label", "")) + `</a>`), nil
	}})
	app := stubShortcodeApp{reg: reg}
	tests := []struct {
		name, in, want string
	}{
		{"handler output kept", `<p>[btn url="/shop" label="Buy now"]</p>`, `<p><a class="btn" href="/shop">Buy now</a></p>`},
		{"script in content removed", `<script>alert(1)</script>[btn label="x"]`, `<a class="btn" href="#">x</a>`},
		{"attribute escaped by handler", `[btn label="&lt;b&gt;"]`, `<a class="btn" href="#">&lt;b&gt;</a>`},
		{"unknown kept", `[nope]`, `[nope]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := string(renderShortcodes(app, tt.in, nil))
			if got != tt.want {
				t.Fatalf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestDefaultDoShortcodeOnlySanitizes(t *testing.T) {
	fn := CommonFuncMap()["doShortcode"].(func(string, ...interface{}) template.HTML)
	if got := fn(`<script>x</script>[btn]`); got != "[btn]" {
		t.Fatalf("got %q", got)
	}
}
