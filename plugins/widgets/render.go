package widgets

import (
	"html/template"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/0xmattg/go-press/core/widget"
	"github.com/0xmattg/go-press/pkg/logger"
)

// renderContextFromArgs builds the widget render context from the filter
// arguments documented on hook.WidgetAreaRender: area, page data, gin ctx.
func renderContextFromArgs(args []interface{}) (string, *widget.RenderContext) {
	rc := &widget.RenderContext{}
	area := ""
	if len(args) > 0 {
		area, _ = args[0].(string)
	}
	if len(args) > 1 {
		rc.Data = args[1]
	}
	if len(args) > 2 {
		rc.Request, _ = args[2].(*gin.Context)
	}
	return strings.TrimSpace(area), rc
}

// areaFilter backs hook.WidgetAreaRender. It appends the area's widgets to
// whatever earlier filters produced.
func (p *Plugin) areaFilter(value interface{}, args ...interface{}) interface{} {
	prev, _ := value.(template.HTML)
	area, rc := renderContextFromArgs(args)
	if area == "" || p.repo == nil {
		return prev
	}
	return prev + p.renderArea(area, rc)
}

// hasFilter backs hook.WidgetAreaHas.
func (p *Plugin) hasFilter(value interface{}, args ...interface{}) interface{} {
	if has, _ := value.(bool); has {
		return true
	}
	area, rc := renderContextFromArgs(args)
	if area == "" || p.repo == nil {
		return false
	}
	rows, err := p.repo.ActiveInArea(area, p.currentLanguage(rc))
	if err != nil {
		logger.Error("widgets: load area", "area", area, "error", err)
		return false
	}
	return len(rows) > 0
}

func (p *Plugin) renderArea(area string, rc *widget.RenderContext) template.HTML {
	rows, err := p.repo.ActiveInArea(area, p.currentLanguage(rc))
	if err != nil {
		logger.Error("widgets: load area", "area", area, "error", err)
		return ""
	}
	var b strings.Builder
	for _, row := range rows {
		b.WriteString(string(p.renderOne(rc, row.Instance())))
	}
	return template.HTML(b.String())
}

// renderOne renders a single instance; failures are logged and skipped so
// one broken widget never takes the page down.
func (p *Plugin) renderOne(rc *widget.RenderContext, in widget.Instance) template.HTML {
	typ, ok := p.registry().Get(in.Type)
	if !ok || typ.Render == nil {
		return ""
	}
	settings := typ.Defaults()
	for k, v := range in.Settings {
		settings[k] = v
	}
	in.Settings = settings
	body, err := typ.Render(rc, in)
	if err != nil {
		logger.Error("widgets: render widget", "id", in.ID, "type", in.Type, "error", err)
		return ""
	}
	if strings.TrimSpace(string(body)) == "" {
		return ""
	}
	out, err := wrapWidget(in.ID, in.Type, in.Title, body)
	if err != nil {
		logger.Error("widgets: wrap widget", "id", in.ID, "error", err)
		return ""
	}
	return out
}

func (p *Plugin) registry() *widget.Registry {
	if p.engine != nil && p.engine.Widgets != nil {
		return p.engine.Widgets
	}
	return p.fallbackRegistry
}
