package commerce

import (
	"encoding/json"
	"strings"

	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/rewrite"
)

// productSEOMeta replaces core's Article structured data on product pages with
// a schema.org Product. It only states what the page itself shows: there is no
// rating, and the offer is left out for products without an online price or
// sold on inquiry, whose price is a guide and not one the buyer can accept.
func (p *Plugin) productSEOMeta(value interface{}, args ...interface{}) interface{} {
	meta, ok := value.(rewrite.SEOMeta)
	if !ok || len(args) == 0 || p.repo == nil {
		return value
	}
	item, _ := args[0].(*content.Content)
	if item == nil || item.Type != "product" {
		return value
	}
	pd, err := p.repo.GetProductData(item.ID)
	if err != nil {
		pd = nil
	}
	if schema := productSchema(item, pd, meta); schema != "" {
		meta.JSONLD = schema
	}
	if meta.OGType == "article" {
		meta.OGType = "product"
	}
	return meta
}

func productSchema(item *content.Content, pd *ProductData, meta rewrite.SEOMeta) string {
	schema := map[string]interface{}{
		"@context": "https://schema.org",
		"@type":    "Product",
		"name":     item.Title,
		"url":      meta.CanonicalURL,
	}
	if description := strings.TrimSpace(item.Excerpt); description != "" {
		schema["description"] = description
	} else if meta.Description != "" {
		schema["description"] = meta.Description
	}
	if meta.OGImage != "" {
		schema["image"] = meta.OGImage
	}
	if pd != nil {
		if pd.SKU != "" {
			schema["sku"] = pd.SKU
		}
		if !pd.InquiryOnly() && pd.PriceAmount > 0 {
			schema["offers"] = productOffer(pd, meta.CanonicalURL)
		}
	}
	data, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return ""
	}
	return string(data)
}

func productOffer(pd *ProductData, url string) map[string]interface{} {
	price := pd.PriceAmount
	if pd.SalePriceAmount != nil && *pd.SalePriceAmount > 0 && *pd.SalePriceAmount < price {
		price = *pd.SalePriceAmount
	}
	availability := "https://schema.org/InStock"
	if pd.ManageStock && pd.StockStatus != "instock" {
		availability = "https://schema.org/OutOfStock"
	}
	return map[string]interface{}{
		"@type":         "Offer",
		"url":           url,
		"price":         formatPrice(price),
		"priceCurrency": pd.Currency,
		"availability":  availability,
	}
}
