// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package textutil

import (
	"testing"
	"unicode/utf8"
)

func TestTruncate(t *testing.T) {
	for _, tc := range []struct {
		name, in, suffix, want string
		max                    int
	}{
		{"short", "abc", "...", "abc", 3},
		{"cut", "abcd", "...", "abc...", 3},
		{"no suffix", "abcd", "", "abc", 3},
		{"chinese fits", "洁净室", "...", "洁净室", 3},
		{"chinese cut", "洁净室照明", "…", "洁净室…", 3},
		{"mixed", "H14过滤器", "", "H14过", 4},
		{"zero", "abc", "...", "...", 0},
		{"negative", "abc", "", "", -1},
		{"empty", "", "...", "", 5},
	} {
		got := Truncate(tc.in, tc.max, tc.suffix)
		if got != tc.want || !utf8.ValidString(got) {
			t.Errorf("%s: Truncate(%q, %d, %q) = %q, want %q", tc.name, tc.in, tc.max, tc.suffix, got, tc.want)
		}
	}
}
