package widgets

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/0xmattg/go-press/core"
	"github.com/0xmattg/go-press/core/admin"
	"github.com/0xmattg/go-press/core/hook"
	"github.com/0xmattg/go-press/core/plugin"
	"github.com/0xmattg/go-press/core/user"
	"github.com/0xmattg/go-press/core/widget"
	"github.com/0xmattg/go-press/pkg/logger"
)

// capabilityResource is the RBAC resource guarding the widget admin.
const capabilityResource = "widget"

// Plugin manages widget instances and renders theme widget areas.
type Plugin struct {
	engine  *core.Engine
	repo    *Repository
	actions []hook.Handle
	filters []hook.Handle
	grants  []user.CapabilityGrant
	types   []widget.Handle
	// fallbackRegistry serves rendering when no engine registry exists
	// (tests, partially wired engines).
	fallbackRegistry *widget.Registry
}

// New constructs the widgets plugin.
func New() *Plugin { return &Plugin{fallbackRegistry: widget.NewRegistry()} }

// Name/Version/Description are single-sourced from plugin.toml.
func (p *Plugin) Name() string        { return pluginMeta.Slug }
func (p *Plugin) Version() string     { return pluginMeta.Version }
func (p *Plugin) Description() string { return pluginMeta.Description }

// Activate wires storage, widget types, RBAC, admin pages and the theme
// widget-area filters. Every registration is undone in Deactivate.
func (p *Plugin) Activate(app plugin.App) {
	e, ok := app.(*core.Engine)
	if !ok {
		return
	}
	p.engine = e
	p.repo = NewRepository(e.DB)
	if err := p.repo.AutoMigrate(); err != nil {
		logger.Error("widgets: table migration failed", "error", err)
	}
	core.RegisterPluginTable(pluginMeta.Slug, tableWidgets)

	p.registerTypes()

	for _, act := range []string{"create", "read", "update", "delete"} {
		p.grants = append(p.grants, e.RBAC.GrantCapability(user.RoleEditor, capabilityResource, act))
	}
	p.filters = append(p.filters,
		e.Hooks.AddFilter(hook.AdminNavItems, p.contributeNav, 10),
		e.Hooks.AddFilter(hook.WidgetAreaRender, p.areaFilter, 10),
		e.Hooks.AddFilter(hook.WidgetAreaHas, p.hasFilter, 10),
	)
	p.actions = append(p.actions, e.Hooks.AddAction("routes.register", func(_ context.Context, args ...interface{}) {
		if len(args) > 0 {
			if r, ok := args[0].(*gin.Engine); ok {
				p.registerAdminRoutes(r)
			}
		}
	}, 10))
	logger.Info("widgets activated", "version", p.Version())
}

// registerTypes adds the built-in widget types to the engine registry.
func (p *Plugin) registerTypes() {
	reg := p.registry()
	for _, t := range p.builtinTypes() {
		h, err := reg.Register(t)
		if err != nil {
			logger.Error("widgets: register type", "type", t.Name, "error", err)
			continue
		}
		p.types = append(p.types, h)
	}
}

// Deactivate removes every runtime registration.
func (p *Plugin) Deactivate(app plugin.App) {
	e, ok := app.(*core.Engine)
	if !ok {
		return
	}
	for _, h := range p.actions {
		e.Hooks.RemoveAction(h)
	}
	for _, h := range p.filters {
		e.Hooks.RemoveFilter(h)
	}
	for _, g := range p.grants {
		e.RBAC.RevokeCapabilityGrant(g)
	}
	reg := p.registry()
	for _, h := range p.types {
		reg.Unregister(h)
	}
	p.actions, p.filters, p.grants, p.types = nil, nil, nil, nil
	logger.Info("widgets deactivated")
}

func (p *Plugin) contributeNav(value interface{}, args ...interface{}) interface{} {
	items, ok := value.([]admin.AdminMenuItem)
	if !ok {
		return value
	}
	lang := p.adminLanguage()
	if len(args) > 1 {
		if supplied, ok := args[1].(string); ok && supplied != "" {
			lang = supplied
		}
	}
	return append(items,
		admin.AdminMenuItem{Section: adminCatalog.T(lang, "plugin.widgets.nav.section")},
		admin.AdminMenuItem{
			Label:    adminCatalog.T(lang, "plugin.widgets.nav.widgets"),
			URL:      adminBasePath,
			Active:   "plugin-widgets",
			Icon:     navIcon,
			Resource: capabilityResource,
			Action:   "read",
		},
	)
}

const navIcon = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="7" height="9" rx="1"/><rect x="14" y="3" width="7" height="5" rx="1"/><rect x="14" y="12" width="7" height="9" rx="1"/><rect x="3" y="16" width="7" height="5" rx="1"/></svg>`

// Compile-time contract checks.
var (
	_ plugin.Plugin         = (*Plugin)(nil)
	_ plugin.AssetsProvider = (*Plugin)(nil)
)
