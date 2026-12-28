package commerce

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/0xmattg/go-press/core/hook"
)

// Filters through which other plugins read and write a product's price and
// inventory. Payloads use only basic types and *gorm.DB, so a caller never
// imports this package; without an active Commerce every filter returns the
// value it was given, which callers must treat as "no store".
//
// They check data rules, not permissions: the caller has already decided that
// the request may change the product.
const (
	// hookStoreCurrency returns the store currency code: (""), no arguments.
	hookStoreCurrency = "commerce.store.currency"

	// hookProductLoadData returns map[uint]map[string]interface{}, keyed by
	// content ID, for the arguments (context.Context, *gorm.DB, []uint).
	// Products without commerce data are left out. A nil *gorm.DB reads
	// outside a transaction. The fields are version (uint64), sku (string),
	// price_amount and sale_price_amount (int64 minor units; a sale price of
	// 0 means none), currency (string), manage_stock (bool), stock_qty (int),
	// stock_status (string), weight_grams (int) and sale_mode (string, "cart"
	// or "inquiry").
	hookProductLoadData = "commerce.product.load_data"

	// hookProductSaveData writes one product for the arguments
	// (context.Context, *gorm.DB, map[string]interface{}) and returns its new
	// version (uint64), or an error. The map takes content_id (uint) and
	// expected_version (uint64, 0 for a product without commerce data), and
	// any of sku, price_amount, manage_stock, stock_qty, weight_grams and
	// sale_mode. Only a product with sale_mode "inquiry" may have no price.
	// Fields left out keep their stored value, and so do the sale price and
	// tax class, which cannot be set here. Prices are in the store currency.
	//
	// Pass the caller's transaction to commit the data together with the
	// product's content. When the stored version is not the expected one, for
	// example because an order reserved stock meanwhile, nothing is written
	// and the error has a method Conflict() bool that returns true.
	hookProductSaveData = "commerce.product.save_data"
)

const (
	maxSKULength    = 100
	maxStockQty     = 1_000_000_000
	maxWeightGrams  = 1_000_000_000
	maxLoadProducts = 500
)

var errProductDataInput = errors.New("commerce: invalid product data")

// productDataConflict is ErrProductDataConflict in the form other plugins can
// recognize without importing this package.
type productDataConflict struct{ error }

func (productDataConflict) Conflict() bool  { return true }
func (e productDataConflict) Unwrap() error { return e.error }

// registerProductDataHooks adds the product data filters.
func (p *Plugin) registerProductDataHooks(hooks *hook.Bus) {
	p.filters = append(p.filters,
		hooks.AddFilter(hookStoreCurrency, func(interface{}, ...interface{}) interface{} { return p.storeCurrency() }, 10),
		hooks.AddFilter(hookProductLoadData, p.loadProductDataHook, 10),
		hooks.AddFilter(hookProductSaveData, p.saveProductDataHook, 10),
	)
}

// productDataRepo returns the repository bound to the caller's transaction,
// or to the plugin's own connection when tx is nil.
func (p *Plugin) productDataRepo(ctx context.Context, tx *gorm.DB) (*Repository, error) {
	if tx != nil {
		return NewRepository(tx.WithContext(ctx)), nil
	}
	if p.repo == nil || p.repo.db == nil {
		return nil, errors.New("commerce: product data unavailable")
	}
	return NewRepository(p.repo.db.WithContext(ctx)), nil
}

func (p *Plugin) loadProductDataHook(value interface{}, args ...interface{}) interface{} {
	if len(args) < 3 {
		return value
	}
	ctx, ok := args[0].(context.Context)
	if !ok || ctx == nil {
		return value
	}
	tx, _ := args[1].(*gorm.DB)
	ids, ok := args[2].([]uint)
	if !ok {
		return value
	}
	out := make(map[uint]map[string]interface{}, len(ids))
	repo, err := p.productDataRepo(ctx, tx)
	if err != nil {
		return err
	}
	for start := 0; start < len(ids); start += maxLoadProducts {
		var rows []ProductData
		if err := repo.db.Where("content_id IN ?", ids[start:min(start+maxLoadProducts, len(ids))]).Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			sale := int64(0)
			if row.SalePriceAmount != nil && *row.SalePriceAmount > 0 {
				sale = *row.SalePriceAmount
			}
			out[row.ContentID] = map[string]interface{}{
				"version": row.Version, "sku": row.SKU,
				"price_amount": row.PriceAmount, "sale_price_amount": sale, "currency": row.Currency,
				"manage_stock": row.ManageStock, "stock_qty": row.StockQty, "stock_status": row.StockStatus,
				"weight_grams": row.WeightGrams, "sale_mode": normalizeSaleMode(row.SaleMode),
			}
		}
	}
	return out
}

