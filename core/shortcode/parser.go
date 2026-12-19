// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package shortcode

import (
	"context"
	"fmt"
	"html"
	"html/template"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxTagLen bounds how far the scanner looks for a tag's closing bracket.
const maxTagLen = 4096

// tag is one scanned [name ...], [name .../] or [/name].
type tag struct {
	start, end int // s[start:end] is the whole tag including brackets
	name       string
	rawAttrs   string
	selfClose  bool
	closing    bool
}

// Render expands every registered shortcode in input. data is handed to
// handlers through Context.Data.
func (r *Registry) Render(ctx context.Context, input string, data any) template.HTML {
	if r == nil || !strings.Contains(input, "[") {
		return template.HTML(input)
	}
	budget := maxTagsPerRender
	return template.HTML(r.render(ctx, input, data, 0, &budget))
}

func (r *Registry) render(ctx context.Context, s string, data any, depth int, budget *int) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		j := strings.IndexByte(s[i:], '[')
		if j < 0 {
			break
		}
		pos := i + j
		if next, ok := r.writeEscaped(&b, s, i, pos); ok {
			i = next
			continue
		}
		t, ok := scanTag(s, pos)
		def, registered := r.lookup(t.name)
		if !ok || t.closing || !registered || *budget <= 0 {
			b.WriteString(s[i : pos+1])
			i = pos + 1
			continue
		}
		*budget--
		sc, end := r.collect(s, t, def)
		before := s[i:pos]
		if !def.Inline {
			if trimmed, after, unwrapped := unwrapParagraph(before, s, end); unwrapped {
				before, end = trimmed, after
				sc.Content = trimEdgeParagraph(sc.Content)
			}
		}
		b.WriteString(before)
		b.WriteString(string(r.invoke(ctx, def, sc, data, depth+1, budget)))
		i = end
	}
	b.WriteString(s[i:])
	return b.String()
}

// writeEscaped handles [[name]], which prints the literal [name].
func (r *Registry) writeEscaped(b *strings.Builder, s string, i, pos int) (int, bool) {
	if pos+1 >= len(s) || s[pos+1] != '[' {
		return 0, false
	}
	t, ok := scanTag(s, pos+1)
	if !ok || !r.Has(t.name) || t.end >= len(s) || s[t.end] != ']' {
		return 0, false
	}
	b.WriteString(s[i:pos])
	b.WriteString(s[pos+1 : t.end])
	return t.end + 1, true
}

// collect builds the Shortcode for an opening tag and returns the index just
// past it (past its closing tag when it encloses content).
func (r *Registry) collect(s string, t tag, def Definition) (Shortcode, int) {
	sc := Shortcode{Name: def.Name, Attrs: parseAttrs(t.rawAttrs)}
	if t.selfClose {
		return sc, t.end
	}
	if cs, ce, found := findClose(s, t.end, t.name); found {
		sc.Content = s[t.end:cs]
		sc.Enclosed = true
		return sc, ce
	}
	return sc, t.end
}

func (r *Registry) invoke(ctx context.Context, def Definition, sc Shortcode, data any, depth int, budget *int) (out template.HTML) {
	defer func() {
		if rec := recover(); rec != nil {
			r.report(def.Name, fmt.Errorf("panic: %v", rec))
			out = ""
		}
	}()
	c := &Context{ctx: ctx, data: data, registry: r, depth: depth, budget: budget}
	html, err := def.Handler(c, sc)
	if err != nil {
		r.report(def.Name, err)
		return ""
	}
	return html
}

// findClose finds the [/name] matching an opening tag that ended at from,
// counting nested enclosing tags of the same name.
func findClose(s string, from int, name string) (closeStart, closeEnd int, found bool) {
	depth := 1
	k := from
	for k < len(s) {
		j := strings.IndexByte(s[k:], '[')
		if j < 0 {
			return 0, 0, false
		}
		pos := k + j
		t, ok := scanTag(s, pos)
		if !ok || t.name != name {
			k = pos + 1
			continue
		}
		switch {
		case t.closing:
			depth--
			if depth == 0 {
				return t.start, t.end, true
			}
		case !t.selfClose:
			depth++
		}
		k = t.end
	}
	return 0, 0, false
}

