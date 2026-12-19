package widgets

import coreTheme "github.com/0xmattg/go-press/core/theme"

// defaultAreas is used when the active theme declares no widget areas, so
// the admin still offers somewhere to place widgets.
func defaultAreas() []coreTheme.WidgetAreaConfig {
	return []coreTheme.WidgetAreaConfig{
		{Name: "sidebar", Label: "Sidebar"},
		{Name: "footer", Label: "Footer"},
	}
}
