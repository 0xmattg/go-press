package commerce

import (
	"context"
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/0xmattg/go-press/core/admin"
	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/user"
	"github.com/0xmattg/go-press/pkg/logger"
	"github.com/0xmattg/go-press/pkg/middleware"
)

// Products with SaleModeInquiry are not ordered online: the buyer signs in and
// sends the seller a question. The question becomes a core contact message, so
// it lands in the admin's message list and core mails it to the recipients
// chosen in the mail settings.

const (
	inquiryPath = "/contact-seller"

	// inquiryResource and inquiryAction name the capability to send one.
	inquiryResource = "product_inquiry"
	inquiryAction   = "create"

	// inquiryDialogHeader marks requests made by inquiry.js. A signed-out
	// visitor then gets 401 instead of a redirect, so that the script can let
	// the theme open its own sign-in dialog.
	inquiryDialogHeader = "X-Commerce-Dialog"

	inquiryScriptPath = "/commerce/assets/inquiry.js"
	inquiryStylePath  = "/commerce/assets/inquiry.css"

	inquiryMaxPerHour = 5
	inquiryMaxPerDay  = 20

	metaInquiryProduct = "inquiry_product_id"
	metaInquiryTitle   = "inquiry_product_title"
	metaInquiryUser    = "inquiry_user_id"

	ctxKeyInquiryScript = "gopress.commerce.inquiry_script"
)

var errInquiryRateLimited = errors.New("commerce: too many inquiries")

func inquiryURL(productID uint) string {
	return inquiryPath + "/" + strconv.FormatUint(uint64(productID), 10)
}

func (p *Plugin) registerInquiryRoutes(r *gin.Engine) {
	r.GET(inquiryPath+"/:id", p.handleInquiryForm)
	r.POST(inquiryPath+"/:id", p.handleInquirySubmit)
	r.GET(inquiryScriptPath, p.serveAsset("inquiry.js", scriptType))
	r.GET(inquiryStylePath, p.serveAsset("inquiry.css", styleType))
}

// inquiryForm holds what the buyer typed.
type inquiryForm struct {
	Name, Email, Phone, Company, Quantity, Message string
}

// inquiryProduct is the product an inquiry is about. Everything comes from the
// database, never from the submitted form.
type inquiryProduct struct {
	ID                             uint
	Title, SKU, Price, Image, Link string
}

func (p *Plugin) handleInquiryForm(c *gin.Context) {
	account := p.inquiryAccount(c)
	if account == nil {
		return
	}
	product := p.inquiryProduct(c)
	if product == nil {
		return
	}
	form := inquiryForm{Name: account.DisplayName, Email: account.EmailValue()}
	p.renderInquiry(c, product, form, "", c.Query("sent") == "1")
}

func (p *Plugin) handleInquirySubmit(c *gin.Context) {
	if !middleware.IsSameOrigin(c.Request) {
		c.String(http.StatusForbidden, "%s", p.t(c, "commerce.error.forbidden"))
		return
	}
	account := p.inquiryAccount(c)
	if account == nil {
		return
	}
	product := p.inquiryProduct(c)
	if product == nil {
		return
	}
	form := parseInquiryForm(c)
	if problem := form.problem(); problem != "" {
		p.renderInquiry(c, product, form, p.t(c, problem), false)
		return
	}
	if err := p.storeInquiry(c.Request.Context(), account, product, form); err != nil {
		key := "commerce.inquiry.error.failed"
		if errors.Is(err, errInquiryRateLimited) {
			key = "commerce.inquiry.error.rate_limited"
		} else {
			logger.Error("commerce: inquiry not stored", "product_id", product.ID, "error", err)
		}
		p.renderInquiry(c, product, form, p.t(c, key), false)
		return
	}
	c.Redirect(http.StatusSeeOther, p.localURL(c, inquiryURL(product.ID)+"?sent=1"))
}

// inquiryAccount returns the signed-in account if it may send inquiries. It
// answers the request itself and returns nil otherwise.
func (p *Plugin) inquiryAccount(c *gin.Context) *user.User {
	account := user.CurrentUser(c)
	if account == nil {
		if c.GetHeader(inquiryDialogHeader) != "" {
			c.AbortWithStatus(http.StatusUnauthorized)
		} else {
			c.Redirect(http.StatusSeeOther, user.LoginURL(c))
		}
		return nil
	}
	if !p.engine.CanPublicUser(c, inquiryResource, inquiryAction) {
		c.String(http.StatusForbidden, "%s", p.t(c, "commerce.error.forbidden"))
		return nil
	}
	return account
}

