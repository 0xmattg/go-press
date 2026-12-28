package commerce

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/hook"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
	"github.com/0xmattg/go-press/core/mail"
	"github.com/0xmattg/go-press/core/notification"
	"github.com/0xmattg/go-press/core/option"
	"github.com/0xmattg/go-press/core/rewrite"
	"github.com/0xmattg/go-press/core/user"
)

type sentMail struct{ messages []mail.Message }

func (s *sentMail) Send(_ context.Context, msg mail.Message) error {
	s.messages = append(s.messages, msg)
	return nil
}

// inquiryShop is a store whose product 1 is sold on inquiry. visit sends a
// request as the given account, or signed out when it is nil.
func inquiryShop(t *testing.T) (db *gorm.DB, p *Plugin, cart Cart, sent *sentMail, visit func(account *user.User, method, target string, form url.Values, header ...string) *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, p, cart, _ = offlineCheckoutFixture(t, map[string]string{"admin_language": "en", "admin_email": "owner@shop.example"})
	e := p.engine
	e.Content = content.NewRepositoryWithHooks(db, e.Hooks)
	e.RBAC = user.NewRBAC()
	e.RBAC.GrantCapability(user.RoleSubscriber, inquiryResource, inquiryAction)
	e.Rewrite = rewrite.NewEngine(content.NewRegistry())
	setSaleMode(t, db, SaleModeInquiry)

	sent = &sentMail{}
	options := option.NewMemoryStore(map[string]string{"admin_email": "owner@shop.example"})
	notification.NewContactMessageNotifier(e.Hooks, options, sent, nil, "Shop", "https://shop.example").Register()
	e.Hooks.AddFilter(hook.NotificationContactMessageSubject, p.inquiryMailSubject, 10)
	e.Hooks.AddFilter(hook.NotificationContactMessageBody, p.inquiryMailBody, 10)

	var current *user.User
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if current != nil {
			c.Set(user.CtxKeyPublicUser, current)
		}
	})
	p.registerStorefrontRoutes(r)
	visit = func(account *user.User, method, target string, form url.Values, header ...string) *httptest.ResponseRecorder {
		current = account
		req := httptest.NewRequest(method, "https://shop.example"+target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://shop.example")
		req.AddCookie(&http.Cookie{Name: cartCookie, Value: cart.Token})
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	return db, p, cart, sent, visit
}

func setSaleMode(t *testing.T, db *gorm.DB, mode string) {
	t.Helper()
	if err := db.Model(&ProductData{}).Where("content_id = 1").Update("sale_mode", mode).Error; err != nil {
		t.Fatal(err)
	}
}

func buyer(id uint, role string) *user.User {
	email := "buyer@example.test"
	return &user.User{ID: id, Username: "jane", Email: &email, Role: role, IsActive: true}
}

func question() url.Values {
	return url.Values{"name": {"Jane  Doe"}, "email": {"jane@factory.example"}, "phone": {"+1 555 0100"},
		"quantity": {"500 kg / month"}, "message": {"What's the price for <5 mm> \"A\" & B?\r\nThanks"}}
}

func messageCount(t *testing.T, db *gorm.DB) (n int64) {
	t.Helper()
	if err := db.Model(&content.Content{}).Where("type = ?", content.ContactMessageType).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// Hiding the cart button is not enough: the cart itself has to refuse.
func TestInquiryProductsCannotBeOrdered(t *testing.T) {
	db, p, cart, _, visit := inquiryShop(t)
	if w := visit(nil, http.MethodPost, "/cart/add", url.Values{"product_id": {"1"}, "qty": {"1"}}); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("add to cart = %d", w.Code)
	}
	var line CartItem
	if err := db.First(&line, "cart_id = ?", cart.ID).Error; err != nil {
		t.Fatal(err)
	}
	c := checkoutTestContext(cart.Token)
	if err := p.cart().SetItemQty(c, line.ID, 3); !errors.Is(err, ErrProductInquiryOnly) {
		t.Errorf("change quantity: %v", err)
	}
	if view := p.cart().View(c); !view.Empty {
		t.Errorf("the cart still offers the product: %+v", view.Lines)
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		return p.cart().validateCheckoutLine(tx, CartLine{ProductID: 1, Qty: 1, UnitPrice: 2500, LineTotal: 2500}, "USD", time.Now().UTC())
	})
	if !errors.Is(err, ErrProductInquiryOnly) {
		t.Errorf("checkout: %v", err)
	}

	setSaleMode(t, db, SaleModeCart)
	if w := visit(nil, http.MethodPost, "/cart/add", url.Values{"product_id": {"1"}, "qty": {"1"}}); w.Code != http.StatusSeeOther {
		t.Errorf("a product sold online: add to cart = %d", w.Code)
	}
}

