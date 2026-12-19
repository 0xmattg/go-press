// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package widget

import (
	"context"
	"errors"
	"html/template"
	"testing"
)

func noopRender(*RenderContext, Instance) (template.HTML, error) { return "", nil }

func TestRegistryRegister(t *testing.T) {
	tests := []struct {
		name    string
		typ     Type
		wantErr error
	}{
		{"valid", Type{Name: "text", Render: noopRender}, nil},
		{"bad name", Type{Name: "Text!", Render: noopRender}, ErrInvalidType},
		{"no renderer", Type{Name: "html"}, ErrInvalidType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRegistry()
			_, err := r.Register(tt.typ)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestRegistryLifecycle(t *testing.T) {
	r := NewRegistry()
	h, err := r.Register(Type{Name: "b", Label: "beta", Render: noopRender})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Register(Type{Name: "a", Render: noopRender}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Register(Type{Name: "b", Render: noopRender}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate err = %v", err)
	}
	list := r.List()
	if len(list) != 2 || list[0].Name != "a" || list[0].Label != "a" {
		t.Fatalf("List = %+v", list)
	}
	if !r.Unregister(h) || r.Unregister(h) {
		t.Fatal("Unregister should succeed once")
	}
	if _, ok := r.Get("b"); ok {
		t.Fatal("type b still registered")
	}
	h2, _ := r.Register(Type{Name: "b", Render: noopRender})
	if r.Unregister(h) {
		t.Fatal("stale handle removed a newer registration")
	}
	if h2.Name() != "b" || !r.Unregister(h2) {
		t.Fatal("new handle should remove its registration")
	}
	var nilReg *Registry
	if nilReg.List() != nil || nilReg.Unregister(h) {
		t.Fatal("nil registry should be inert")
	}
	if _, ok := nilReg.Get("a"); ok {
		t.Fatal("nil registry Get")
	}
}

func TestSettings(t *testing.T) {
	s := Settings{"n": "7", "bad": "x", "on": "On", "off": "0", "blank": "  "}
	tests := []struct {
		name string
		got  any
		want any
	}{
		{"get", s.Get("n", "d"), "7"},
		{"get blank", s.Get("blank", "d"), "d"},
		{"get missing", s.Get("zzz", "d"), "d"},
		{"int", s.Int("n", 1), 7},
		{"int bad", s.Int("bad", 1), 1},
		{"bool on", s.Bool("on", false), true},
		{"bool off", s.Bool("off", true), false},
		{"bool missing", s.Bool("zzz", true), true},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s = %v, want %v", tt.name, tt.got, tt.want)
		}
	}
}

func TestTypeDefaultsAndContext(t *testing.T) {
	typ := Type{Fields: []Field{{Name: "a", Default: "1"}, {Name: "b"}}}
	d := typ.Defaults()
	if d["a"] != "1" || d["b"] != "" || len(d) != 2 {
		t.Fatalf("Defaults = %v", d)
	}
	var rc *RenderContext
	if rc.Context() != context.Background() {
		t.Fatal("nil RenderContext should use Background")
	}
}
