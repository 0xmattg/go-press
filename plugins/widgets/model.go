package widgets

import (
	"encoding/json"
	"time"

	"github.com/0xmattg/go-press/core/widget"
	"github.com/0xmattg/go-press/pkg/dbprefix"
)

// tableWidgets is the base name of the widget instance table.
const tableWidgets = "widgets"

func tbl(name string) string { return dbprefix.PluginTable(pluginMeta.Slug, name) }

// Widget is one widget instance placed in a theme widget area.
type Widget struct {
	ID        uint   `gorm:"primaryKey"`
	Area      string `gorm:"size:64;not null;index"`
	Type      string `gorm:"size:64;not null"`
	Title     string `gorm:"size:255"`
	Settings  string `gorm:"type:text"`
	SortOrder int    `gorm:"not null;default:0"`
	// Language limits the widget to one front-end language; empty shows it
	// in every language.
	Language  string `gorm:"size:16;not null;default:''"`
	Active    bool   `gorm:"not null;default:true"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

// TableName keeps the table inside the plugin namespace and site prefix.
func (Widget) TableName() string { return tbl(tableWidgets) }

// Instance converts the row to the core widget model.
func (w Widget) Instance() widget.Instance {
	return widget.Instance{
		ID:       w.ID,
		Area:     w.Area,
		Type:     w.Type,
		Title:    w.Title,
		Settings: decodeSettings(w.Settings),
	}
}

func decodeSettings(raw string) widget.Settings {
	out := widget.Settings{}
	if raw == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return widget.Settings{}
	}
	return out
}

func encodeSettings(s widget.Settings) (string, error) {
	if len(s) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
