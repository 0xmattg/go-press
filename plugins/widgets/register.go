// Package widgets lets admins place widgets in the widget areas a theme
// declares ([[widget_areas]] in theme.toml) and renders them through the
// widgetArea theme function.
//
// Import with blank identifier in main.go:
//
//	import _ "github.com/0xmattg/go-press/plugins/widgets"
package widgets

import "github.com/0xmattg/go-press/core"

func init() {
	core.RegisterPlugin(PluginName, func(engine *core.Engine) {
		engine.LoadPlugin(New())
	})
}