func TestInquiryNeedsAnAccountWithPermission(t *testing.T) {
	db, _, _, sent, visit := inquiryShop(t)
	member, target := buyer(7, user.RoleSubscriber), "/contact-seller/1"
	login := "/login?return_to=%2Fcontact-seller%2F1"

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if w := visit(nil, method, target, question()); w.Code != http.StatusSeeOther || w.Header().Get("Location") != login {
			t.Errorf("signed out %s = %d %q", method, w.Code, w.Header().Get("Location"))
		}
		if w := visit(nil, method, target, question(), inquiryDialogHeader, "1"); w.Code != http.StatusUnauthorized {
			t.Errorf("signed out %s from the dialog = %d", method, w.Code)
		}
		if w := visit(buyer(8, "guest"), method, target, question()); w.Code != http.StatusForbidden {
			t.Errorf("role without the capability %s = %d", method, w.Code)
		}
	}
	disabled := buyer(9, user.RoleSubscriber)
	disabled.IsActive = false
	if w := visit(disabled, http.MethodPost, target, question()); w.Code != http.StatusForbidden {
		t.Errorf("disabled account = %d", w.Code)
	}
	if w := visit(member, http.MethodPost, target, question(), "Origin", "https://evil.example"); w.Code != http.StatusForbidden {
		t.Errorf("cross-site submission = %d", w.Code)
	}
	if n := messageCount(t, db); n != 0 || len(sent.messages) != 0 {
		t.Fatalf("refused requests stored %d messages and sent %d mails", n, len(sent.messages))
	}

	if w := visit(member, http.MethodPost, target, question()); w.Code != http.StatusSeeOther || w.Header().Get("Location") != target+"?sent=1" {
		t.Fatalf("member = %d %q", w.Code, w.Header().Get("Location"))
	}
	if n := messageCount(t, db); n != 1 {
		t.Fatalf("messages = %d", n)
	}
}

func TestInquiryOnlyForProductsOnShow(t *testing.T) {
	db, _, _, _, visit := inquiryShop(t)
	member := buyer(7, user.RoleSubscriber)
	refused := func(name, target string) {
		t.Helper()
		if w := visit(member, http.MethodPost, target, question()); w.Code != http.StatusNotFound {
			t.Errorf("%s = %d", name, w.Code)
		}
	}
	refused("unknown product", "/contact-seller/99")
	refused("not a number", "/contact-seller/abc")
	setSaleMode(t, db, SaleModeCart)
	refused("product sold online", "/contact-seller/1")
	setSaleMode(t, db, SaleModeInquiry)
	db.Exec(`UPDATE gp_contents SET status = 'draft' WHERE id = 1`)
	refused("draft", "/contact-seller/1")
	db.Exec(`UPDATE gp_contents SET status = 'published', type = 'post' WHERE id = 1`)
	refused("other content", "/contact-seller/1")
	if n := messageCount(t, db); n != 0 {
		t.Fatalf("stored %d messages", n)
	}
}

