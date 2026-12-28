package commerce

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"

	"github.com/0xmattg/go-press/core"
	"github.com/0xmattg/go-press/core/hook"
)

func productHookBus(t *testing.T) (*hook.Bus, *Plugin, *gorm.DB) {
	t.Helper()
	db := commerceTestDB(t)
	p := &Plugin{engine: &core.Engine{DB: db}, repo: NewRepository(db)}
	bus := hook.New()
	p.registerProductDataHooks(bus)
	return bus, p, db
}

func isConflict(err error) bool {
	var c interface{ Conflict() bool }
	return errors.As(err, &c) && c.Conflict()
}

func TestProductDataHooksRoundTrip(t *testing.T) {
	bus, p, db := productHookBus(t)
	ctx := context.Background()
	if got := bus.ApplyFilter(hookStoreCurrency, ""); got != "USD" {
		t.Fatalf("store currency = %v", got)
	}
	save := func(tx *gorm.DB, fields map[string]interface{}) (uint64, error) {
		switch v := bus.ApplyFilter(hookProductSaveData, nil, ctx, tx, fields).(type) {
		case uint64:
			return v, nil
		case error:
			return 0, v
		default:
			t.Fatalf("save returned %T", v)
			return 0, nil
		}
	}
	version, err := save(nil, map[string]interface{}{
		"content_id": uint(7), "expected_version": uint64(0), "sku": " AL-6061 ", "price_amount": int64(1250),
		"manage_stock": true, "stock_qty": 4, "weight_grams": 900,
	})
	if err != nil || version != 1 {
		t.Fatalf("create = %d, %v", version, err)
	}

	// The operator sets a promotion and a tax class the hook must keep.
	pd, err := p.repo.GetProductData(7)
	if err != nil {
		t.Fatal(err)
	}
	sale := int64(999)
	pd.SalePriceAmount, pd.TaxClass = &sale, "reduced"
	if err := p.repo.SaveProductData(pd, 1); err != nil {
		t.Fatal(err)
	}
	if version, err = save(nil, map[string]interface{}{"content_id": uint(7), "expected_version": uint64(2), "stock_qty": 0}); err != nil || version != 3 {
		t.Fatalf("stock update = %d, %v", version, err)
	}
	pd, err = p.repo.GetProductData(7)
	if err != nil {
		t.Fatal(err)
	}
	if pd.SKU != "AL-6061" || pd.PriceAmount != 1250 || pd.TaxClass != "reduced" || pd.SalePriceAmount == nil || *pd.SalePriceAmount != 999 ||
		pd.WeightGrams != 900 || pd.StockQty != 0 || pd.StockStatus != "outofstock" {
		t.Fatalf("fields left out must keep their value: %+v", pd)
	}

	loaded, ok := bus.ApplyFilter(hookProductLoadData, nil, ctx, (*gorm.DB)(nil), []uint{7, 8}).(map[uint]map[string]interface{})
	if !ok || len(loaded) != 1 || loaded[7]["version"] != uint64(3) || loaded[7]["sale_price_amount"] != int64(999) || loaded[7]["price_amount"] != int64(1250) {
		t.Fatalf("loaded = %v", loaded)
	}

	// A rolled back caller transaction takes the product data with it.
	boom := errors.New("boom")
	err = db.Transaction(func(tx *gorm.DB) error {
		if _, err := save(tx, map[string]interface{}{"content_id": uint(7), "expected_version": uint64(3), "price_amount": int64(1)}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if pd, _ = p.repo.GetProductData(7); pd.PriceAmount != 1250 || pd.Version != 3 {
		t.Fatalf("rollback left %+v", pd)
	}
}

func TestProductDataSaveHookRefusesStaleAndInvalidWrites(t *testing.T) {
	bus, p, db := productHookBus(t)
	ctx := context.Background()
	save := func(fields map[string]interface{}) error {
		err, _ := bus.ApplyFilter(hookProductSaveData, nil, ctx, (*gorm.DB)(nil), fields).(error)
		return err
	}
	base := func(extra map[string]interface{}) map[string]interface{} {
		fields := map[string]interface{}{"content_id": uint(9), "expected_version": uint64(0), "price_amount": int64(500), "manage_stock": true, "stock_qty": 5}
		for k, v := range extra {
			fields[k] = v
		}
		return fields
	}
	for name, extra := range map[string]map[string]interface{}{
		"zero price":     {"price_amount": int64(0)},
		"huge price":     {"price_amount": maxCartUnitPrice + 1},
		"wrong type":     {"price_amount": 500},
		"negative stock": {"stock_qty": -1},
		"unknown field":  {"sale_price_amount": int64(1)},
		"no product":     {"content_id": uint(0)},
	} {
		if err := save(base(extra)); err == nil || isConflict(err) {
			t.Errorf("%s: err = %v, want an input error", name, err)
		}
	}
	if err := save(map[string]interface{}{"content_id": uint(9), "expected_version": uint64(0), "sku": "X"}); err == nil {
		t.Error("a new product without a price must be refused")
	}
	if err := save(base(nil)); err != nil {
		t.Fatal(err)
	}

	// An order reserves stock after the caller read version 1.
	if err := db.Transaction(func(tx *gorm.DB) error { return p.inventory().Reserve(tx, 9, 2, 1) }); err != nil {
		t.Fatal(err)
	}
	for name, version := range map[string]uint64{"stale": 1, "create again": 0} {
		if err := save(base(map[string]interface{}{"expected_version": version, "stock_qty": 99})); !isConflict(err) || !errors.Is(err, ErrProductDataConflict) {
			t.Errorf("%s: err = %v, want a conflict", name, err)
		}
	}
	if err := save(map[string]interface{}{"content_id": uint(404), "expected_version": uint64(3), "stock_qty": 1}); !isConflict(err) {
		t.Errorf("missing row: err = %v, want a conflict", err)
	}
	if pd, _ := p.repo.GetProductData(9); pd.StockQty != 3 {
		t.Fatalf("stock = %d, want the reserved 3", pd.StockQty)
	}
}

func TestProductDataHooksCarryTheSaleMode(t *testing.T) {
	bus, p, _ := productHookBus(t)
	ctx := context.Background()
	save := func(fields map[string]interface{}) interface{} {
		return bus.ApplyFilter(hookProductSaveData, nil, ctx, (*gorm.DB)(nil), fields)
	}
	if got := save(map[string]interface{}{"content_id": uint(7), "expected_version": uint64(0), "sale_mode": SaleModeInquiry}); got != uint64(1) {
		t.Fatalf("a product on inquiry needs no price: %v", got)
	}
	// What another plugin leaves out stays as the operator set it.
	if got := save(map[string]interface{}{"content_id": uint(7), "expected_version": uint64(1), "stock_qty": 3}); got != uint64(2) {
		t.Fatalf("stock update = %v", got)
	}
	loaded, _ := bus.ApplyFilter(hookProductLoadData, nil, ctx, (*gorm.DB)(nil), []uint{7}).(map[uint]map[string]interface{})
	if loaded[7]["sale_mode"] != SaleModeInquiry {
		t.Fatalf("loaded = %v", loaded)
	}
	for name, fields := range map[string]map[string]interface{}{
		"unknown mode":         {"sale_mode": "auction"},
		"online without price": {"sale_mode": SaleModeCart},
	} {
		fields["content_id"], fields["expected_version"] = uint(7), uint64(2)
		if _, ok := save(fields).(error); !ok {
			t.Errorf("%s was accepted", name)
		}
	}
	if pd, err := p.repo.GetProductData(7); err != nil || pd.Version != 2 {
		t.Fatalf("stored = %+v, %v", pd, err)
	}
}

func TestProductDataHooksAreGoneWithoutCommerce(t *testing.T) {
	bus := hook.New()
	if got := bus.ApplyFilter(hookStoreCurrency, ""); got != "" {
		t.Fatalf("currency = %v", got)
	}
	if got := bus.ApplyFilter(hookProductSaveData, nil, context.Background(), nil, map[string]interface{}{}); got != nil {
		t.Fatalf("save = %v", got)
	}
}
