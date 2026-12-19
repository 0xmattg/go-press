// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package shortcode

import "strings"

// Strip removes every registered shortcode from input, including the content
// an enclosing shortcode wraps. Use it where shortcodes cannot be expanded,
// such as excerpts, feeds and meta descriptions. Unregistered tags are kept.
func (r *Registry) Strip(input string) string {
	if r == nil || !strings.Contains(input, "[") {
		return input
	}
	var b strings.Builder
	b.Grow(len(input))
	i := 0
	for i < len(input) {
		j := strings.IndexByte(input[i:], '[')
		if j < 0 {
			break
		}
		pos := i + j
		t, ok := scanTag(input, pos)
		def, registered := r.lookup(t.name)
		if !ok || t.closing || !registered {
			b.WriteString(input[i : pos+1])
			i = pos + 1
			continue
		}
		_, end := r.collect(input, t, def)
		b.WriteString(input[i:pos])
		i = end
	}
	b.WriteString(input[i:])
	return b.String()
}
