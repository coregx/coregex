package coregex

import (
	"reflect"
	"regexp"
	"testing"
)

func TestDigitPrefilterStdlibParity(t *testing.T) {
	cases := []struct{ pattern, input string }{
		{`\d+\b\s+\d+`, "12 345"},
		{`[0-9]+\b\s+[0-9]+`, "12 345"},
		{`(?s)[0-9]+\b[^a]{0,2}\d?`, "12 34"},
		{`\d+\b\s+\d+`, "12 345 67 890"},
		{`\d+\b\s+\d+?`, "12 345 67 890"},
		{`[1-9]+:[0-9]+`, "01:23"},
		{`[1-9]+:[0-9]+`, "00:01 012:34 05:67"},
		{`[0-5]+:[0-9]+`, "9612:34 65:0"},
		{`[2-9]{2,}:[0-9]+`, "123:45"},
		{`[0-35-9]+:[0-9]+`, "142:30"},
		{`([0-9]+a|5b)`, "05b"},
		{`([0-9]+a|[0-9]b)`, "05b"},
		{`[0-9]+(?:\b|a)`, "123a 456"},
		{`\d+\b`, "123a 456"},
		{`\d+\B`, "123 "},
		{`\d+\d`, "123 4 56"},
		{`\d+^`, "123"},
		{`\d{2,}x`, "123"},
		{`\d{2,}5`, "1235"},
		{`[0-9]+?5`, "12535"},
		{`[0-9]{1,2}a`, "012a"},
		{`12|123`, "123"},
		{`[0-9]|[0-9][0-9]`, "12"},
		{`1|12|123`, "123"},
		{`(1|12|123)`, "xx123 123 12 1"},
	}
	for _, tc := range cases {
		t.Run(tc.pattern+"/"+tc.input, func(t *testing.T) {
			std, re := regexp.MustCompile(tc.pattern), MustCompile(tc.pattern)
			checkDigitParity(t, re, std, tc.input)
			// Reuse the warmed engine to catch stale leftmost-first results.
			std.Longest()
			re.Longest()
			checkDigitParity(t, re, std, tc.input)
		})
	}
}

func checkDigitParity(t *testing.T, re *Regex, std *regexp.Regexp, input string) {
	t.Helper()
	if got, want := re.MatchString(input), std.MatchString(input); got != want {
		t.Errorf("Longest=%v MatchString = %v, want %v", re.longest, got, want)
	}
	if got, want := re.FindStringIndex(input), std.FindStringIndex(input); !reflect.DeepEqual(got, want) {
		t.Errorf("Longest=%v FindStringIndex = %v, want %v", re.longest, got, want)
	}
	wantAll := std.FindAllStringIndex(input, -1)
	if got := re.FindAllStringIndex(input, -1); !reflect.DeepEqual(got, wantAll) {
		t.Errorf("Longest=%v FindAllStringIndex = %v, want %v", re.longest, got, wantAll)
	}
	if got := re.CountString(input, -1); got != len(wantAll) {
		t.Errorf("Longest=%v CountString = %d, want %d", re.longest, got, len(wantAll))
	}
	if got, want := re.ReplaceAllLiteralString(input, "#"), std.ReplaceAllLiteralString(input, "#"); got != want {
		t.Errorf("Longest=%v ReplaceAllLiteralString = %q, want %q", re.longest, got, want)
	}
	if got, want := re.FindAllStringSubmatchIndex(input, -1), std.FindAllStringSubmatchIndex(input, -1); !reflect.DeepEqual(got, want) {
		t.Errorf("Longest=%v FindAllStringSubmatchIndex = %v, want %v", re.longest, got, want)
	}
}