// inquiryProduct loads the product named in the address. It answers the
// request itself and returns nil unless the product is on show and sold on
// inquiry.
func (p *Plugin) inquiryProduct(c *gin.Context) *inquiryProduct {
	id, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
	if err != nil || id == 0 {
		c.String(http.StatusNotFound, "%s", p.t(c, "commerce.error.product_unavailable"))
		return nil
	}
	product, err := p.loadInquiryProduct(c, uint(id))
	switch {
	case err == nil:
		return product
	case errors.Is(err, ErrProductUnavailable), errors.Is(err, gorm.ErrRecordNotFound):
		c.String(http.StatusNotFound, "%s", p.t(c, "commerce.error.product_unavailable"))
	default:
		logger.Error("commerce: inquiry product not loaded", "product_id", id, "error", err)
		c.String(http.StatusInternalServerError, "%s", p.t(c, "commerce.inquiry.error.failed"))
	}
	return nil
}

func (p *Plugin) loadInquiryProduct(c *gin.Context, id uint) (*inquiryProduct, error) {
	item, err := p.engine.Content.FindByID(id)
	if err != nil {
		return nil, err
	}
	if err := validateProductContent(item, time.Now().UTC()); err != nil {
		return nil, err
	}
	pd, err := p.repo.GetProductData(id)
	if err != nil {
		return nil, err
	}
	if !pd.InquiryOnly() {
		return nil, ErrProductUnavailable
	}
	product := &inquiryProduct{ID: id, Title: item.Title, SKU: pd.SKU, Image: item.ImageURL}
	if pd.PriceAmount > 0 {
		price := pd.PriceAmount
		if pd.SalePriceAmount != nil && *pd.SalePriceAmount > 0 && *pd.SalePriceAmount < price {
			price = *pd.SalePriceAmount
		}
		product.Price = formatPrice(price) + " " + pd.Currency
	}
	if p.engine.Rewrite != nil {
		lines := []CartLine{{ProductID: id, URL: p.engine.Rewrite.BuildURL("product", item.Slug)}}
		p.cart().localizeProductLinks(c, lines)
		product.Link = lines[0].URL
	}
	return product, nil
}

func (p *Plugin) renderInquiry(c *gin.Context, product *inquiryProduct, form inquiryForm, errMsg string, sent bool) {
	c.Header("X-Robots-Tag", "noindex")
	data := gin.H{
		"Title": p.t(c, "commerce.inquiry.title"), "Product": product, "Form": form, "Error": errMsg, "Sent": sent,
		"Action": p.localURL(c, inquiryURL(product.ID)), "StyleURL": inquiryStylePath + "?v=" + p.Version(),
	}
	if err := p.renderStorefront(c, "inquiry", data); err != nil {
		logger.Error("commerce: inquiry page not rendered", "error", err)
		c.String(http.StatusInternalServerError, "%s", p.t(c, "commerce.inquiry.error.failed"))
	}
}

func parseInquiryForm(c *gin.Context) inquiryForm {
	line := func(key string) string { return strings.Join(strings.Fields(c.PostForm(key)), " ") }
	return inquiryForm{
		Name: line("name"), Email: line("email"), Phone: line("phone"),
		Company: line("company"), Quantity: line("quantity"),
		Message: strings.TrimSpace(strings.ReplaceAll(c.PostForm("message"), "\r\n", "\n")),
	}
}

// problem returns the message key of the first thing wrong with the form, or
// "". The limits match the maxlength attributes in inquiry.tmpl.
func (f inquiryForm) problem() string {
	if f.Name == "" || f.Email == "" || f.Message == "" {
		return "commerce.inquiry.error.required"
	}
	for _, field := range []struct {
		value string
		max   int
	}{{f.Name, 100}, {f.Email, 200}, {f.Phone, 50}, {f.Company, 100}, {f.Quantity, 100}, {f.Message, 2000}} {
		if utf8.RuneCountInString(field.value) > field.max {
			return "commerce.inquiry.error.too_long"
		}
	}
	if address, err := mail.ParseAddress(f.Email); err != nil || address.Address != f.Email {
		return "commerce.inquiry.error.email"
	}
	return ""
}

// storeInquiry saves the question as a contact message. Creating the message
// is what makes core send the notification.
func (p *Plugin) storeInquiry(ctx context.Context, account *user.User, product *inquiryProduct, form inquiryForm) error {
	p.inquiryMu.Lock()
	defer p.inquiryMu.Unlock()

	now := time.Now().UTC()
	for _, limit := range []struct {
		window time.Duration
		max    int64
	}{{time.Hour, inquiryMaxPerHour}, {24 * time.Hour, inquiryMaxPerDay}} {
		sent, err := p.inquiriesSince(ctx, account.ID, now.Add(-limit.window))
		if err != nil {
			return err
		}
		if sent >= limit.max {
			return errInquiryRateLimited
		}
	}

	userID := strconv.FormatUint(uint64(account.ID), 10)
	meta := map[string]string{
		content.ContactMessageMetaEmail: form.Email,
		metaInquiryProduct:              strconv.FormatUint(uint64(product.ID), 10),
		metaInquiryTitle:                product.Title,
		metaInquiryUser:                 userID,
	}
	if form.Phone != "" {
		meta[content.ContactMessageMetaPhone] = form.Phone
	}
	return p.engine.Content.CreateWithMeta(ctx, &content.Content{
		Type: content.ContactMessageType, Status: content.StatusDraft, Title: form.Name,
		// Core stores content as HTML and would drop anything that looks
		// like a tag, such as "<5 mm>".
		Content: html.EscapeString(p.inquiryText(account, product, form)),
	}, meta)
}

