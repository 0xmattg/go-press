// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package theme

import (
	"fmt"
	"html/template"

	"github.com/0xmattg/go-press/core/hook"
)

// widgetAreaArgs builds the filter arguments shared by widgetArea and
// hasWidgets: area name, page data, then the request when it can be found.
func widgetAreaArgs(area string, data []interface{}) []interface{} {
	var pageData interface{}
	if len(data) > 0 {
		pageData = data[0]
	}
	args := []interface{}{area, pageData}
	if ctx := templateGinContext(pageData); ctx != nil {
		args = append(args, ctx)
	}
	return args
}

// renderWidgetArea implements {{widgetArea "sidebar" .}}: the widgets plugin
// (or any extension) answers hook.WidgetAreaRender with the area's markup.
func renderWidgetArea(hooks *hook.Bus, area string, data []interface{}) template.HTML {
	if hooks == nil || area == "" {
		return ""
	}
	switch v := hooks.ApplyFilter(hook.WidgetAreaRender, template.HTML(""), widgetAreaArgs(area, data)...).(type) {
	case template.HTML:
		return v
	case nil:
		return ""
	default:
		// A filter that returns a plain string is treated as text, never as
		// markup.
		return template.HTML(template.HTMLEscapeString(fmt.Sprint(v)))
	}
}

// areaHasWidgets implements {{if hasWidgets "sidebar" .}}.
func areaHasWidgets(hooks *hook.Bus, area string, data []interface{}) bool {
	if hooks == nil || area == "" {
		return false
	}
	has, _ := hooks.ApplyFilter(hook.WidgetAreaHas, false, widgetAreaArgs(area, data)...).(bool)
	return has
}
