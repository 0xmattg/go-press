package commerce

import (
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	coreI18n "github.com/0xmattg/go-press/core/i18n"
	"github.com/0xmattg/go-press/core/option"
)

// The confirmation is in the language the buyer ordered in. Older orders have
// none and get the site's default language.
func TestOrderConfirmationUsesTheLanguageOfTheOrder(t *testing.T) {
	db, p, _, _ := offlineCheckoutFixture(t, nil)
	p.engine.Options = option.NewMemoryStore(map[string]string{"site_name": "Widget Shop"})
	p.engine.I18n = coreI18n.NewManager("en")
	p.loadStorefrontLocales()

	order := &Order{Number: "A-1", AccessKey: "secret", Email: "buyer@example.test", Currency: "USD", ShippingTotal: 500, GrandTotal: 5500}
	if err := db.Create(order).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&OrderItem{OrderID: order.ID, NameSnapshot: "Widget", Qty: 2, LineTotal: 5000}).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		language, subject string
		body              []string
	}{
		{"", "[Widget Shop] Payment received for order A-1", []string{"Thank you for your order!", "Widget × 2 — 50.00 USD", "Shipping: 5.00 USD", "Total: 55.00 USD", "https://shop.example/checkout/complete/A-1?key=secret"}},
		{"en", "[Widget Shop] Payment received for order A-1", []string{"Status: paid"}},
		{"zh", "[Widget Shop] 订单 A-1 已确认付款", []string{"感谢您的订购！", "运费：5.00 USD", "合计：55.00 USD", "https://shop.example/zh/checkout/complete/A-1?key=secret"}},
	} {
		order.Language = tc.language
		message := p.orderConfirmation(order)
		if message.Subject != tc.subject || len(message.To) != 1 || message.To[0] != order.Email {
			t.Errorf("%q: message to %v about %q, want subject %q", tc.language, message.To, message.Subject, tc.subject)
		}
		text := message.Text
		for _, want := range tc.body {
			if !strings.Contains(text, want) {
				t.Errorf("%q: mail has no %q:\n%s", tc.language, want, text)
			}
		}
		if strings.Contains(text, "%!") || strings.Contains(text, "commerce.") {
			t.Errorf("%q: mail has an unfinished text:\n%s", tc.language, text)
		}
	}
}

func TestCheckoutRecordsTheLanguage(t *testing.T) {
	db, p, cart, key := offlineCheckoutFixture(t, configuredOfflineOptions)
	c := checkoutTestContext(cart.Token)
	c.Set(coreI18n.CtxKeyLang, "zh")
	order, _, err := p.checkout().PlaceOrder(c, offlineCheckoutInput(offlineGatewayID, key))
	if err != nil {
		t.Fatal(err)
	}
	var stored Order
	if err := db.First(&stored, order.ID).Error; err != nil || stored.Language != "zh" {
		t.Fatalf("stored order = %+v, %v", stored, err)
	}
	if got := requestLanguage(&gin.Context{}); got != "" {
		t.Fatalf("language of a request without one = %q", got)
	}
}
