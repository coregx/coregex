package coregex

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestBacktrackerStdlibParity(t *testing.T) {
	for _, tc := range []struct {
		pattern, input string
		longest        bool
	}{
		{`\B`, "aéa", false},
		{`\B`, "aé中a", false},
		{`\B`, "a\x80\x80a", false},
		{`^.*z`, strings.Repeat("a", 4096) + "éz", false},
		{`[^a]{200}[^b]+`, strings.Repeat("x", 5000), false},
		{`^\b[a-z]{500}a+$`, strings.Repeat("a", 70000) + "!", false},
		{`^(?:a{500}|a{501})`, strings.Repeat("a", 40000), true},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			re, std := MustCompile(tc.pattern), regexp.MustCompile(tc.pattern)
			if tc.longest {
				re.Longest()
				std.Longest()
			}
			if got, want := re.MatchString(tc.input), std.MatchString(tc.input); got != want {
				t.Errorf("MatchString = %v, want %v", got, want)
			}
			if got, want := re.FindStringIndex(tc.input), std.FindStringIndex(tc.input); !reflect.DeepEqual(got, want) {
				t.Errorf("FindStringIndex = %v, want %v", got, want)
			}
			want := std.FindAllStringIndex(tc.input, -1)
			if got := re.FindAllStringIndex(tc.input, -1); !reflect.DeepEqual(got, want) {
				t.Errorf("FindAllStringIndex = %v, want %v", got, want)
			}
			if got := re.CountString(tc.input, -1); got != len(want) {
				t.Errorf("CountString = %d, want %d", got, len(want))
			}
			if got, want := re.ReplaceAllString(tc.input, "X"), std.ReplaceAllString(tc.input, "X"); got != want {
				t.Errorf("ReplaceAllString differs from stdlib (got %d bytes, want %d)", len(got), len(want))
			}
		})
	}
}
