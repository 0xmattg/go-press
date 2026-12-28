// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package content

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestEvaluateContactMessageRateLimitAllowsWithinLimits(t *testing.T) {
	decision := EvaluateContactMessageRateLimit(3, 5)
	if !decision.Allowed {
		t.Fatal("expected contact message to be allowed below both limits")
	}
}

func TestEvaluateContactMessageRateLimitRejectsTwelveHourLimit(t *testing.T) {
	decision := EvaluateContactMessageRateLimit(ContactMessageLimit12Hours, 5)
	if decision.Allowed {
		t.Fatal("expected contact message to be rejected at the 12 hour limit")
	}
}

func TestEvaluateContactMessageRateLimitRejectsDailyLimit(t *testing.T) {
	decision := EvaluateContactMessageRateLimit(1, ContactMessageLimit24Hours)
	if decision.Allowed {
		t.Fatal("expected contact message to be rejected at the 24 hour limit")
	}
}

func TestRateLimitedErrorIsStable(t *testing.T) {
	if !errors.Is(ErrContactMessageRateLimited, ErrContactMessageRateLimited) {
		t.Fatal("rate limit error should be usable with errors.Is")
	}
}

// A message is plain text, though every content body is stored as HTML.
func TestContactMessageTextIsWhatTheSenderTyped(t *testing.T) {
	db, _, repository, _ := contentCommandTestRuntime(t)
	for _, typed := range []string{
		"What's the price for <5 mm> \"A\" & B?\nThanks",
		"<b>bold</b> <script>alert(1)</script> <foo>",
		"typed &amp; and &#39; literally",
	} {
		if err := repository.CreateContactMessage(context.Background(), ContactMessageInput{Name: "Jane", Message: typed}); err != nil {
			t.Fatal(err)
		}
		var stored Content
		if err := db.Order("id DESC").First(&stored).Error; err != nil {
			t.Fatal(err)
		}
		if strings.Contains(stored.Content, "<") {
			t.Errorf("stored with markup: %q", stored.Content)
		}
		if got := ContactMessageText(&stored); got != typed {
			t.Errorf("text = %q, want %q", got, typed)
		}
		// Opening a message in the admin saves it again.
		if err := repository.Update(&stored); err != nil {
			t.Fatal(err)
		}
		if got := ContactMessageText(&stored); got != typed {
			t.Errorf("after saving again: %q, want %q", got, typed)
		}
	}
	// Messages stored by earlier versions read the same way.
	if got := ContactMessageText(&Content{Content: "What&#39;s new &amp; good?"}); got != "What's new & good?" {
		t.Errorf("older message = %q", got)
	}
	if got := ContactMessageText(nil); got != "" {
		t.Errorf("no message = %q", got)
	}
}
