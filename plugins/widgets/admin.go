package widgets

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/0xmattg/go-press/core/admin"
	"github.com/0xmattg/go-press/core/widget"
	"github.com/0xmattg/go-press/pkg/logger"
)

const adminBasePath = "/admin/widgets"

func (p *Plugin) registerAdminRoutes(r *gin.Engine) {
	auth, rbac := p.engine.Auth, p.engine.RBAC
	read := admin.RequirePermission(auth, rbac, capabilityResource, "read")
	create := admin.RequirePermission(auth, rbac, capabilityResource, "create")
	update := admin.RequirePermission(auth, rbac, capabilityResource, "update")
	remove := admin.RequirePermission(auth, rbac, capabilityResource, "delete")

	r.GET(adminBasePath, read, p.handleList)
	r.POST(adminBasePath, create, p.handleCreate)
	r.GET(adminBasePath+"/:id", read, p.handleEdit)
	r.POST(adminBasePath+"/:id", update, p.handleUpdate)
	r.POST(adminBasePath+"/:id/move", update, p.handleMove)
	r.POST(adminBasePath+"/:id/delete", remove, p.handleDelete)
}

// areaView groups the widgets of one area for the list page.
type areaView struct {
	Name, Label, Description string
	Undeclared               bool
	Widgets                  []rowView
}

type rowView struct {
	ID                     uint
	Title, Type, TypeLabel string
	Language               string
	Active, Known          bool
}

// fieldView is one settings input on the edit page.
type fieldView struct {
	widget.Field
	Value string
}

func (p *Plugin) handleList(c *gin.Context) {
	rows, err := p.repo.List()
	if err != nil {
		logger.Error("widgets: list", "error", err)
		c.String(http.StatusInternalServerError, p.adminT("plugin.widgets.error.load"))
		return
	}
	p.renderAdmin(c, "widgets", p.adminT("plugin.widgets.title"), gin.H{
		"Areas": p.buildAreas(rows),
		"Types": p.registry().List(),
	})
}

// buildAreas lists the theme's declared areas first, then any area that
// still holds widgets but is no longer declared (e.g. after a theme switch).
func (p *Plugin) buildAreas(rows []Widget) []areaView {
	declared := p.engine.ActiveThemeWidgetAreas()
	if len(declared) == 0 {
		declared = defaultAreas()
	}
	areas := make([]areaView, 0, len(declared))
	index := map[string]int{}
	for _, a := range declared {
		index[a.Name] = len(areas)
		areas = append(areas, areaView{Name: a.Name, Label: a.Label, Description: a.Description})
	}
	reg := p.registry()
	for _, w := range rows {
		i, ok := index[w.Area]
		if !ok {
			i = len(areas)
			index[w.Area] = i
			areas = append(areas, areaView{Name: w.Area, Label: w.Area, Undeclared: true})
		}
		typ, known := reg.Get(w.Type)
		label := w.Type
		if known {
			label = typ.Label
		}
		areas[i].Widgets = append(areas[i].Widgets, rowView{
			ID: w.ID, Title: w.Title, Type: w.Type, TypeLabel: label,
			Language: w.Language, Active: w.Active, Known: known,
		})
	}
	return areas
}

func (p *Plugin) handleCreate(c *gin.Context) {
	area := c.PostForm("area")
	typ, ok := p.registry().Get(c.PostForm("type"))
	if !validArea(area) || !ok {
		p.redirect(c, adminBasePath, "", p.adminT("plugin.widgets.error.invalid_type"))
		return
	}
	settings, err := encodeSettings(typ.Defaults())
	if err != nil {
		p.redirect(c, adminBasePath, "", p.adminT("plugin.widgets.error.save"))
		return
	}
	row := &Widget{Area: area, Type: typ.Name, Title: typ.Label, Settings: settings, Active: true}
	if err := p.repo.Create(row); err != nil {
		logger.Error("widgets: create", "error", err)
		p.redirect(c, adminBasePath, "", p.adminT("plugin.widgets.error.save"))
		return
	}
	p.redirect(c, editPath(row.ID), p.adminT("plugin.widgets.created"), "")
}

func (p *Plugin) handleEdit(c *gin.Context) {
	row, ok := p.loadRow(c)
	if !ok {
		return
	}
	typ, known := p.registry().Get(row.Type)
	current := row.Instance().Settings
	fields := []fieldView{}
	if known {
		for _, f := range p.fieldsFor(typ) {
			fields = append(fields, fieldView{Field: f, Value: current.Get(f.Name, f.Default)})
		}
	}
	areas := p.buildAreas([]Widget{*row})
	p.renderAdmin(c, "widget-edit", p.adminT("plugin.widgets.edit.title"), gin.H{
		"Widget": row, "Type": typ, "Known": known, "Fields": fields, "Areas": areas,
	})
}

