// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package shortcode

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"sort"
	"strings"
	"sync"
	"testing"
)

func newTestRegistry(t *testing.T) (*Registry, *[]string) {
	t.Helper()
	var errs []string
	r := NewRegistry(func(name string, err error) { errs = append(errs, name+": "+err.Error()) })
	r.MustRegister(Definition{Name: "hello", Handler: func(_ *Context, sc Shortcode) (template.HTML, error) {
		return template.HTML("<b>hi " + template.HTMLEscapeString(sc.Attrs.Get("name", "you")) + "</b>"), nil
	}})
	r.MustRegister(Definition{Name: "box", Handler: func(c *Context, sc Shortcode) (template.HTML, error) {
		return "<div class=box>" + c.Render(sc.Content) + "</div>", nil
	}})
	r.MustRegister(Definition{Name: "year", Inline: true, Handler: func(_ *Context, _ Shortcode) (template.HTML, error) {
		return "2026", nil
	}})
	r.MustRegister(Definition{Name: "attrs", Inline: true, Handler: func(_ *Context, sc Shortcode) (template.HTML, error) {
		keys := make([]string, 0, len(sc.Attrs))
		for k := range sc.Attrs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+"="+sc.Attrs[k])
		}
		return template.HTML(template.HTMLEscapeString(strings.Join(parts, "|"))), nil
	}})
	r.MustRegister(Definition{Name: "fail", Handler: func(_ *Context, _ Shortcode) (template.HTML, error) {
		return "", errors.New("boom")
	}})
	r.MustRegister(Definition{Name: "panic", Handler: func(_ *Context, _ Shortcode) (template.HTML, error) {
		panic("bad")
	}})
	return r, &errs
}

func TestRender(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"no brackets", "plain <p>text</p>", "plain <p>text</p>"},
		{"self closing bare", "a [hello] b", "a <b>hi you</b> b"},
		{"self closing slash", "a [hello name=\"Ann\" /] b", "a <b>hi Ann</b> b"},
		{"escapes attribute output", `[hello name="<x>"]`, "<b>hi &lt;x&gt;</b>"},
		{"unregistered kept", "[unknown id=1] [link]", "[unknown id=1] [link]"},
		{"closing without open kept", "x [/box] y", "x [/box] y"},
		{"enclosing", "[box]inner[/box]", "<div class=box>inner</div>"},
		{"nested other", "[box]a [hello] b[/box]", "<div class=box>a <b>hi you</b> b</div>"},
		{"nested same name", "[box]1[box]2[/box]3[/box]", "<div class=box>1<div class=box>2</div>3</div>"},
		{"unclosed treated as self closing", "[box] tail", "<div class=box></div> tail"},
		{"escaped literal", "show [[hello]] here", "show [hello] here"},
		{"escaped unregistered untouched", "[[nope]]", "[[nope]]"},
		{"uppercase name", "[HELLO]", "<b>hi you</b>"},
		{"name must be followed by space", "[hellox]", "[hellox]"},
		{"unwrap block paragraph", "<p>[hello]</p><p>next</p>", "<b>hi you</b><p>next</p>"},
		{"unwrap enclosed paragraphs", "<p>[box]</p><p>Q</p><p>[/box]</p>", "<div class=box><p>Q</p></div>"},
		{"inline keeps paragraph", "<p>[year]</p>", "<p>2026</p>"},
		{"block inside text keeps paragraph", "<p>see [hello] now</p>", "<p>see <b>hi you</b> now</p>"},
		{"error renders empty", "a[fail]b", "ab"},
		{"panic renders empty", "a[panic]b", "ab"},
		{"tag broken by markup", "[hello <b>x</b>]", "[hello <b>x</b>]"},
		{"unterminated quote kept", `[hello name="abc]`, `[hello name="abc]`},
		{"nbsp after name", "[hello&nbsp;name=Bo]", "<b>hi Bo</b>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := newTestRegistry(t)
			got := string(r.Render(context.Background(), tt.in, nil))
			if got != tt.want {
				t.Fatalf("Render(%q)\n got: %q\nwant: %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRenderReportsErrors(t *testing.T) {
	r, errs := newTestRegistry(t)
	r.Render(context.Background(), "[fail][panic]", nil)
	if len(*errs) != 2 || !strings.HasPrefix((*errs)[0], "fail: boom") || !strings.HasPrefix((*errs)[1], "panic: panic: bad") {
		t.Fatalf("errors = %q", *errs)
	}
}

func TestParseAttrs(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{` id="3" title='A b'`, "id=3|title=A b"},
		{` id=3 class=x`, "class=x|id=3"},
		{` Key="v"`, "key=v"},
		{` first second="2" third`, "0=first|1=third|second=2"},
		{` title=&quot;Tom &amp; Jerry&quot;`, "title=Tom & Jerry"},
		{` title=“Smart quotes”`, "title=Smart quotes"},
		{` empty=""`, "empty="},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			r, _ := newTestRegistry(t)
			got := string(r.Render(context.Background(), "[attrs"+tt.in+"]", nil))
			want := template.HTMLEscapeString(tt.want)
			if got != want {
				t.Fatalf("attrs %q = %q, want %q", tt.in, got, want)
			}
		})
	}
}

func TestParseAttrsUnterminated(t *testing.T) {
	if got := parseAttrs(` a="x b='y`); got["a"] != "x b='y" {
		t.Fatalf("got %q", got)
	}
}