// inquiriesSince counts the inquiries an account sent, including those an
// operator has deleted since.
func (p *Plugin) inquiriesSince(ctx context.Context, userID uint, since time.Time) (int64, error) {
	var sent int64
	err := p.engine.DB.WithContext(ctx).Table(content.Content{}.TableName()+" AS c").
		Joins("JOIN "+content.ContentMeta{}.TableName()+" AS m ON m.content_id = c.id AND m.meta_key = ?", metaInquiryUser).
		Where("c.type = ? AND m.meta_value = ? AND c.created_at >= ?",
			content.ContactMessageType, strconv.FormatUint(uint64(userID), 10), since).
		Count(&sent).Error
	return sent, err
}

// inquiryText is the message the operator reads, in the admin language. The
// buyer's name, email and phone are left out: the message list shows them on
// their own and inquiryMailBody adds them.
func (p *Plugin) inquiryText(account *user.User, product *inquiryProduct, form inquiryForm) string {
	lang, site := p.adminLanguage(), p.engine.PublicSiteURL()
	label := func(key string) string { return p.adminT(lang, "plugin.commerce.inquiry."+key) }
	price := product.Price
	if price == "" {
		price = label("price_on_request")
	}
	var b strings.Builder
	for _, row := range [][2]string{
		{label("product"), product.Title},
		{"SKU", product.SKU},
		{label("price"), price},
		{label("product_page"), site + product.Link},
		{label("edit_product"), fmt.Sprintf("%s/admin/%s/%d/edit", site, admin.AdminSlug("product"), product.ID)},
		{label("quantity"), form.Quantity},
		{label("company"), form.Company},
		{label("account"), fmt.Sprintf("%s (#%d)", account.Username, account.ID)},
	} {
		if row[1] != "" {
			b.WriteString(row[0] + ": " + row[1] + "\n")
		}
	}
	b.WriteString("\n" + label("question") + ":\n" + form.Message)
	return b.String()
}

// inquiryMessage returns the message and meta of a notification filter call
// when it is about an inquiry.
func inquiryMessage(args []interface{}) (*content.Content, map[string]string) {
	if len(args) < 2 {
		return nil, nil
	}
	item, _ := args[0].(*content.Content)
	meta, _ := args[1].(map[string]string)
	if item == nil || meta[metaInquiryProduct] == "" {
		return nil, nil
	}
	return item, meta
}

func (p *Plugin) inquiryMailSubject(value interface{}, args ...interface{}) interface{} {
	item, meta := inquiryMessage(args)
	if item == nil {
		return value
	}
	return p.adminT(p.adminLanguage(), "plugin.commerce.inquiry.mail_subject", p.siteName(), meta[metaInquiryTitle], item.Title)
}

func (p *Plugin) inquiryMailBody(value interface{}, args ...interface{}) interface{} {
	item, meta := inquiryMessage(args)
	if item == nil {
		return value
	}
	lang := p.adminLanguage()
	label := func(key string) string { return p.adminT(lang, "plugin.commerce.inquiry."+key) }
	var b strings.Builder
	b.WriteString(label("mail_intro") + "\n\n")
	b.WriteString(label("name") + ": " + item.Title + "\n")
	b.WriteString(label("email") + ": " + meta[content.ContactMessageMetaEmail] + "\n")
	if phone := meta[content.ContactMessageMetaPhone]; phone != "" {
		b.WriteString(label("phone") + ": " + phone + "\n")
	}
	b.WriteString("\n" + content.ContactMessageText(item) + "\n\n" + label("mail_reply") + "\n")
	if site := p.engine.PublicSiteURL(); site != "" {
		fmt.Fprintf(&b, "%s: %s/admin/%s/%d\n", label("open_message"), site, admin.AdminSlug(content.ContactMessageType), item.ID)
	}
	return b.String()
}

// wantInquiryScript makes renderInquiryScript load the dialog script on the
// page being rendered.
func wantInquiryScript(c *gin.Context) {
	if c != nil {
		c.Set(ctxKeyInquiryScript, true)
	}
}

// renderInquiryScript fills the end of the page, which themes render after
// every product button.
func (p *Plugin) renderInquiryScript(value interface{}, args ...interface{}) interface{} {
	if c := ginArg(args); c == nil || !c.GetBool(ctxKeyInquiryScript) {
		return value
	}
	version := url.QueryEscape(p.Version())
	return asHTML(value) + template.HTML(`<script src="`+inquiryScriptPath+`?v=`+version+`" data-style="`+inquiryStylePath+`?v=`+version+`" defer></script>`)
}
