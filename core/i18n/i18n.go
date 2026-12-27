// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

// Package i18n provides core-level internationalization for GoPress.
//
// This is a SYSTEM-LEVEL package - always available regardless of plugins.
// All theme developers use the same convention:
//
//  1. Provide locales/*.json in the theme directory (default translations)
//  2. Use {{T .Ctx "message_key"}} in templates
//
// The multilang plugin (optional) extends this with:
//   - DB override layer (admin can edit translations without touching files)
//   - Per-request language detection (URL prefix, cookie, Accept-Language)
//   - Multiple active languages
//
// Without multilang, the site uses config.Site.Language as the single language.
package i18n

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/0xmattg/go-press/pkg/logger"

	"github.com/gin-gonic/gin"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

const (
	// CtxKeyLang is the gin.Context key for the current request language.
	CtxKeyLang = "current_lang"

	// CtxKeyLocalizer is the gin.Context key for the i18n localizer.
	CtxKeyLocalizer = "i18n_localizer"

	// OptMsgPrefix is the internal bundle key prefix for translatable options.
	// This avoids collision between locale-file message IDs and option keys.
	OptMsgPrefix = "_opt."
)

// Manager is the core i18n manager. One instance per Engine.
//
// go-i18n bundles are not safe to modify while localizers read them, and
// requests localize concurrently with theme switches and translation saves.
// Manager therefore keeps the source messages in three layers and publishes a
// freshly built, never-mutated bundle through an atomic pointer after every
// change. Localizers keep the bundle they were created with, so in-flight
// requests finish against a consistent snapshot.
//
// Layers are applied lowest to highest priority:
//   - theme: the active theme's locale files, replaced wholesale on activation
//     so messages from a previous theme never linger;
//   - extension: namespaced plugin locale catalogs;
//   - override: runtime overrides such as database-managed translations.
type Manager struct {
	mu          sync.Mutex // serializes layer updates and bundle rebuilds
	bundle      atomic.Pointer[goi18n.Bundle]
	defaultLang string

	themeLayer     messageLayer
	extensionLayer messageLayer
	overrideLayer  messageLayer
}

// messageLayer maps language code → message ID → message.
type messageLayer map[string]map[string]goi18n.Message

func (l messageLayer) merge(langCode string, msgs []*goi18n.Message) messageLayer {
	if l == nil {
		l = make(messageLayer)
	}
	byID := l[langCode]
	if byID == nil {
		byID = make(map[string]goi18n.Message, len(msgs))
		l[langCode] = byID
	}
	for _, msg := range msgs {
		if msg != nil && msg.ID != "" {
			byID[msg.ID] = *msg
		}
	}
	return l
}

// NewManager creates a new i18n Manager with the given default language.
func NewManager(defaultLang string) *Manager {
	if defaultLang == "" {
		defaultLang = "en"
	}
	m := &Manager{defaultLang: defaultLang}
	m.mu.Lock()
	m.rebuildLocked()
	m.mu.Unlock()
	return m
}

// DefaultLang returns the configured default language code.
func (m *Manager) DefaultLang() string {
	return m.defaultLang
}

// Bundle returns the current go-i18n Bundle snapshot. The snapshot is shared
// with in-flight requests and must be treated as read-only; use AddMessages or
// LoadLocalesFS to change translations.
func (m *Manager) Bundle() *goi18n.Bundle {
	return m.current()
}

