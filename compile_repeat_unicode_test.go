package coregex

import (
	"reflect"
	"regexp"
	"testing"
)

func TestRepeatMinFoldCaseFFFDAnd4ByteUTF8_E2E(t *testing.T) {
	t.Run("repeat min captures match stdlib", func(t *testing.T) {
		for _, pat := range []string{`(a?){1,}`, `(a?){2,}`, `(a?){1,}?`, `(a?){2,}?`} {
			std := regexp.MustCompile(pat)
			cr := MustCompile(pat)
			for _, in := range []string{"", "a", "aa", "b"} {
				want := std.FindStringSubmatchIndex(in)
				got := cr.FindStringSubmatchIndex(in)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%q on %q: got %v, want %v", pat, in, got, want)
				}
			}
		}
	})

	t.Run("FoldCase U+FFFD matches invalid UTF-8 bytes", func(t *testing.T) {
		for _, pat := range []string{`(?i)^(\x{FFFD})`, `(?i)\x{FFFD}`, `(?i)a\x{FFFD}b`, `(?i)^(\x{FFFD}){2,}$`} {
			std := regexp.MustCompile(pat)
			cr := MustCompile(pat)
			for _, in := range []string{"\xff", "\xff\xff", "\x80", "\xef\xbf\xbd", "a\xffb", "A\xffB", "a"} {
				if got, want := cr.MatchString(in), std.MatchString(in); got != want {
					t.Errorf("%q on %x: MatchString=%v, want %v", pat, in, got, want)
				}
				if got, want := cr.FindStringIndex(in), std.FindStringIndex(in); !reflect.DeepEqual(got, want) {
					t.Errorf("%q on %x: FindStringIndex=%v, want %v", pat, in, got, want)
				}
				if got, want := cr.FindStringSubmatchIndex(in), std.FindStringSubmatchIndex(in); !reflect.DeepEqual(got, want) {
					t.Errorf("%q on %x: FindStringSubmatchIndex=%v, want %v", pat, in, got, want)
				}
			}
		}
	})

	t.Run("4-byte UTF-8 range does not overmatch outside range", func(t *testing.T) {
		std := regexp.MustCompile(`^([\x{10000}-\x{10100}])`)
		cr := MustCompile(`^([\x{10000}-\x{10100}])`)
		for _, in := range []string{"😀", "\U00010000", "\U00010100", "\U00010101", "\U0010FFFF"} {
			if got, want := cr.MatchString(in), std.MatchString(in); got != want {
				t.Errorf("on %q: MatchString=%v, want %v", in, got, want)
			}
			if got, want := cr.FindStringIndex(in), std.FindStringIndex(in); !reflect.DeepEqual(got, want) {
				t.Errorf("on %q: FindStringIndex=%v, want %v", in, got, want)
			}
		}
	})
}