func (p *Plugin) handleUpdate(c *gin.Context) {
	row, ok := p.loadRow(c)
	if !ok {
		return
	}
	typ, known := p.registry().Get(row.Type)
	if !known {
		p.redirect(c, editPath(row.ID), "", p.adminT("plugin.widgets.error.invalid_type"))
		return
	}
	if err := c.Request.ParseForm(); err != nil {
		p.redirect(c, editPath(row.ID), "", p.adminT("plugin.widgets.error.invalid_form"))
		return
	}
	in, err := parseEditForm(c.Request.PostForm, p.fieldsFor(typ))
	if err != nil {
		p.redirect(c, editPath(row.ID), "", p.formErrorMessage(err))
		return
	}
	encoded, err := encodeSettings(in.Settings)
	if err != nil {
		p.redirect(c, editPath(row.ID), "", p.adminT("plugin.widgets.error.save"))
		return
	}
	row.Area, row.Title, row.Language, row.Active, row.Settings = in.Area, in.Title, in.Language, in.Active, encoded
	if err := p.repo.Update(row); err != nil {
		logger.Error("widgets: update", "id", row.ID, "error", err)
		p.redirect(c, editPath(row.ID), "", p.adminT("plugin.widgets.error.save"))
		return
	}
	p.redirect(c, editPath(row.ID), p.adminT("plugin.widgets.saved"), "")
}

func (p *Plugin) handleMove(c *gin.Context) {
	row, ok := p.loadRow(c)
	if !ok {
		return
	}
	if err := p.repo.Move(row.ID, c.PostForm("dir") != "down"); err != nil {
		logger.Error("widgets: move", "id", row.ID, "error", err)
		p.redirect(c, adminBasePath, "", p.adminT("plugin.widgets.error.save"))
		return
	}
	p.redirect(c, adminBasePath, "", "")
}

func (p *Plugin) handleDelete(c *gin.Context) {
	row, ok := p.loadRow(c)
	if !ok {
		return
	}
	if err := p.repo.Delete(row.ID); err != nil {
		logger.Error("widgets: delete", "id", row.ID, "error", err)
		p.redirect(c, adminBasePath, "", p.adminT("plugin.widgets.error.save"))
		return
	}
	p.redirect(c, adminBasePath, p.adminT("plugin.widgets.deleted"), "")
}

// loadRow resolves :id, answering 404 itself when the widget is missing.
func (p *Plugin) loadRow(c *gin.Context) (*Widget, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err == nil && id > 0 {
		row, getErr := p.repo.Get(uint(id))
		if getErr == nil {
			return row, true
		}
		if !errors.Is(getErr, ErrNotFound) {
			logger.Error("widgets: load", "id", id, "error", getErr)
			c.String(http.StatusInternalServerError, p.adminT("plugin.widgets.error.load"))
			return nil, false
		}
	}
	c.String(http.StatusNotFound, p.adminT("plugin.widgets.error.not_found"))
	return nil, false
}

// fieldsFor returns the type's fields with dynamic options filled in. The
// type's own slice is never modified.
func (p *Plugin) fieldsFor(typ widget.Type) []widget.Field {
	fields := make([]widget.Field, len(typ.Fields))
	copy(fields, typ.Fields)
	for i, f := range fields {
		if typ.Name == "menu" && f.Name == "menu_id" {
			fields[i].Options = p.menuOptions()
		}
	}
	return fields
}

func (p *Plugin) menuOptions() []widget.Option {
	if p.engine == nil || p.engine.Menus == nil {
		return nil
	}
	menus, err := p.engine.Menus.GetAll()
	if err != nil {
		logger.Error("widgets: list menus", "error", err)
		return nil
	}
	opts := make([]widget.Option, 0, len(menus))
	for _, m := range menus {
		opts = append(opts, widget.Option{Value: strconv.FormatUint(uint64(m.ID), 10), Label: m.Name})
	}
	return opts
}

func (p *Plugin) formErrorMessage(err error) string {
	var fe *fieldError
	field := ""
	if errors.As(err, &fe) {
		field = fe.Field
	}
	key := "plugin.widgets.error.invalid_form"
	switch {
	case errors.Is(err, errInvalidArea):
		key = "plugin.widgets.error.area"
	case errors.Is(err, errInvalidLanguage):
		key = "plugin.widgets.error.language"
	case errors.Is(err, errTitleTooLong):
		key = "plugin.widgets.error.title"
	case errors.Is(err, errValueTooLong), errors.Is(err, errInvalidNumber), errors.Is(err, errInvalidOption):
		return p.adminT("plugin.widgets.error.field", field)
	}
	return p.adminT(key)
}

func (p *Plugin) renderAdmin(c *gin.Context, fragment, title string, data gin.H) {
	data["ExtensionCatalog"] = adminCatalog
	if err := p.engine.Admin.RenderExtensionPageFS(c, p.adminTemplate(fragment), title, "plugin-widgets", data); err != nil {
		logger.Error("widgets: render admin", "page", fragment, "error", err)
		c.String(http.StatusInternalServerError, "admin page unavailable")
	}
}

func (p *Plugin) redirect(c *gin.Context, dest, success, errMsg string) {
	switch {
	case errMsg != "":
		dest += "?error=" + url.QueryEscape(errMsg)
	case success != "":
		dest += "?success=" + url.QueryEscape(success)
	}
	c.Redirect(http.StatusFound, dest)
}

func editPath(id uint) string { return fmt.Sprintf("%s/%d", adminBasePath, id) }