// current returns the published bundle, building an empty one for a
// zero-value Manager.
func (m *Manager) current() *goi18n.Bundle {
	if b := m.bundle.Load(); b != nil {
		return b
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if b := m.bundle.Load(); b == nil {
		m.rebuildLocked()
	}
	return m.bundle.Load()
}

// bundleTag maps a language code to the tag its messages are filed under.
// go-i18n reads a message from a single tag, so spellings of one language, such
// as a theme's zh.json and a site set to zh-CN, have to share one. The bundle's
// default language counts too: go-i18n matches it even without messages.
func bundleTag(langCode string) language.Tag {
	return language.Make(NormalizeLanguage(langCode, DefaultUILanguage))
}

// rebuildLocked builds a new bundle from all layers and publishes it. Callers
// hold m.mu.
func (m *Manager) rebuildLocked() {
	b := goi18n.NewBundle(bundleTag(m.defaultLang))
	b.RegisterUnmarshalFunc("json", json.Unmarshal)
	for _, layer := range []messageLayer{m.themeLayer, m.extensionLayer, m.overrideLayer} {
		langs := make([]string, 0, len(layer))
		for langCode := range layer {
			langs = append(langs, langCode)
		}
		sort.Strings(langs)
		for _, langCode := range langs {
			byID := layer[langCode]
			msgs := make([]*goi18n.Message, 0, len(byID))
			for _, msg := range byID {
				msg := msg
				msgs = append(msgs, &msg)
			}
			if err := b.AddMessages(bundleTag(langCode), msgs...); err != nil {
				logger.Warn("i18n: failed to add messages", "lang", langCode, "error", err)
			}
		}
	}
	m.bundle.Store(b)
}

// LoadThemeLocales loads all locale JSON files from a theme's locales/ directory.
// Expected format: locales/en.json, locales/zh.json, etc.
// Each file contains a flat map: {"key": "value", ...}
//
// The result replaces the whole theme layer, so switching to a theme without
// a given key (or without locales at all) no longer falls back to the previous
// theme's text.
func (m *Manager) LoadThemeLocales(themeDir string) {
	if themeDir == "" {
		themeDir = "."
	}
	m.LoadThemeLocalesFS(os.DirFS(themeDir))
}

// LoadThemeLocalesFS is LoadThemeLocales for a theme filesystem rooted at the
// theme directory; it reads locales/*.json. A nil filesystem clears the theme
// layer. It is PrepareThemeLocales followed by SetThemeLocales.
func (m *Manager) LoadThemeLocalesFS(themeFS fs.FS) {
	m.SetThemeLocales(m.PrepareThemeLocales(themeFS))
}

// ThemeLocales is a theme layer read by PrepareThemeLocales and not yet in
// use.
type ThemeLocales struct {
	layer messageLayer
}

// SetThemeLocales makes prepared theme messages the active theme layer. It
// does no I/O, so Engine can call it in the short commit step of a theme
// activation.
func (m *Manager) SetThemeLocales(locales ThemeLocales) {
	layer := locales.layer
	if layer == nil {
		layer = make(messageLayer)
	}
	m.mu.Lock()
	m.themeLayer = layer
	m.rebuildLocked()
	m.mu.Unlock()
}

// PrepareThemeLocales reads a theme's locales/*.json without changing the
// active messages. A nil filesystem prepares an empty layer.
func (m *Manager) PrepareThemeLocales(themeFS fs.FS) ThemeLocales {
	layer := make(messageLayer)
	if themeFS == nil {
		return ThemeLocales{layer: layer}
	}
	const localesDir = "locales"
	entries, err := fs.ReadDir(themeFS, localesDir)
	if err != nil {
		return ThemeLocales{layer: layer}
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		langCode := strings.TrimSuffix(name, ".json")
		filePath := path.Join(localesDir, name)

		data, err := fs.ReadFile(themeFS, filePath)
		if err != nil {
			logger.Warn("i18n: failed to read locale file", "file", filePath, "error", err)
			continue
		}

		var flat map[string]string
		if err := json.Unmarshal(data, &flat); err != nil {
			logger.Warn("i18n: failed to parse locale file", "file", filePath, "error", err)
			continue
		}

		msgs := make([]*goi18n.Message, 0, len(flat))
		for k, v := range flat {
			msgs = append(msgs, &goi18n.Message{ID: k, Other: v})
		}

		layer.merge(langCode, msgs)
		logger.Info("i18n: loaded theme locale", "lang", langCode, "keys", len(msgs))
	}
	return ThemeLocales{layer: layer}
}

// ThemeMessages returns a copy of the active theme's locale messages as
// language code → message ID → text, exactly as loaded from the theme's
// locales/*.json (language codes are the file names). Overrides and extension
// catalogs are not included. Callers may modify the result.
func (m *Manager) ThemeMessages() map[string]map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]map[string]string, len(m.themeLayer))
	for lang, byID := range m.themeLayer {
		msgs := make(map[string]string, len(byID))
		for id, msg := range byID {
			msgs[id] = msg.Other
		}
		out[lang] = msgs
	}
	return out
}

