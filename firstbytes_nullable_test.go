package coregex

import (
	"reflect"
	"regexp"
	"testing"
)

func TestAnchoredFirstBytesNullableBranch_E2E(t *testing.T) {
	patterns := []string{
		`^(\A|a)b`,
		`^(\A|a)`,
		`^(a|$)`,
		`^(a|)b`,
		`^(\b|a)b`,
		`^(\B|a)b`,
		`^(a|(?m)$)\nb`,
		`^(\A|a)(\b|b)c`,
	}
	inputs := []string{"", "a", "b", "ab", "ac", "bc", "c", "abc", "\nb", "a\nb", "!b", "x"}

	for _, pat := range patterns {
		std := regexp.MustCompile(pat)
		cr := MustCompile(pat)

		for _, in := range inputs {
			if got, want := cr.MatchString(in), std.MatchString(in); got != want {
				t.Errorf("pattern %q on %q: MatchString=%v, want %v", pat, in, got, want)
			}
			if got, want := cr.FindStringIndex(in), std.FindStringIndex(in); !reflect.DeepEqual(got, want) {
				t.Errorf("pattern %q on %q: FindStringIndex=%v, want %v", pat, in, got, want)
			}
		}
	}
}
