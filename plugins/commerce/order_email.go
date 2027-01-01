package commerce

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/0xmattg/go-press/core/mail"
	"github.com/0xmattg/go-press/pkg/logger"
)

// onOrderStatusChanged is the commerce.order.status_changed listener. It sends
// the buyer a confirmation email when an order becomes paid (→ processing). Kept
// decoupled from the state machine so mail delivery never blocks a transition.
func (p *Plugin) onOrderStatusChanged(_ context.Context, args ...interface{}) {
	if len(args) < 3 {
		return
	}
	order, ok := args[0].(*Order)
	if !ok || order == nil {
		return
	}
	newStatus, _ := args[2].(string)
	if newStatus != OrderProcessing {
		return
	}
	p.sendOrderConfirmation(order)
}

// sendOrderConfirmation emails the buyer their paid-order confirmation,
// asynchronously via the worker pool (mirrors core's contact-message notifier).
func (p *Plugin) sendOrderConfirmation(order *Order) {
	if p.engine == nil || p.engine.Mail == nil || order == nil || strings.TrimSpace(order.Email) == "" {
		return
	}
	msg := p.orderConfirmation(order)
	send := func(ctx context.Context) error {
		if err := p.engine.Mail.Send(ctx, msg); err != nil && !errors.Is(err, mail.ErrDisabled) {
			logger.Error("commerce: order confirmation email failed", "order", order.Number, "error", err)
		}
		return nil
	}
	if p.engine.Workers != nil {
		p.engine.Workers.SubmitFunc("mail:order_confirmation", send)
		return
	}
	_ = send(context.Background())
}

// orderConfirmation writes the mail in the language the buyer ordered in.
func (p *Plugin) orderConfirmation(order *Order) mail.Message {
	c := p.languageContext(order.Language)
	line := func(key string, args ...interface{}) string { return fmt.Sprintf(p.t(c, key), args...) + "\n" }
	var b strings.Builder
	b.WriteString(line("commerce.email.paid.thanks") + "\n")
	b.WriteString(line("commerce.email.paid.number", order.Number))
	b.WriteString(line("commerce.email.paid.status") + "\n")
	var items []OrderItem
	p.engine.DB.Where("order_id = ?", order.ID).Order("id asc").Find(&items)
	for _, it := range items {
		fmt.Fprintf(&b, "  %s × %d — %s %s\n", it.NameSnapshot, it.Qty, formatPrice(it.LineTotal), order.Currency)
	}
	b.WriteString("\n")
	if order.ShippingTotal > 0 {
		b.WriteString(line("commerce.email.paid.shipping", formatPrice(order.ShippingTotal), order.Currency))
	}
	b.WriteString(line("commerce.email.paid.total", formatPrice(order.GrandTotal), order.Currency))
	if url := strings.TrimRight(p.siteURL(), "/"); url != "" {
		path := p.localURL(c, "/checkout/complete/"+order.Number+"?key="+order.AccessKey)
		b.WriteString("\n" + line("commerce.email.paid.view", url+path))
	}
	return mail.Message{
		To:      []string{order.Email},
		Subject: fmt.Sprintf(p.t(c, "commerce.email.paid.subject"), p.siteName(), order.Number),
		Text:    b.String(),
	}
}

// siteName returns the name set in the admin, else the one in config.toml.
func (p *Plugin) siteName() string {
	if name := strings.TrimSpace(p.opt("site_name", "")); name != "" {
		return name
	}
	if p.engine != nil && p.engine.Config != nil && strings.TrimSpace(p.engine.Config.Site.Name) != "" {
		return p.engine.Config.Site.Name
	}
	return "GoPress"
}