// scanTag parses the tag starting at s[pos] == '['.
func scanTag(s string, pos int) (tag, bool) {
	t := tag{start: pos}
	k := pos + 1
	if k < len(s) && s[k] == '/' {
		t.closing = true
		k++
	}
	nameStart := k
	for k < len(s) && isNameByte(s[k]) {
		k++
	}
	if k == nameStart || k-nameStart > 64 {
		return t, false
	}
	t.name = strings.ToLower(s[nameStart:k])
	if !isLetter(t.name[0]) {
		return t, false
	}
	if t.closing {
		if k < len(s) && s[k] == ']' {
			t.end = k + 1
			return t, true
		}
		return t, false
	}
	end, ok := scanAttrEnd(s, k)
	if !ok {
		return t, false
	}
	inner := s[k:end]
	if strings.HasSuffix(strings.TrimRightFunc(inner, isSpace), "/") {
		t.selfClose = true
		inner = strings.TrimSuffix(strings.TrimRightFunc(inner, isSpace), "/")
	}
	if inner != "" && !startsWithSpace(inner) && !strings.HasPrefix(inner, "&nbsp;") {
		return t, false
	}
	t.rawAttrs = inner
	t.end = end + 1
	return t, true
}

// scanAttrEnd returns the index of the unquoted ']' closing a tag whose
// attributes start at k.
func scanAttrEnd(s string, k int) (int, bool) {
	limit := min(len(s), k+maxTagLen)
	var quote byte
	for i := k; i < limit; i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == ']':
			return i, true
		case c == '[' || c == '<' || c == '\n':
			return 0, false
		}
	}
	return 0, false
}

// unwrapParagraph removes the <p> before and </p> after a block shortcode that
// is the only content of its paragraph.
func unwrapParagraph(before, s string, end int) (string, int, bool) {
	trimmedBefore := strings.TrimRightFunc(before, isSpace)
	if !strings.HasSuffix(strings.ToLower(trimmedBefore), "<p>") {
		return before, end, false
	}
	rest := s[end:]
	afterSpace := strings.TrimLeftFunc(rest, isSpace)
	if !strings.HasPrefix(strings.ToLower(afterSpace), "</p>") {
		return before, end, false
	}
	consumed := len(rest) - len(afterSpace) + len("</p>")
	return trimmedBefore[:len(trimmedBefore)-len("<p>")], end + consumed, true
}

// trimEdgeParagraph drops the dangling </p> and <p> an editor leaves at the
// edges of content enclosed by an unwrapped block shortcode.
func trimEdgeParagraph(content string) string {
	c := strings.TrimLeftFunc(content, isSpace)
	if strings.HasPrefix(strings.ToLower(c), "</p>") {
		c = c[len("</p>"):]
	}
	t := strings.TrimRightFunc(c, isSpace)
	if strings.HasSuffix(strings.ToLower(t), "<p>") {
		t = t[:len(t)-len("<p>")]
	}
	return t
}

// parseAttrs parses key="value", key='value', key=value and positional
// values. Input is HTML from an editor, so entities are decoded first and
// typographic quotes are accepted as delimiters.
func parseAttrs(raw string) Attrs {
	attrs := Attrs{}
	s := html.UnescapeString(raw)
	positional := 0
	i := 0
	for {
		i = skipSpace(s, i)
		if i >= len(s) {
			return attrs
		}
		key, next := readKey(s, i)
		if key != "" && next < len(s) && s[next] == '=' {
			value, after := readValue(s, next+1)
			attrs[strings.ToLower(key)] = value
			i = after
			continue
		}
		value, after := readValue(s, i)
		if after == i {
			_, size := utf8.DecodeRuneInString(s[i:])
			i += size
			continue
		}
		attrs[strconv.Itoa(positional)] = value
		positional++
		i = after
	}
}

func readKey(s string, i int) (string, int) {
	k := i
	for k < len(s) && isNameByte(s[k]) {
		k++
	}
	return s[i:k], k
}

func readValue(s string, i int) (string, int) {
	if i >= len(s) {
		return "", i
	}
	open, size := utf8.DecodeRuneInString(s[i:])
	if closer, ok := closingQuote(open); ok {
		start := i + size
		if end := strings.IndexRune(s[start:], closer); end >= 0 {
			return s[start : start+end], start + end + utf8.RuneLen(closer)
		}
		return s[start:], len(s)
	}
	k := i
	for k < len(s) {
		r, sz := utf8.DecodeRuneInString(s[k:])
		if isSpace(r) {
			break
		}
		k += sz
	}
	return s[i:k], k
}

func closingQuote(r rune) (rune, bool) {
	switch r {
	case '"', '\'':
		return r, true
	case '\u201c', '\u201d':
		return '\u201d', true
	case '\u2018', '\u2019':
		return '\u2019', true
	}
	return 0, false
}

func skipSpace(s string, i int) int {
	for i < len(s) {
		r, sz := utf8.DecodeRuneInString(s[i:])
		if !isSpace(r) {
			return i
		}
		i += sz
	}
	return i
}

func startsWithSpace(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return isSpace(r)
}

func isSpace(r rune) bool { return unicode.IsSpace(r) || r == '\u00a0' }

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' }

func isNameByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}
