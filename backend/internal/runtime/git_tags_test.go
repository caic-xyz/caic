// Tests translating whole-name Git tag globs for md.

package runtime

import (
	"regexp"
	"testing"
)

func TestGitTagRegexp(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		pattern, err := GitTagRegexp([]string{`v[1-3].?`, `release/{stable,beta}/*`, `build/[!a]`, `go\+test`})
		if err != nil {
			t.Fatal(err)
		}
		selector, err := regexp.Compile(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"v2.0", "release/stable/product/v1", "release/beta/v2", "build/b", "go+test"} {
			if !selector.MatchString(name) {
				t.Errorf("expected %q to match", name)
			}
		}
		for _, name := range []string{"v4.0", "v2x0", "v2.00", "prefix/v2.0", "release/staging/v1", "build/a", "gootest"} {
			if selector.MatchString(name) {
				t.Errorf("unexpected match for %q", name)
			}
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, pattern := range []string{"", "v[", "[z-a]", "{a,b", `a\`} {
			if _, err := GitTagRegexp([]string{pattern}); err == nil {
				t.Errorf("invalid glob %q was accepted", pattern)
			}
		}
	})
}
