package commerce

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/0xmattg/go-press/core/content"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
	"github.com/0xmattg/go-press/core/rewrite"
)

// chineseShop serves the store's pages to a visitor below /zh, whose language
// has the products with the given IDs.
func chineseShop(t *testing.T, p *Plugin, cartToken string, products ...uint) func(method, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	p.engine.I18n = coreI18n.NewManager("en")
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(coreI18n.CtxKeyLang, "zh")
		content.AddContentScope(c, func(db *gorm.DB) *gorm.DB { return db.Where("gp_contents.id IN ?", products) })
	})
	p.registerStorefrontRoutes(r)
	return func(method, target string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://shop.example"+target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://shop.example")
		if cartToken != "" {
			req.AddCookie(&http.Cookie{Name: cartCookie, Value: cartToken})
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, coreI18n.WithURLLanguage(req, "zh"))
		return w
	}
}

// A page without a prefix is in the default language, so a single link or
// redirect that drops it takes a Chinese shopper out of Chinese.
func TestShoppingInAnotherLanguageStaysInIt(t *testing.T) {
	db, p, cart, _ := offlineCheckoutFixture(t, configuredOfflineOptions)
	p.trackThrottle = newAttemptThrottle(10, time.Minute)
	visit := chineseShop(t, p, cart.Token, 1)
	goesTo := func(w *httptest.ResponseRecorder, want string) {
		t.Helper()
		if got := w.Header().Get("Location"); w.Code < 300 || w.Code > 399 || got != want {
			t.Errorf("status %d, redirected to %q, want %q", w.Code, got, want)
		}
	}

	goesTo(visit(http.MethodPost, "/zh/cart/add", url.Values{"product_id": {"1"}, "qty": {"1"}}), "/zh/cart")
	goesTo(visit(http.MethodGet, "/zh/my-account/orders", nil), "/zh/login?return_to=%2Fzh%2Fmy-account%2Forders")

	key, err := p.cart().checkoutKey(cart.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := visit(http.MethodPost, "/zh/checkout", url.Values{
		"email": {"buyer@example.test"}, "billing_name": {"Buyer"}, "billing_line1": {"1 Test St"},
		"payment_method": {offlineGatewayID}, "checkout_key": {key},
	})
	var order Order
	if err := db.First(&order).Error; err != nil {
		t.Fatalf("no order (status %d): %v", w.Code, err)
	}
	complete := "/zh/checkout/complete/" + order.Number + "?key=" + order.AccessKey
	goesTo(w, complete+"&placed=1")
	goesTo(visit(http.MethodPost, "/zh/order-tracking", url.Values{"number": {order.Number}, "email": {"buyer@example.test"}}), complete)

	// The cart is empty now.
	goesTo(visit(http.MethodGet, "/zh/checkout", nil), "/zh/cart")
}

func TestCartLinksToProductPagesThatExistInTheLanguage(t *testing.T) {
	db, p, cart, _ := offlineCheckoutFixture(t, configuredOfflineOptions)
	now := time.Now().UTC()
	if err := db.Exec(`INSERT INTO gp_contents (id,type,status,title,slug,published_at,created_at,updated_at)
		VALUES (2,'product','published','Gadget','gadget',?,?,?)`, now, now, now).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE gp_contents SET image_url = '/uploads/gadget.jpg' WHERE id = 2`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&ProductData{ContentID: 2, Type: "simple", PriceAmount: 100, Currency: "USD", StockStatus: "instock"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&CartItem{CartID: cart.ID, ProductContentID: 2, Qty: 1, UnitPriceCache: 100}).Error; err != nil {
		t.Fatal(err)
	}
	registry := content.NewRegistry()
	registerProductTypes(registry)
	p.engine.Rewrite = rewrite.NewEngine(registry)
	p.engine.I18n = coreI18n.NewManager("en")

	for lang, want := range map[string][2]string{
		"en": {"/store/widget", "/store/gadget"},
		"zh": {"/store/widget", "/zh/store/gadget"}, // only Gadget has a Chinese page
	} {
		c := checkoutTestContext(cart.Token)
		c.Set(coreI18n.CtxKeyLang, lang)
		content.AddContentScope(c, func(db *gorm.DB) *gorm.DB { return db.Where("gp_contents.id = 2") })
		lines := p.cart().View(c).Lines
		if len(lines) != 2 || lines[0].URL != want[0] || lines[1].URL != want[1] {
			t.Errorf("%s: lines %+v, want links %v", lang, lines, want)
		} else if lines[0].ImageURL != "" || lines[1].ImageURL != "/uploads/gadget.jpg" {
			t.Errorf("%s: pictures %q and %q, want only Gadget's", lang, lines[0].ImageURL, lines[1].ImageURL)
		}
	}
}

func TestStorefrontTemplatesHaveNoFixedLinks(t *testing.T) {
	fixed := regexp.MustCompile(`(?:href|action)="/[^"]*"`)
	files, err := filepath.Glob("templates/commerce/*.tmpl")
	if err != nil || len(files) == 0 {
		t.Fatalf("templates: %v, %v", files, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, link := range fixed.FindAllString(string(data), -1) {
			t.Errorf("%s: %s drops the visitor's language; use langPrefixURL", file, link)
		}
	}
}
