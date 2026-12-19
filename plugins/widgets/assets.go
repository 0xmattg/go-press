package widgets

import (
	"embed"
	"io/fs"

	"github.com/0xmattg/go-press/core/admin"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
)

// widgetFiles holds the plugin's admin templates and locales.
//
//go:embed templates locales
var widgetFiles embed.FS

// adminCatalog translates the plugin's admin screens.
var adminCatalog = coreI18n.NewCatalog(
	coreI18n.DefaultUILanguage,
	coreI18n.LoadFlatMessages(widgetFiles, "locales/admin"),
)

// Assets implements plugin.AssetsProvider.
func (p *Plugin) Assets() fs.FS { return widgetFiles }

// files returns the plugin filesystem as core resolves it, or the embedded
// files before Activate.
func (p *Plugin) files() fs.FS {
	if p != nil && p.engine != nil {
		if fsys := p.engine.PluginFS(p); fsys != nil {
			return fsys
		}
	}
	return widgetFiles
}

func (p *Plugin) adminTemplate(fragment string) admin.TemplateRef {
	return admin.TemplateRef{FS: p.files(), Name: "templates/admin/" + fragment + ".tmpl"}
}

func (p *Plugin) adminLanguage() string {
	if p != nil && p.engine != nil && p.engine.Options != nil {
		return coreI18n.NormalizeLanguage(
			p.engine.Options.GetDefault("admin_language", coreI18n.DefaultUILanguage),
			coreI18n.DefaultUILanguage,
		)
	}
	return coreI18n.DefaultUILanguage
}

func (p *Plugin) adminT(key string, args ...interface{}) string {
	return adminCatalog.T(p.adminLanguage(), key, args...)
}
