package gopresslanding

import (
	"html/template"
	"regexp"
	"strings"
)

var reHTMLTags = regexp.MustCompile(`<[^>]*>`)

// DefaultFuncMap returns the template helpers that core does not provide.
func DefaultFuncMap() template.FuncMap {
	return template.FuncMap{
		"stripTags": func(s string) string {
			return strings.TrimSpace(reHTMLTags.ReplaceAllString(s, " "))
		},
		// seq counts from 0: seq 3 is 0, 1, 2.
		"seq": func(n int) []int {
			s := make([]int, n)
			for i := range s {
				s[i] = i
			}
			return s
		},
	}
}
