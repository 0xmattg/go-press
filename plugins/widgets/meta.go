package widgets

import (
	_ "embed"

	"github.com/0xmattg/go-press/core/plugin"
)

//go:embed plugin.toml
var pluginTOML string

// pluginMeta is parsed from plugin.toml; it is the single source of the
// plugin's slug, name and version.
var pluginMeta = plugin.ParseMetaString(pluginTOML)

// PluginName is the plugin slug used for registration.
var PluginName = pluginMeta.Slug
