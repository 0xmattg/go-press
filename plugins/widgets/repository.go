package widgets

import (
	"errors"
	"fmt"
	"sync"

	"gorm.io/gorm"

	"github.com/0xmattg/go-press/core/dbschema"
)

// ErrNotFound is returned when a widget id does not exist.
var ErrNotFound = errors.New("widgets: widget not found")

// Repository stores widget instances and caches the active ones for the
// storefront. Every write drops the cache.
type Repository struct {
	db *gorm.DB

	mu     sync.RWMutex
	cache  []Widget
	cached bool
	gen    uint64 // bumped on every write so a slow load never caches stale rows
}

// NewRepository returns a repository on db.
func NewRepository(db *gorm.DB) *Repository { return &Repository{db: db} }

// AutoMigrate creates or extends the widget table.
func (r *Repository) AutoMigrate() error {
	if err := dbschema.AutoMigrate(r.db, &Widget{}); err != nil {
		return fmt.Errorf("widgets: migrate: %w", err)
	}
	return nil
}

// List returns every widget ordered by area and position.
func (r *Repository) List() ([]Widget, error) {
	var rows []Widget
	if err := r.db.Order("area ASC, sort_order ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("widgets: list: %w", err)
	}
	return rows, nil
}

// Get returns one widget.
func (r *Repository) Get(id uint) (*Widget, error) {
	var w Widget
	err := r.db.First(&w, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("widgets: get %d: %w", id, err)
	}
	return &w, nil
}

// Create appends w to the end of its area.
func (r *Repository) Create(w *Widget) error {
	var maxOrder *int
	if err := r.db.Model(&Widget{}).Where("area = ?", w.Area).Select("MAX(sort_order)").Scan(&maxOrder).Error; err != nil {
		return fmt.Errorf("widgets: next position: %w", err)
	}
	w.SortOrder = 0
	if maxOrder != nil {
		w.SortOrder = *maxOrder + 1
	}
	if err := r.db.Create(w).Error; err != nil {
		return fmt.Errorf("widgets: create: %w", err)
	}
	r.invalidate()
	return nil
}

// Update saves the editable fields of w.
func (r *Repository) Update(w *Widget) error {
	err := r.db.Model(&Widget{}).Where("id = ?", w.ID).Updates(map[string]interface{}{
		"area":     w.Area,
		"title":    w.Title,
		"settings": w.Settings,
		"language": w.Language,
		"active":   w.Active,
	}).Error
	if err != nil {
		return fmt.Errorf("widgets: update %d: %w", w.ID, err)
	}
	r.invalidate()
	return nil
}

// Delete removes a widget.
func (r *Repository) Delete(id uint) error {
	if err := r.db.Delete(&Widget{}, id).Error; err != nil {
		return fmt.Errorf("widgets: delete %d: %w", id, err)
	}
	r.invalidate()
	return nil
}

// Move swaps the widget with its neighbour in the same area; up moves it
// toward the top. Moving past either end is a no-op.
func (r *Repository) Move(id uint, up bool) error {
	w, err := r.Get(id)
	if err != nil {
		return err
	}
	q := r.db.Where("area = ?", w.Area)
	if up {
		q = q.Where("sort_order < ?", w.SortOrder).Order("sort_order DESC")
	} else {
		q = q.Where("sort_order > ?", w.SortOrder).Order("sort_order ASC")
	}
	var other Widget
	if err := q.Limit(1).Find(&other).Error; err != nil {
		return fmt.Errorf("widgets: move %d: %w", id, err)
	}
	if other.ID == 0 {
		return nil
	}
	err = r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Widget{}).Where("id = ?", w.ID).Update("sort_order", other.SortOrder).Error; err != nil {
			return err
		}
		return tx.Model(&Widget{}).Where("id = ?", other.ID).Update("sort_order", w.SortOrder).Error
	})
	if err != nil {
		return fmt.Errorf("widgets: move %d: %w", id, err)
	}
	r.invalidate()
	return nil
}

// ActiveInArea returns the active widgets of area for lang, in order. A
// widget with no language shows in every language.
func (r *Repository) ActiveInArea(area, lang string) ([]Widget, error) {
	all, err := r.activeWidgets()
	if err != nil {
		return nil, err
	}
	var out []Widget
	for _, w := range all {
		if w.Area == area && (w.Language == "" || w.Language == lang) {
			out = append(out, w)
		}
	}
	return out, nil
}

func (r *Repository) activeWidgets() ([]Widget, error) {
	r.mu.RLock()
	if r.cached {
		rows := r.cache
		r.mu.RUnlock()
		return rows, nil
	}
	gen := r.gen
	r.mu.RUnlock()

	var rows []Widget
	if err := r.db.Where("active = ?", true).Order("area ASC, sort_order ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("widgets: load active: %w", err)
	}
	r.mu.Lock()
	if r.gen == gen {
		r.cache, r.cached = rows, true
	}
	r.mu.Unlock()
	return rows, nil
}

func (r *Repository) invalidate() {
	r.mu.Lock()
	r.cache, r.cached = nil, false
	r.gen++
	r.mu.Unlock()
}
