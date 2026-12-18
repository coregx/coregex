package coregex

import (
	"fmt"
	"regexp"
	"testing"
)

// TestLongestFindAllAndCount verifies the optimized FindAll/Count loops honor
// Regex.Longest instead of running the leftmost-first direct DFA path.
func TestLongestFindAllAndCount(t *testing.T) {
	cases := []struct{ pattern, input string }{
		{`a|aa`, "aa"},
		{`(a|ab)`, "ab"},
		{`(a|ab)`, "xaby"},
		{`(?U).*foo.*`, "foobar"},
		{`(?U).*foo.*`, "foo bar foo"},
		{`(?m)(?U)^.*\.php`, "x.php y.php"},
		{`(?m)(?U)^.*\.php`, "a\nb.php c.php"},
		{`.*\.log$`, "a.log b.log"},
	}
	for _, c := range cases {
		std := regexp.MustCompile(c.pattern)
		std.Longest()
		re := MustCompile(c.pattern)
		re.Longest()

		if got, want := re.FindStringIndex(c.input), std.FindStringIndex(c.input); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("pattern %q, input %q: Longest FindStringIndex = %v, stdlib = %v", c.pattern, c.input, got, want)
		}
		if got, want := re.FindAllStringIndex(c.input, -1), std.FindAllStringIndex(c.input, -1); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("pattern %q, input %q: Longest FindAllStringIndex = %v, stdlib = %v", c.pattern, c.input, got, want)
		}
		if got, want := re.CountString(c.input, -1), len(std.FindAllStringIndex(c.input, -1)); got != want {
			t.Errorf("pattern %q, input %q: Longest CountString = %d, stdlib = %d", c.pattern, c.input, got, want)
		}
		if got, want := re.FindStringSubmatchIndex(c.input), std.FindStringSubmatchIndex(c.input); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("pattern %q, input %q: Longest FindStringSubmatchIndex = %v, stdlib = %v", c.pattern, c.input, got, want)
		}
		if got, want := re.FindAllStringSubmatchIndex(c.input, -1), std.FindAllStringSubmatchIndex(c.input, -1); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("pattern %q, input %q: Longest FindAllStringSubmatchIndex = %v, stdlib = %v", c.pattern, c.input, got, want)
		}
	}
}
