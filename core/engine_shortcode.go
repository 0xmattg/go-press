// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package core

import (
	"context"
	"html/template"

	"github.com/0xmattg/go-press/core/shortcode"
	"github.com/0xmattg/go-press/pkg/logger"
)

func newShortcodeRegistry() *shortcode.Registry {
	return shortcode.NewRegistry(func(name string, err error) {
		logger.Warn("shortcode render failed", "shortcode", name, "error", err)
	})
}

// RenderShortcodes expands registered shortcodes in content. It backs the
// doShortcode theme function. An engine without a registry returns content
// unchanged.
func (e *Engine) RenderShortcodes(ctx context.Context, content string, data any) template.HTML {
	if e == nil || e.Shortcodes == nil {
		return template.HTML(content)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return e.Shortcodes.Render(ctx, content, data)
}

// StripShortcodes removes registered shortcodes from content, for excerpts
// and other plain-text contexts.
func (e *Engine) StripShortcodes(content string) string {
	if e == nil || e.Shortcodes == nil {
		return content
	}
	return e.Shortcodes.Strip(content)
}
