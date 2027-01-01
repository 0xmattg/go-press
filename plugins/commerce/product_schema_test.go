package commerce

import (
	"encoding/json"
	"testing"

	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/rewrite"
)

func TestProductPagesDescribeAProduct(t *testing.T) {
	db, p, _, _ := offlineCheckoutFixture(t, nil)
	page := rewrite.SEOMeta{CanonicalURL: "https://shop.example/store/widget", OGImage: "https://shop.example/w.jpg", OGType: "article", JSONLD: `{"@type":"Article"}`, Description: "From the text"}
	item := &content.Content{ID: 1, Type: "product", Title: `Widget "A"`, Excerpt: "A widget."}
	schema := func(item *content.Content) map[string]interface{} {
		t.Helper()
		meta := p.productSEOMeta(page, item).(rewrite.SEOMeta)
		if meta.OGType != "product" {
			t.Errorf("og:type = %q", meta.OGType)
		}
		var out map[string]interface{}
		if err := json.Unmarshal([]byte(meta.JSONLD), &out); err != nil {
			t.Fatalf("invalid JSON-LD %s: %v", meta.JSONLD, err)
		}
		for _, invented := range []string{"aggregateRating", "review", "brand"} {
			if _, found := out[invented]; found {
				t.Errorf("structured data has %q, which the store does not know", invented)
			}
		}
		return out
	}
	offer := func(item *content.Content) map[string]interface{} {
		out, _ := schema(item)["offers"].(map[string]interface{})
		return out
	}

	got := schema(item)
	if got["@type"] != "Product" || got["name"] != item.Title || got["description"] != "A widget." || got["image"] != page.OGImage || got["url"] != page.CanonicalURL {
		t.Errorf("product = %v", got)
	}
	if o := offer(item); o["price"] != "25.00" || o["priceCurrency"] != "USD" || o["availability"] != "https://schema.org/InStock" {
		t.Errorf("offer = %v", o)
	}
	update := func(values map[string]interface{}) {
		t.Helper()
		if err := db.Model(&ProductData{}).Where("content_id = 1").Updates(values).Error; err != nil {
			t.Fatal(err)
		}
	}
	update(map[string]interface{}{"sale_price_amount": 1999, "stock_status": "outofstock", "sku": "W-1"})
	if o := offer(item); o["price"] != "19.99" || o["availability"] != "https://schema.org/OutOfStock" || schema(item)["sku"] != "W-1" {
		t.Errorf("product on sale and sold out: offer = %v", o)
	}
	// The price of a product sold on inquiry is not an offer.
	update(map[string]interface{}{"sale_mode": SaleModeInquiry})
	if o := offer(item); o != nil {
		t.Errorf("product on inquiry has the offer %v", o)
	}
	if got := schema(&content.Content{ID: 99, Type: "product", Title: "No data"}); got["name"] != "No data" || got["offers"] != nil || got["description"] != "From the text" {
		t.Errorf("product without commerce data = %v", got)
	}
	if meta := p.productSEOMeta(page, &content.Content{ID: 1, Type: "post"}).(rewrite.SEOMeta); meta.JSONLD != page.JSONLD || meta.OGType != "article" {
		t.Errorf("an article was changed: %+v", meta)
	}
}
