// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

// Package textutil has text helpers shared by core, themes and plugins.
package textutil

// Truncate returns s unchanged when it has at most max characters, otherwise
// its first max characters followed by suffix. It counts characters, not
// bytes: cutting a string with s[:n] can split a Chinese character in two,
// which shows as "�" and which PostgreSQL refuses to store.
//
// Strip HTML tags first; a cut inside a tag leaves half of it in the text.
func Truncate(s string, max int, suffix string) string {
	if max < 0 {
		max = 0
	}
	if len(s) <= max {
		return s // at most max bytes, so at most max characters
	}
	count := 0
	for i := range s {
		if count == max {
			return s[:i] + suffix
		}
		count++
	}
	return s
}
