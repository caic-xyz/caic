// Converts tag selection globs to the regular expression used by md.

package runtime

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/gobwas/glob/syntax"
)

// GitTagRegexp converts globs matched against whole tag names. Wildcards also
// match slashes. An empty list selects no tags.
func GitTagRegexp(patterns []string) (string, error) {
	if len(patterns) == 0 {
		return "", nil
	}
	parts := make([]string, 0, len(patterns))
	for i, pattern := range patterns {
		if pattern == "" {
			return "", fmt.Errorf("gitTagGlobs[%d]: empty pattern", i)
		}
		var b strings.Builder
		var inClass bool
		lexer := syntax.NewLexer(pattern)
	tokens:
		for {
			token := lexer.Next()
			switch token.Type {
			case syntax.EOF:
				break tokens
			case syntax.Error:
				return "", fmt.Errorf("gitTagGlobs[%d]: %s", i, token.Data)
			case syntax.Text:
				literal := regexp.QuoteMeta(token.Data)
				if inClass {
					literal = strings.ReplaceAll(literal, "-", `\-`)
				}
				b.WriteString(literal)
			case syntax.Any, syntax.Super:
				b.WriteString(".*")
			case syntax.Single:
				b.WriteByte('.')
			case syntax.RangeOpen:
				inClass = true
				b.WriteByte('[')
			case syntax.RangeClose:
				inClass = false
				b.WriteByte(']')
			case syntax.Not:
				b.WriteByte('^')
			case syntax.RangeLo, syntax.RangeHi:
				for _, r := range token.Data {
					fmt.Fprintf(&b, `\x{%x}`, r)
				}
			case syntax.RangeBetween:
				b.WriteByte('-')
			case syntax.TermsOpen:
				b.WriteString("(?:")
			case syntax.TermsClose:
				b.WriteByte(')')
			case syntax.TermSeparator:
				b.WriteByte('|')
			}
		}
		part := b.String()
		if _, err := regexp.Compile(part); err != nil {
			return "", fmt.Errorf("gitTagGlobs[%d]: %w", i, err)
		}
		parts = append(parts, part)
	}
	return "^(?:" + strings.Join(parts, "|") + ")$", nil
}
