// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package widget

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"
)

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// ErrInvalidType is returned for a type with a bad name or no renderer.
var ErrInvalidType = errors.New("widget: invalid type")

// ErrDuplicate is returned when a type name is already registered.
var ErrDuplicate = errors.New("widget: type already registered")

// Handle identifies one registration so only its owner can remove it.
type Handle struct {
	name string
	seq  uint64
}

// Name returns the registered type name.
func (h Handle) Name() string { return h.name }

type entry struct {
	typ Type
	seq uint64
}

// Registry is the concurrency-safe catalog of widget types.
type Registry struct {
	mu    sync.RWMutex
	types map[string]entry
	seq   uint64
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{types: make(map[string]entry)}
}

// Register adds a widget type. Names are 1-64 lowercase letters, digits,
// "-" or "_", starting with a letter.
func (r *Registry) Register(t Type) (Handle, error) {
	if !nameRe.MatchString(t.Name) || t.Render == nil {
		return Handle{}, fmt.Errorf("%w: %q", ErrInvalidType, t.Name)
	}
	if t.Label == "" {
		t.Label = t.Name
	}
	t.Fields = append([]Field(nil), t.Fields...)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.types[t.Name]; exists {
		return Handle{}, fmt.Errorf("%w: %q", ErrDuplicate, t.Name)
	}
	r.seq++
	r.types[t.Name] = entry{typ: t, seq: r.seq}
	return Handle{name: t.Name, seq: r.seq}, nil
}

// Unregister removes the registration h made. It reports false when the type
// is gone or was registered again by someone else.
func (r *Registry) Unregister(h Handle) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.types[h.name]
	if !ok || cur.seq != h.seq {
		return false
	}
	delete(r.types, h.name)
	return true
}

// Get returns the named type.
func (r *Registry) Get(name string) (Type, bool) {
	if r == nil {
		return Type{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.types[name]
	return e.typ, ok
}

// List returns all types sorted by label, then name.
func (r *Registry) List() []Type {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	out := make([]Type, 0, len(r.types))
	for _, e := range r.types {
		out = append(out, e.typ)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Label != out[j].Label {
			return out[i].Label < out[j].Label
		}
		return out[i].Name < out[j].Name
	})
	return out
}