func TestAttrsHelpers(t *testing.T) {
	a := Attrs{"n": "7", "bad": "x", "on": "yes", "off": "0", "blank": " "}
	tests := []struct {
		name string
		got  any
		want any
	}{
		{"int", a.Int("n", 1), 7},
		{"int fallback", a.Int("bad", 1), 1},
		{"bool yes", a.Bool("on", false), true},
		{"bool 0", a.Bool("off", true), false},
		{"bool missing", a.Bool("none", true), true},
		{"get blank", a.Get("blank", "d"), "d"},
		{"get value", a.Get("n", "d"), "7"},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s: got %v want %v", tt.name, tt.got, tt.want)
		}
	}
}

func TestRegisterValidation(t *testing.T) {
	h := func(*Context, Shortcode) (template.HTML, error) { return "", nil }
	tests := []struct {
		name    string
		def     Definition
		wantErr error
	}{
		{"valid", Definition{Name: "ok-1", Handler: h}, nil},
		{"trims and lowercases", Definition{Name: " Upper ", Handler: h}, nil},
		{"empty", Definition{Name: "", Handler: h}, ErrInvalidName},
		{"starts with digit", Definition{Name: "1x", Handler: h}, ErrInvalidName},
		{"space", Definition{Name: "a b", Handler: h}, ErrInvalidName},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRegistry(nil)
			_, err := r.Register(tt.def)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
	r := NewRegistry(nil)
	if _, err := r.Register(Definition{Name: "x"}); err == nil {
		t.Fatal("nil handler accepted")
	}
	r.MustRegister(Definition{Name: "x", Handler: h})
	if _, err := r.Register(Definition{Name: "x", Handler: h}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate err = %v", err)
	}
}

func TestUnregisterStaleHandle(t *testing.T) {
	h := func(*Context, Shortcode) (template.HTML, error) { return "v1", nil }
	r := NewRegistry(nil)
	old := r.MustRegister(Definition{Name: "x", Handler: h})
	if !r.Unregister(old) {
		t.Fatal("first unregister failed")
	}
	r.MustRegister(Definition{Name: "x", Handler: h})
	if r.Unregister(old) {
		t.Fatal("stale handle removed newer registration")
	}
	if !r.Has("x") {
		t.Fatal("registration lost")
	}
	var nilReg *Registry
	if nilReg.Unregister(old) || nilReg.Has("x") || nilReg.List() != nil {
		t.Fatal("nil registry should be inert")
	}
	if got := nilReg.Render(context.Background(), "[x]", nil); got != "[x]" {
		t.Fatalf("nil registry render = %q", got)
	}
}

func TestListSortedWithoutHandlers(t *testing.T) {
	r, _ := newTestRegistry(t)
	list := r.List()
	if len(list) != 6 {
		t.Fatalf("len = %d", len(list))
	}
	for i, d := range list {
		if d.Handler != nil {
			t.Fatalf("%s exposes handler", d.Name)
		}
		if i > 0 && list[i-1].Name > d.Name {
			t.Fatal("not sorted")
		}
	}
}

func TestDepthLimit(t *testing.T) {
	r := NewRegistry(nil)
	r.MustRegister(Definition{Name: "loop", Handler: func(c *Context, _ Shortcode) (template.HTML, error) {
		return "<i>" + c.Render("[loop]") + "</i>", nil
	}})
	got := string(r.Render(context.Background(), "[loop]", nil))
	if strings.Count(got, "<i>") != MaxDepth || !strings.Contains(got, "[loop]") {
		t.Fatalf("depth output = %q", got)
	}
}

func TestTagBudget(t *testing.T) {
	r, _ := newTestRegistry(t)
	in := strings.Repeat("[year]", maxTagsPerRender+5)
	got := string(r.Render(context.Background(), in, nil))
	if strings.Count(got, "2026") != maxTagsPerRender || strings.Count(got, "[year]") != 5 {
		t.Fatalf("budget not enforced: %d expanded", strings.Count(got, "2026"))
	}
}

func TestContextData(t *testing.T) {
	type key struct{}
	r := NewRegistry(nil)
	r.MustRegister(Definition{Name: "ctx", Handler: func(c *Context, _ Shortcode) (template.HTML, error) {
		return template.HTML(fmt.Sprintf("%v-%v-%d", c.Context().Value(key{}), c.Data(), c.Depth())), nil
	}})
	ctx := context.WithValue(context.Background(), key{}, "req")
	if got := r.Render(ctx, "[ctx]", "page"); got != "req-page-1" {
		t.Fatalf("got %q", got)
	}
	var nilCtx *Context
	if nilCtx.Context() == nil || nilCtx.Data() != nil || nilCtx.Render("[x]") != "[x]" {
		t.Fatal("nil context should be inert")
	}
}

func TestStrip(t *testing.T) {
	r, _ := newTestRegistry(t)
	tests := []struct{ in, want string }{
		{"a [hello] b", "a  b"},
		{"x[box]gone[/box]y", "xy"},
		{"keep [unknown] and [/box]", "keep [unknown] and [/box]"},
		{"none", "none"},
	}
	for _, tt := range tests {
		if got := r.Strip(tt.in); got != tt.want {
			t.Errorf("Strip(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	r, _ := newTestRegistry(t)
	h := func(*Context, Shortcode) (template.HTML, error) { return "z", nil }
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			handle, err := r.Register(Definition{Name: fmt.Sprintf("dyn%d", i), Handler: h})
			if err == nil {
				r.Unregister(handle)
			}
		}(i)
		go func() {
			defer wg.Done()
			_ = r.Render(context.Background(), "[hello][box]x[/box]", nil)
			_ = r.List()
		}()
	}
	wg.Wait()
}