func (p *Plugin) saveProductDataHook(value interface{}, args ...interface{}) interface{} {
	if len(args) < 3 {
		return value
	}
	ctx, ok := args[0].(context.Context)
	if !ok || ctx == nil {
		return value
	}
	tx, _ := args[1].(*gorm.DB)
	fields, ok := args[2].(map[string]interface{})
	if !ok {
		return value
	}
	version, err := p.saveProductFields(ctx, tx, fields)
	if errors.Is(err, ErrProductDataConflict) {
		return productDataConflict{err}
	}
	if err != nil {
		return err
	}
	return version
}

func (p *Plugin) saveProductFields(ctx context.Context, tx *gorm.DB, fields map[string]interface{}) (uint64, error) {
	repo, err := p.productDataRepo(ctx, tx)
	if err != nil {
		return 0, err
	}
	id, ok := fields["content_id"].(uint)
	if !ok || id == 0 {
		return 0, fmt.Errorf("%w: content_id", errProductDataInput)
	}
	expected, ok := fields["expected_version"].(uint64)
	if !ok {
		return 0, fmt.Errorf("%w: expected_version", errProductDataInput)
	}
	pd := &ProductData{ContentID: id, Type: "simple", Currency: p.storeCurrency(), StockStatus: "instock"}
	if expected != 0 {
		// Start from the stored row, so what the caller leaves out survives.
		// SaveProductData checks the version again when it writes.
		stored, err := repo.GetProductData(id)
		if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && stored.Version != expected) {
			return 0, ErrProductDataConflict
		}
		if err != nil {
			return 0, err
		}
		pd = stored
	}
	if err := applyProductFields(pd, fields, p.storeCurrency()); err != nil {
		return 0, err
	}
	if err := repo.SaveProductData(pd, expected); err != nil {
		return 0, err
	}
	return expected + 1, nil
}

// applyProductFields copies the given fields onto pd and refuses unknown
// fields and wrong types, so a caller's typo cannot silently lose data.
func applyProductFields(pd *ProductData, fields map[string]interface{}, currency string) error {
	bad := func(key string) error { return fmt.Errorf("%w: %s", errProductDataInput, key) }
	for key, raw := range fields {
		switch key {
		case "content_id", "expected_version":
		case "sku":
			v, ok := raw.(string)
			if v = strings.TrimSpace(v); !ok || len([]rune(v)) > maxSKULength {
				return bad(key)
			}
			pd.SKU = v
		case "price_amount":
			v, ok := raw.(int64)
			if !ok || v <= 0 || v > maxCartUnitPrice {
				return bad(key)
			}
			pd.PriceAmount, pd.Currency = v, currency
		case "manage_stock":
			v, ok := raw.(bool)
			if !ok {
				return bad(key)
			}
			pd.ManageStock = v
		case "stock_qty":
			v, ok := raw.(int)
			if !ok || v < 0 || v > maxStockQty {
				return bad(key)
			}
			pd.StockQty = v
		case "weight_grams":
			v, ok := raw.(int)
			if !ok || v < 0 || v > maxWeightGrams {
				return bad(key)
			}
			pd.WeightGrams = v
		case "sale_mode":
			v, ok := raw.(string)
			if !ok || v != normalizeSaleMode(v) {
				return bad(key)
			}
			pd.SaleMode = v
		default:
			return bad(key)
		}
	}
	if pd.PriceAmount <= 0 && !pd.InquiryOnly() {
		return bad("price_amount")
	}
	_, managed := fields["manage_stock"]
	_, counted := fields["stock_qty"]
	if managed || counted {
		pd.StockStatus = "instock"
		if pd.ManageStock && pd.StockQty <= 0 {
			pd.StockStatus = "outofstock"
		}
	}
	return nil
}