func TestInquiryMailTellsTheOperatorEverything(t *testing.T) {
	db, _, _, sent, visit := inquiryShop(t)
	db.Exec(`UPDATE gp_plgn_commerce_product_data SET sku = 'WID-1' WHERE content_id = 1`)
	form := question()
	form.Set("price", "0.01") // not a field: the product comes from the database
	if w := visit(buyer(7, user.RoleSubscriber), http.MethodPost, "/contact-seller/1", form); w.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", w.Code)
	}
	if len(sent.messages) != 1 {
		t.Fatalf("mails = %d", len(sent.messages))
	}
	got := sent.messages[0]
	if got.Subject != "[GoPress] Product inquiry: Widget (Jane Doe)" || got.ReplyTo != "jane@factory.example" || strings.Join(got.To, ",") != "owner@shop.example" {
		t.Errorf("mail = %q, reply to %q, to %v", got.Subject, got.ReplyTo, got.To)
	}
	for _, want := range []string{
		"Name: Jane Doe\n", "Email: jane@factory.example\n", "Phone: +1 555 0100\n",
		"Product: Widget\n", "SKU: WID-1\n", "Price: 25.00 USD\n", "Quantity: 500 kg / month\n", "Account: jane (#7)\n",
		"https://shop.example/admin/products/1/edit", "https://shop.example/admin/contact-messages/",
		"What's the price for <5 mm> \"A\" & B?\nThanks",
	} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("mail lacks %q:\n%s", want, got.Text)
		}
	}
	if strings.Contains(got.Text, "0.01") || strings.Contains(got.Text, "Company:") {
		t.Errorf("mail has something the buyer did not say:\n%s", got.Text)
	}
}

// Other contact messages keep core's texts.
func TestInquiryMailLeavesOtherMessagesAlone(t *testing.T) {
	_, p, _, _, _ := inquiryShop(t)
	message := &content.Content{Type: content.ContactMessageType, Title: "Jane"}
	if got := p.inquiryMailSubject("subject", message, map[string]string{"email": "a@b.example"}); got != "subject" {
		t.Errorf("subject = %v", got)
	}
	if got := p.inquiryMailBody("body", message, map[string]string(nil)); got != "body" {
		t.Errorf("body = %v", got)
	}
}

func TestInquiriesAreLimitedPerAccount(t *testing.T) {
	db, p, _, sent, _ := inquiryShop(t)
	product := &inquiryProduct{ID: 1, Title: "Widget"}
	form := inquiryForm{Name: "Jane", Email: "jane@factory.example", Message: "Hello"}
	send := func(id uint) error {
		return p.storeInquiry(context.Background(), buyer(id, user.RoleSubscriber), product, form)
	}
	for i := 0; i < inquiryMaxPerHour; i++ {
		if err := send(7); err != nil {
			t.Fatalf("inquiry %d: %v", i+1, err)
		}
	}
	if err := send(7); !errors.Is(err, errInquiryRateLimited) {
		t.Fatalf("one too many: %v", err)
	}
	// Deleting a message in the admin does not give the sender another one.
	db.Exec(`UPDATE gp_contents SET deleted_at = created_at WHERE type = 'contact_message'`)
	if err := send(7); !errors.Is(err, errInquiryRateLimited) {
		t.Fatalf("after deleting: %v", err)
	}
	if err := send(8); err != nil {
		t.Fatalf("another account: %v", err)
	}
	if len(sent.messages) != inquiryMaxPerHour+1 {
		t.Fatalf("mails = %d", len(sent.messages))
	}
}

func TestInquiryFormProblems(t *testing.T) {
	good := inquiryForm{Name: "Jane", Email: "jane@factory.example", Message: "Hello"}
	if got := good.problem(); got != "" {
		t.Fatalf("good form: %s", got)
	}
	for want, change := range map[string]func(*inquiryForm){
		"commerce.inquiry.error.required": func(f *inquiryForm) { f.Message = "" },
		"commerce.inquiry.error.email":    func(f *inquiryForm) { f.Email = "Jane <jane@factory.example>" },
		"commerce.inquiry.error.too_long": func(f *inquiryForm) { f.Message = strings.Repeat("字", 2001) },
	} {
		form := good
		change(&form)
		if got := form.problem(); got != want {
			t.Errorf("problem = %q, want %q", got, want)
		}
	}
}

