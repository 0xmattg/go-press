// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

// Package widget defines the widget types extensions contribute to theme
// widget areas (sidebars, footers).
//
// Core only keeps the catalog of types. Storing widget instances, the admin
// screen and rendering an area belong to the widgets plugin, which answers the
// hook.WidgetAreaRender and hook.WidgetAreaHas filters that the theme
// functions widgetArea and hasWidgets apply.
//
// A plugin adds a type on Activate and removes it on Deactivate:
//
//	h, err := e.Widgets.Register(widget.Type{
//		Name:  "newsletter",
//		Label: "Newsletter form",
//		Fields: []widget.Field{{Name: "button", Label: "Button text", Default: "Subscribe"}},
//		Render: func(rc *widget.RenderContext, in widget.Instance) (template.HTML, error) {
//			return template.HTML("<form>…</form>"), nil
//		},
//	})
//	…
//	e.Widgets.Unregister(h)
package widget

import (
	"context"
	"html/template"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// FieldKind is the input an admin uses to edit a setting.
type FieldKind string

// Field kinds understood by the widgets admin screen.
const (
	FieldText     FieldKind = "text"
	FieldTextarea FieldKind = "textarea"
	FieldNumber   FieldKind = "number"
	FieldSelect   FieldKind = "select"
	FieldCheckbox FieldKind = "checkbox"
)

// Option is one choice of a FieldSelect field.
type Option struct {
	Value string
	Label string
}

// Field describes one setting of a widget type.
type Field struct {
	Name    string
	Label   string
	Kind    FieldKind // empty means FieldText
	Default string
	Help    string
	Options []Option // FieldSelect only
}

// Settings holds a widget instance's saved setting values.
type Settings map[string]string

// Get returns the value for key, or def when it is missing or blank.
func (s Settings) Get(key, def string) string {
	if v, ok := s[key]; ok && strings.TrimSpace(v) != "" {
		return v
	}
	return def
}

// Int returns the value for key as an int, or def when it is missing or not a
// number.
func (s Settings) Int(key string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s[key]))
	if err != nil {
		return def
	}
	return n
}

// Bool reports whether the value for key is a true-ish string ("1", "true",
// "on", "yes"), or def when it is missing.
func (s Settings) Bool(key string, def bool) bool {
	v, ok := s[key]
	if !ok {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}

// Instance is one widget placed in an area.
type Instance struct {
	ID       uint
	Area     string
	Type     string
	Title    string
	Settings Settings
}

// RenderContext carries the request a widget renders for.
type RenderContext struct {
	// Request is the storefront request, nil outside one (for example in
	// tests or previews).
	Request *gin.Context
	// Data is the page data the theme passed to widgetArea.
	Data any
}

// Context returns the request context, or context.Background without a
// request.
func (rc *RenderContext) Context() context.Context {
	if rc == nil || rc.Request == nil || rc.Request.Request == nil {
		return context.Background()
	}
	return rc.Request.Request.Context()
}

// Renderer renders the body of a widget instance. The returned HTML is
// trusted: renderers must escape values that come from settings unless the
// type deliberately allows raw HTML.
type Renderer func(rc *RenderContext, in Instance) (template.HTML, error)

// Type is a kind of widget an admin can place in an area.
type Type struct {
	Name        string
	Label       string
	Description string
	Fields      []Field
	Render      Renderer
}

// Defaults returns the type's default setting values.
func (t Type) Defaults() Settings {
	out := make(Settings, len(t.Fields))
	for _, f := range t.Fields {
		out[f.Name] = f.Default
	}
	return out
}
