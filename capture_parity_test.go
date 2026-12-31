package coregex

import (
	"fmt"
	"reflect"
	"regexp"
	"testing"
)

// Exercise both single searches and iterations that reuse search state. Compare
// byte slices as well as indices to distinguish unmatched and empty captures.
func checkCaptureParity(t *testing.T, pattern, input string) {
	t.Helper()
	re, std := MustCompile(pattern), regexp.MustCompile(pattern)
	b := []byte(input)
	for _, longest := range []bool{false, true} {
		if longest {
			re.Longest()
			std.Longest()
		}
		check := func(method string, got, want any) {
			t.Helper()
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%q on %q (longest=%v) %s = %v, want %v", pattern, input, longest, method, got, want)
			}
		}
		check("Match", re.Match(b), std.Match(b))
		check("Find", re.Find(b), std.Find(b))
		check("FindIndex", re.FindIndex(b), std.FindIndex(b))
		check("FindStringIndex", re.FindStringIndex(input), std.FindStringIndex(input))
		check("FindAllIndex", re.FindAllIndex(b, -1), std.FindAllIndex(b, -1))
		check("Count", re.Count(b, -1), len(std.FindAllIndex(b, -1)))
		check("FindSubmatch", re.FindSubmatch(b), std.FindSubmatch(b))
		check("FindAllSubmatch", re.FindAllSubmatch(b, -1), std.FindAllSubmatch(b, -1))
		check("FindStringSubmatchIndex", re.FindStringSubmatchIndex(input), std.FindStringSubmatchIndex(input))
		check("FindAllStringSubmatchIndex", re.FindAllStringSubmatchIndex(input, -1), std.FindAllStringSubmatchIndex(input, -1))
	}
}

func TestReverseInnerCandidateParity(t *testing.T) {
	for _, tc := range []struct{ pattern, input string }{
		{`.*((foo)X|(food)Y).*`, "foo\nfoodY"},
		{`.*((foo)X|(food)Y).*`, "afooX\nfoo\nfoodY tail"},
		{`A.*((foo)X|(food)Y)`, "Afoo\nfoodY"},
		{`prefix.*((foo)X|(food)Y)`, "prefixfoo\nfoodY"},
		{`^foo.*bar`, "foo\nbar"},
		{`[A-Z]+((foo)X|(food)Y).*`, "Afoo\nfoodY"},
		{`[A-Z]+((foo)X|(food)Y).*`, "Afoo\nBfoodY"},
		{`(?s).*((foo)X|(food)Y).*`, "foo"},
		{`(?s).*((foo)X|(food)Y).*`, "foo\nfoodY"},
		{`.*?foo([a-z]+?)`, "xfooabc\nyfoodef"},
		{`(?s).*?foo(.*?)`, "xfooabc\nyfoodef"},
		{`(?s:.*)foo(.*)`, "foo1\nfoo2"},
		{`.*foo(.*?)`, "fooabcfoodef"},
		{`.*((foo)X|(food)Y).*`, "foo\nfoo\nfoodY\nfooX"},
		{`.*((foo)X|(food)Y).*`, "fooXfooYfoodY"},
		{`.*((foo)X|(food)Y\n).*`, "fooXfoodY\nq"},
		{`.*((foo)X|(food)Y\s).*`, "fooXfoodY\nq"},
		{`.*((foo)X.+\n|(food)Y).*`, "fooXfoodY\nq"},
		{`.*foo(?:X.+|dY)`, "fooXfoodYx"},
		{`.*foo((?s:.+?))bar.*`, "fooXbarfoo\nbarx"},
	} {
		t.Run(fmt.Sprintf("%s/%q", tc.pattern, tc.input), func(t *testing.T) {
			checkCaptureParity(t, tc.pattern, tc.input)
		})
	}
}

func TestRuneErrorCaptureParity(t *testing.T) {
	for _, tc := range []struct{ pattern, input string }{
		{`(?i)(\x{FFFD}?[a-c]{1,}){1,}?`, "a\xffb"},
		{`(?i)(\x{FFFD}?[a-c]{1,}){1,}?`, "a\uFFFDB!\x80C"},
		{`(?i)(\x{FFFD}+?)`, "x\xff\uFFFD\xfe"},
		{`(\x{FFFD}*?)(\x{FFFD}*)`, "\xff\xfe"},
		{`(\x{FFFD}+?)`, "é"},
		{`(\x{FFFD})+`, "\xff\xfe"},
		{`(?i)(\x{FFFD})`, "\xff"},
	} {
		t.Run(fmt.Sprintf("%s/%q", tc.pattern, tc.input), func(t *testing.T) {
			checkCaptureParity(t, tc.pattern, tc.input)
		})
	}
}

func TestEndOfInputCaptureParity(t *testing.T) {
	for _, pattern := range []string{`()`, `(a*)`, `((b*))`, `(a)?()`} {
		for _, input := range []string{"", "x", "é", "ax"} {
			checkCaptureParity(t, pattern, input)
		}
	}
}
