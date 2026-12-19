// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

// Package shortcode expands WordPress/Botble-style shortcodes such as
// [gallery id="3"] or [faq]...[/faq] inside rendered content.
//
// Plugins register a Definition with the engine's Registry when they activate
// and remove it with the returned Handle when they deactivate. Themes expand
// content with the doShortcode template function. Tags whose name is not
// registered are left in the output untouched, so text that only looks like a
// shortcode is never lost.
//
// Attribute values reach handlers as plain, HTML-decoded text. A handler must
// escape every value it writes back into HTML.
package shortcode

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// MaxDepth bounds how deeply handlers may expand nested shortcodes through
// Context.Render. Deeper content is returned unexpanded.
const MaxDepth = 6

// maxTagsPerRender bounds how many shortcodes one Render call expands, so a
// hostile document cannot make rendering arbitrarily expensive.
const maxTagsPerRender = 500

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// ErrInvalidName is returned for names that are not 1-64 lowercase letters,
// digits, '_' or '-' starting with a letter.
var ErrInvalidName = errors.New("shortcode: invalid name")

// ErrDuplicate is returned when a name is already registered.
var ErrDuplicate = errors.New("shortcode: already registered")

// Handler renders one shortcode occurrence.
type Handler func(c *Context, sc Shortcode) (template.HTML, error)

// Attribute documents one attribute for admin help screens.
type Attribute struct {
	Name        string
	Description string
	Default     string
	Required    bool
}

// Definition describes a shortcode.
type Definition struct {
	// Name is the tag, e.g. "gallery" for [gallery].
	Name string
	// Label and Description are shown on admin help screens.
	Label       string
	Description string
	// Example is a ready-to-paste usage sample.
	Example    string
	Attributes []Attribute
	// Inline marks shortcodes that render inline text. Block shortcodes
	// (the default) that sit alone in a paragraph have the surrounding
	// <p>...</p> removed, because editors wrap every line in one.
	Inline  bool
	Handler Handler
}

// Handle identifies one registration so only its owner can remove it.
type Handle struct {
	name string
	id   uint64
}

type entry struct {
	def Definition
	id  uint64
}

// ErrorReporter receives handler failures. Render never fails as a whole:
// a failing shortcode renders as empty output.
type ErrorReporter func(name string, err error)

// Registry holds the registered shortcodes. It is safe for concurrent use.
type Registry struct {
	mu      sync.RWMutex
	entries map[string]entry
	seq     uint64
	onError ErrorReporter
}

// NewRegistry returns an empty registry. onError may be nil.
func NewRegistry(onError ErrorReporter) *Registry {
	return &Registry{entries: map[string]entry{}, onError: onError}
}

// Register adds def. The name must be unique.
func (r *Registry) Register(def Definition) (Handle, error) {
	def.Name = strings.ToLower(strings.TrimSpace(def.Name))
	if !nameRe.MatchString(def.Name) {
		return Handle{}, fmt.Errorf("%w: %q", ErrInvalidName, def.Name)
	}
	if def.Handler == nil {
		return Handle{}, fmt.Errorf("shortcode: %q has no handler", def.Name)
	}
	def.Attributes = append([]Attribute(nil), def.Attributes...)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.entries[def.Name]; exists {
		return Handle{}, fmt.Errorf("%w: %q", ErrDuplicate, def.Name)
	}
	r.seq++
	r.entries[def.Name] = entry{def: def, id: r.seq}
	return Handle{name: def.Name, id: r.seq}, nil
}

// MustRegister is Register for built-in definitions that cannot be invalid.
func (r *Registry) MustRegister(def Definition) Handle {
	h, err := r.Register(def)
	if err != nil {
		panic(err)
	}
	return h
}

// Unregister removes the registration h made. It reports whether anything
// was removed; a stale handle never removes a newer registration.
func (r *Registry) Unregister(h Handle) bool {
	if r == nil || h.name == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.entries[h.name]; ok && e.id == h.id {
		delete(r.entries, h.name)
		return true
	}
	return false
}

// Has reports whether name is registered.
func (r *Registry) Has(name string) bool {
	_, ok := r.lookup(name)
	return ok
}

// List returns the definitions sorted by name, without their handlers.
func (r *Registry) List() []Definition {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	out := make([]Definition, 0, len(r.entries))
	for _, e := range r.entries {
		d := e.def
		d.Handler = nil
		d.Attributes = append([]Attribute(nil), d.Attributes...)
		out = append(out, d)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (r *Registry) lookup(name string) (Definition, bool) {
	if r == nil {
		return Definition{}, false
	}
	r.mu.RLock()
	e, ok := r.entries[name]
	r.mu.RUnlock()
	return e.def, ok
}

func (r *Registry) report(name string, err error) {
	if r.onError != nil && err != nil {
		r.onError(name, err)
	}
}

// Shortcode is one parsed occurrence passed to a Handler.
type Shortcode struct {
	Name  string
	Attrs Attrs
	// Content is the raw inner HTML of an enclosing shortcode. Call
	// Context.Render on it to expand nested shortcodes.
	Content string
	// Enclosed is true for [name]...[/name].
	Enclosed bool
}

// Context carries request data to handlers.
type Context struct {
	ctx      context.Context
	data     any
	registry *Registry
	depth    int
	budget   *int
}

// Context returns the request context; never nil.
func (c *Context) Context() context.Context {
	if c == nil || c.ctx == nil {
		return context.Background()
	}
	return c.ctx
}

// Data returns the template data the content is rendered with (for themes
// this is the page data, which carries the *gin.Context).
func (c *Context) Data() any {
	if c == nil {
		return nil
	}
	return c.data
}

// Depth is the nesting level of the shortcode being rendered, from 1.
func (c *Context) Depth() int { return c.depth }

// Render expands shortcodes nested in s, such as a handler's Content.
func (c *Context) Render(s string) template.HTML {
	if c == nil || c.registry == nil {
		return template.HTML(s)
	}
	if c.depth >= MaxDepth {
		return template.HTML(s)
	}
	return template.HTML(c.registry.render(c.Context(), s, c.data, c.depth, c.budget))
}

// Attrs are a shortcode's attributes. Positional values are stored under
// "0", "1", ... in order.
type Attrs map[string]string

// Get returns the value for key, or def when it is missing or blank.
func (a Attrs) Get(key, def string) string {
	if v, ok := a[key]; ok && strings.TrimSpace(v) != "" {
		return v
	}
	return def
}

// Int returns key parsed as an integer, or def.
func (a Attrs) Int(key string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(a[key])); err == nil {
		return n
	}
	return def
}

// Bool returns key parsed as a boolean ("1", "true", "yes", "on"), or def.
func (a Attrs) Bool(key string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(a[key])) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}
