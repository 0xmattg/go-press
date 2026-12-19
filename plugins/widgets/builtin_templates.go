package widgets

import (
	"bytes"
	"fmt"
	"html/template"
)

// builtinTemplates renders the markup of the built-in widget types. Using
// html/template keeps every title, URL and label contextually escaped.
var builtinTemplates = template.Must(template.New("widgets").Parse(`
{{define "links"}}<ul class="widget-list">{{range .}}<li><a href="{{.URL}}"{{if .Blank}} target="_blank" rel="noopener"{{end}}>{{.Label}}</a>{{if .Meta}} <span class="widget-meta">{{.Meta}}</span>{{end}}{{if .Children}}{{template "links" .Children}}{{end}}</li>{{end}}</ul>{{end}}
{{define "search"}}<form class="widget-search" action="{{.Action}}" method="get" role="search"><input type="search" name="q" maxlength="80" placeholder="{{.Placeholder}}" aria-label="{{.Placeholder}}"><button type="submit">{{.Button}}</button></form>{{end}}
{{define "wrap"}}<section class="widget widget-{{.Type}}" data-widget-id="{{.ID}}">{{if .Title}}<h3 class="widget-title">{{.Title}}</h3>{{end}}<div class="widget-body">{{.Body}}</div></section>{{end}}
`))

// link is one entry of a list-style widget.
type link struct {
	URL      string
	Label    string
	Meta     string
	Blank    bool
	Children []link
}

func execTemplate(name string, data any) (template.HTML, error) {
	var buf bytes.Buffer
	if err := builtinTemplates.ExecuteTemplate(&buf, name, data); err != nil {
		return "", fmt.Errorf("widgets: render %s: %w", name, err)
	}
	return template.HTML(buf.String()), nil
}

func renderLinks(items []link) (template.HTML, error) {
	if len(items) == 0 {
		return "", nil
	}
	return execTemplate("links", items)
}

// wrapWidget puts one rendered widget body in the standard widget shell
// themes style: section.widget > h3.widget-title + div.widget-body.
func wrapWidget(id uint, typ, title string, body template.HTML) (template.HTML, error) {
	return execTemplate("wrap", struct {
		ID    uint
		Type  string
		Title string
		Body  template.HTML
	}{id, typ, title, body})
}