// LoadLocalesFS adds flat locale files from an extension-owned filesystem to
// the shared storefront bundle. Plugins use namespaced message IDs so their
// translations can coexist with theme messages without either implementation
// knowing about the other.
func (m *Manager) LoadLocalesFS(localeFS fs.FS, dir string) {
	flatByLang := LoadFlatMessages(localeFS, dir)
	langs := make([]string, 0, len(flatByLang))
	for langCode := range flatByLang {
		langs = append(langs, langCode)
	}
	sort.Strings(langs)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, langCode := range langs {
		flat := flatByLang[langCode]
		msgs := make([]*goi18n.Message, 0, len(flat))
		for key, value := range flat {
			msgs = append(msgs, &goi18n.Message{ID: key, Other: value})
		}
		m.extensionLayer = m.extensionLayer.merge(langCode, msgs)
		logger.Info("i18n: loaded extension locale", "lang", langCode, "keys", len(msgs))
	}
	if len(langs) > 0 {
		m.rebuildLocked()
	}
}

// AddMessages adds (or overrides) messages for a given language.
// Used by plugins to layer DB overrides on top of file defaults.
func (m *Manager) AddMessages(langCode string, msgs []*goi18n.Message) {
	if len(msgs) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.overrideLayer = m.overrideLayer.merge(langCode, msgs)
	m.rebuildLocked()
}

// Translate looks up a message for the current request language.
// Falls back to returning msgID if no translation is found.
func (m *Manager) Translate(c *gin.Context, msgID string) string {
	if c != nil {
		if loc, exists := c.Get(CtxKeyLocalizer); exists {
			if localizer, ok := loc.(*goi18n.Localizer); ok {
				msg, err := localizer.Localize(&goi18n.LocalizeConfig{MessageID: msgID})
				if err == nil {
					return msg
				}
			}
		}
	}

	// Fallback: try default language localizer
	localizer := goi18n.NewLocalizer(m.current(), m.defaultLang)
	msg, err := localizer.Localize(&goi18n.LocalizeConfig{MessageID: msgID})
	if err == nil {
		return msg
	}

	return msgID
}

// NewLocalizer creates a localizer for the given language code.
func (m *Manager) NewLocalizer(lang string) *goi18n.Localizer {
	return goi18n.NewLocalizer(m.current(), lang, m.defaultLang)
}

// TranslateOption returns a translated value for a theme setting key.
// It checks the bundle for an _opt. prefixed override; falls back to defaultValue.
func (m *Manager) TranslateOption(c *gin.Context, key, defaultValue string) string {
	loc, exists := c.Get(CtxKeyLocalizer)
	if !exists {
		return defaultValue
	}
	localizer := loc.(*goi18n.Localizer)
	msg, err := localizer.Localize(&goi18n.LocalizeConfig{MessageID: OptMsgPrefix + key})
	if err == nil && msg != "" {
		return msg
	}
	return defaultValue
}

// TranslateSettings returns a copy of the settings map with translatable keys
// replaced by their translated values for the current request language.
//
// allKeys lists every registered translatable key so that keys absent from
// the settings map (never saved to the Options table) are still checked
// against the i18n bundle. This keeps the "fill missing keys" logic in Core
// rather than requiring each theme to handle it.
func (m *Manager) TranslateSettings(c *gin.Context, settings map[string]string, isTranslatable func(string) bool, allKeys []string) map[string]string {
	if c == nil {
		return settings
	}
	// Ensure every registered translatable key exists in the map so the bundle
	// lookup covers keys that were never saved to the Options table.
	for _, k := range allKeys {
		if _, exists := settings[k]; !exists {
			settings[k] = ""
		}
	}
	result := make(map[string]string, len(settings))
	for k, v := range settings {
		if isTranslatable(k) {
			result[k] = m.TranslateOption(c, k, v)
		} else {
			result[k] = v
		}
	}
	return result
}

// Middleware returns a gin middleware that sets the localizer in the request context.
// Without multilang plugin, it uses the default language for all requests.
// The multilang plugin replaces the localizer with a language-aware one.
func (m *Manager) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, exists := c.Get(CtxKeyLocalizer); !exists {
			localizer := goi18n.NewLocalizer(m.current(), m.defaultLang)
			c.Set(CtxKeyLocalizer, localizer)
		}
		if _, exists := c.Get(CtxKeyLang); !exists {
			c.Set(CtxKeyLang, m.defaultLang)
		}
		c.Next()
	}
}
