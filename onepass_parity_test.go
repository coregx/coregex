package coregex

import (
	"reflect"
	"regexp"
	"slices"
	"testing"
)

func TestOnePassSubmatchParity(t *testing.T) {
	tests := []struct{ pattern, input string }{
		{`^(a)\B`, "a"},
		{`^(a)\bb`, "ab"},
		{`(\b|ba)`, ""},
		{`(?ms)b([a-b])^`, "ba"},
		{`(?ms)$(1{1,2}|(?:ab){1,}?)`, "ab"},
		{`^(a)+?`, "aa"},
		{`^(a){1,}?`, "aa"},
		{`^(a)*?`, "aa"},
		{`^(a)??`, "a"},
		{`(|.{1,2})`, "a"},
		{`([a-c]{1,}?)`, "ab"},
		{`^(a)`, "ab"},
		{`^(a)+`, "aaa!"},
		{`^((ab)*)`, "abax"},
		{`^prefix([a-z]+)$`, "prefixabc"},
		{`^prefix([a-z]+)$`, "prefixabc!"},
		{`\A(a)\z`, "a\n"},
		{`^(a)+?$`, "aaa"},
		{`^(a)+?\b`, "aaa!"},
		{`(?m)^(a)$`, "a\nba\na"},
		{`(?m)^(a)$`, "x\na\na"},
		{`\b(a)\b`, "aa a a!"},
		{`(\b|ba)`, "ba ba"},
		{`(a|ab)`, "ab ab"},
		{`(a)+?`, "zaa aa"},
		{`(a)*?`, "aéa"},
		{`(\B)`, "xéx"},
		{`(a|\B)`, "a☃z"},
		{`(\B)`, "!\x80!"},
		{`(?i)(\x{FFFD}+)`, "\xff�!\x80"},
		{`(\x{FFFD}+)`, "\xff"},
		{`(\x{FFFD}+)`, "\xef\xbf!�\xffé\xfe"},
		{`(\x{FFFD})(\x{FFFD})`, "\xff�!�\xff"},
		{`(\x{FFFD})+?`, "\xff\xfe"},
		{`(a)?(\x{FFFD})?`, "aé\xff"},
		{`(.)+`, "a\xc2!\n\xe2\x82"},
	}

	for _, tc := range tests {
		t.Run(tc.pattern, func(t *testing.T) {
			re := MustCompile(tc.pattern)
			std := regexp.MustCompile(tc.pattern)
			checkOnePassSubmatches(t, re, std, tc.input)
			re.Longest()
			std.Longest()
			t.Run("Longest", func(t *testing.T) {
				checkOnePassSubmatches(t, re, std, tc.input)
			})
		})
	}
}

func checkOnePassSubmatches(t *testing.T, re *Regex, std *regexp.Regexp, input string) {
	t.Helper()
	if got, want := re.MatchString(input), std.MatchString(input); got != want {
		t.Errorf("MatchString(%q) = %v, want %v", input, got, want)
	}
	if got, want := re.FindStringIndex(input), std.FindStringIndex(input); !slices.Equal(got, want) {
		t.Errorf("FindStringIndex(%q) = %v, want %v", input, got, want)
	}
	if got, want := re.FindStringSubmatchIndex(input), std.FindStringSubmatchIndex(input); !slices.Equal(got, want) {
		t.Errorf("FindStringSubmatchIndex(%q) = %v, want %v", input, got, want)
	}
	data := []byte(input)
	for _, n := range []int{-1, 1, 0} {
		got, want := re.FindAllStringSubmatchIndex(input, n), std.FindAllStringSubmatchIndex(input, n)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("FindAllStringSubmatchIndex(%q, %d) = %v, want %v", input, n, got, want)
		}
		groups, wantGroups := re.FindAllSubmatch(data, n), std.FindAllSubmatch(data, n)
		if !reflect.DeepEqual(groups, wantGroups) {
			t.Errorf("FindAllSubmatch(%q, %d) = %q, want %q", input, n, groups, wantGroups)
		}
	}
}

// A valid two-byte rune and a truncated three-byte rune must not share
// cached transitions. Exercise the same compiled expression across inputs.
func TestOnePassRuneErrorReuse(t *testing.T) {
	const pattern = `(\x{FFFD}+)`
	re := MustCompile(pattern)
	std := regexp.MustCompile(pattern)
	for _, input := range []string{"é", "\xe2\x82", "\xc0\x80", "�", "\xff", "日", "\xf0\x9f"} {
		checkOnePassSubmatches(t, re, std, input)
	}
}

func TestOnePassPOSIXCaptures(t *testing.T) {
	const pattern = `(a|ab)`
	checkOnePassSubmatches(t, MustCompilePOSIX(pattern), regexp.MustCompilePOSIX(pattern), "ab ab")
}