func TestInquiryButton(t *testing.T) {
	_, p, _, _, _ := inquiryShop(t)
	p.engine.I18n = coreI18n.NewManager("en")
	p.loadStorefrontLocales()
	c, _ := gin.CreateTestContext(nil)
	c.Set(coreI18n.CtxKeyLang, "zh")
	item := gin.H{"ID": uint(1)}

	if got := p.renderInquiryScript(template.HTML(""), item, c); got != template.HTML("") {
		t.Errorf("a page without the button loads the script: %v", got)
	}
	button := string(asHTML(p.renderAddToCart(template.HTML(""), item, c)))
	for _, want := range []string{`href="/zh/contact-seller/1"`, "data-commerce-inquiry>", "25.00 USD"} {
		if !strings.Contains(button, want) {
			t.Errorf("button lacks %s:\n%s", want, button)
		}
	}
	if strings.Contains(button, "/cart/add") {
		t.Errorf("the cart form is still there:\n%s", button)
	}
	if got := string(asHTML(p.renderInquiryScript(template.HTML(""), item, c))); !strings.Contains(got, `src="/commerce/assets/inquiry.js?v=`) {
		t.Errorf("script = %q", got)
	}
	if got := string(buildInquiryHTML(&ProductData{Currency: "USD"}, "/contact-seller/1", "Contact Seller", "Price on request")); !strings.Contains(got, "Price on request") || strings.Contains(got, "0.00") {
		t.Errorf("without a price:\n%s", got)
	}
}

func TestInquiryTemplate(t *testing.T) {
	manager := coreI18n.NewManager("en")
	manager.LoadLocalesFS(commerceLocaleFS, "locales")
	tmpl, err := template.New("").Funcs(template.FuncMap{
		"T":               manager.Translate,
		"responsiveImage": func(src, _, _, _, _ string) string { return src },
	}).ParseFiles(filepath.Join("templates", "commerce", "inquiry.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	render := func(lang string, data gin.H) string {
		c, _ := gin.CreateTestContext(nil)
		c.Set(coreI18n.CtxKeyLocalizer, manager.NewLocalizer(lang))
		data["Ctx"], data["Action"], data["StyleURL"] = c, "/contact-seller/1", "/style.css"
		data["Product"] = &inquiryProduct{ID: 1, Title: "Widget", Link: "/store/widget"}
		var out bytes.Buffer
		if err := tmpl.ExecuteTemplate(&out, "content", data); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), ">commerce.") {
			t.Errorf("%s: untranslated text:\n%s", lang, out.String())
		}
		return out.String()
	}
	typed := render("en", gin.H{"Error": "Too many", "Sent": false, "Form": inquiryForm{Name: "Jane", Message: "Hello <there>"}})
	for _, want := range []string{`value="Jane"`, "Hello &lt;there&gt;</textarea>", `role="alert"`, "Too many", "Price on request", `method="POST" action="/contact-seller/1"`} {
		if !strings.Contains(typed, want) {
			t.Errorf("form lacks %q:\n%s", want, typed)
		}
	}
	done := render("zh-CN", gin.H{"Error": "", "Sent": true, "Form": inquiryForm{}})
	if strings.Contains(done, "<form") || !strings.Contains(done, "咨询已发送") || !strings.Contains(done, `role="status"`) {
		t.Errorf("after sending:\n%s", done)
	}
}

func TestInquiryAssetsAreServed(t *testing.T) {
	r := gin.New()
	(&Plugin{}).registerInquiryRoutes(r)
	for path, want := range map[string]string{inquiryScriptPath: "text/javascript", inquiryStylePath: "text/css"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path+"?v=1", nil))
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), want) {
			t.Errorf("%s = %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
}
