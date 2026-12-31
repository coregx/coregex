package coregex

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func compareReverseWithStdlib(t *testing.T, pattern, input string) {
	t.Helper()
	std := regexp.MustCompile(pattern)
	re, err := Compile(pattern)
	if err != nil {
		t.Fatalf("Compile(%q): %v", pattern, err)
	}

	if got, want := re.MatchString(input), std.MatchString(input); got != want {
		t.Errorf("pattern %q, input %q: MatchString = %v, stdlib = %v", pattern, input, got, want)
	}
	if got, want := re.FindStringIndex(input), std.FindStringIndex(input); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("pattern %q, input %q: FindStringIndex = %v, stdlib = %v", pattern, input, got, want)
	}
	if got, want := re.FindAllStringIndex(input, -1), std.FindAllStringIndex(input, -1); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("pattern %q, input %q: FindAllStringIndex = %v, stdlib = %v", pattern, input, got, want)
	}
	if got, want := re.CountString(input, -1), len(std.FindAllStringIndex(input, -1)); got != want {
		t.Errorf("pattern %q, input %q: CountString = %d, stdlib = %d", pattern, input, got, want)
	}
	if got, want := re.ReplaceAllLiteralString(input, "X"), std.ReplaceAllLiteralString(input, "X"); got != want {
		t.Errorf("pattern %q, input %q: ReplaceAllLiteralString = %q, stdlib = %q", pattern, input, got, want)
	}
}

func TestReverseSuffixStdlibParity(t *testing.T) {
	cases := []struct{ pattern, input string }{
		{`(?m)^/.*[\w-]+\.php`, "/.php"},
		{`(?m)^ab.*bc`, "abc"},
		{`(?m)^ab.*bc`, "abcbc"},
		{`(?m)^a.*[0-9]+bc`, "axxxbc"},
		{`(?m)^a.*[0-9]+bc`, "axxxbc\na1bc2bc"},
		{`(?m)^/.*\.php$`, "/foo.php/bar"},
		{`(?m)^/.*\.php$`, "/foo.php/bar\n/ok.php\n"},
		{`(?m)^/.*\.php`, "/a.php/b.php\n/c.php"},
		{`(?m)^/.*?\.php`, "/a.php/b.php\n/c.php"},
		{`(?m)^/.+\.php`, "/.php\n/ok.php"},
		{`(?m)^/(foo|foobar).*\.php`, "/.php\n/foo.php"},
		{`(?m)^/(?i:foo).*\.php`, "/.php\n/Foo.php"},
		{`(?ms)^[a-z].*\.php`, "a\n1.php"},
		{`(?ms)^[a-z].*\.php`, "a\n" + strings.Repeat("1", 125) + ".php"},
		{`(?ms)^/a.*\.php`, "/a\nfoo.php"},
		{`(?ms)^/a.*\.php`, "x/a\nfoo.php\n/a\nbar.php"},
		{`(?ms)^/a.+\.php`, "/a\nfoo.php"},
		{`(?m)^/.*(?s:.+)[a-z]+\.php`, "/a\nfoo.php"},
		{`(?m)^/.*\nfoo`, "/a\nfoo"},
		{`.*[0-9]+\.txt`, "hello.txt"},
		{`.*[0-9]+\.txt`, "hello.txt 1.txt\n2.txt"},
		{`.*(?:foo|bar)baz`, "xxxbaz"},
		{`.*(?:foo|bar)baz`, "xxxbaz foobaz"},
		{`.*(?:food|good)`, "mood\nfood good"},
		{`.*[0-9]+\.(txt|log)`, "hello.txt"},
		{`.*[0-9]+\.(txt|log)`, "hello.txt 1.log\n2.txt"},
		{`.*?\.txt`, "a.txt b.txt"},
		{`.*?\.(txt|log)`, "a.txt b.log"},
		{`.*\nfoo`, "a\nfoo"},
		{`.*\n(foo|bar)`, "a\nfoo\nb\nbar"},
		{`(?m).*\.txt$`, "foo.txt bar"},
		{`(?m).*\.txt$`, strings.Repeat("x", 125) + ".txt\n"},
		{`(?m).*\.(txt|log)$`, "foo.txt bar\nbaz.log"},
		{`(?m).*\.(txt|log)$`, strings.Repeat("x", 125) + ".txt\n"},
		{`(?m)[a-z]+\.txt$`, "foo.txt bar"},
		{`(?m)[a-z]+\.txt$`, "foo.txt bar.txt"},
		{`(?m)[a-z]+\.(txt|log)$`, "foo.txt bar"},
		{`(?m)[a-z]+\.(txt|log)$`, "foo.txt bar.log"},
		{`(?m)(?:^a){1,2}\.txt`, "xa.txt"},
		{`.+(?i:foo)(?:bar)`, "xFOObar"},
		{`.+(?i:a)(?:txt|log)`, "xAtxt"},
		{`.+(?i:a)(?:txt|log)`, "xalog"},
		{`.+(?i:abcdefghij)`, "xAbCdEfGhIj"},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%q/%q", c.pattern, c.input), func(t *testing.T) {
			compareWithStdlib(t, c.pattern, c.input)
			compareReverseWithStdlib(t, c.pattern, c.input)
		})
	}
}

// TestReverseWordBoundaryGenericDFA covers the counterexample where a
// word-boundary pattern with literals selects generic UseDFA and its reverse
// start search uses an assertion-free reverse NFA.
func TestReverseWordBoundaryGenericDFA(t *testing.T) {
	cases := []struct{ pattern, input string }{
		{`(?:\bfoo|\bbar).*`, "xfoo bar"},
		{`\bfoo|foo.*`, "xfoo bar"},
		{`(?:\bfoo|\bbar).*`, "foo bar"},
		{`(?:\bfoo|\bbar).*`, "xfoo\nbar"},
	}
	for _, c := range cases {
		compareReverseWithStdlib(t, c.pattern, c.input)
	}
}

// TestReverseInnerUniversalPlusRequiresNonEmpty covers the dotall universal
// shortcuts in ReverseInner: .+ requires at least one prefix/suffix rune, and
// a trailing .+ is not optional. The shortcuts must not turn a missing side
// into a match or report the whole input for FindAll.
func TestReverseInnerUniversalPlusRequiresNonEmpty(t *testing.T) {
	patterns := []string{
		`(?s).+inner.+`, `.+inner.+`,
		`(?s).+inner.*`, `.+inner.*`,
		`(?s).*inner.+`, `.*inner.+`,
		`(?s).*inner.*`, `.*inner.*`,
	}
	inputs := []string{
		"", "inner", "innerY", "Xinner", "XinnerY", "XXinnerYY",
		"a\ninner\nb", "inner\nX", "X\ninner", "zXinnerYz", "innerXinnerY",
		"\xffinner", "Xinner\xff", "\xef\xbd\xbdinner",
	}
	for _, pattern := range patterns {
		for _, input := range inputs {
			compareReverseWithStdlib(t, pattern, input)
		}
	}
}

// TestReverseInnerEmptyPrefixBoundary covers an inner literal at the start of
// the search window: a nullable prefix must match an empty prefix at pos==at,
// including composite prefixes like .*x?.
func TestReverseInnerEmptyPrefixBoundary(t *testing.T) {
	cases := []struct{ pattern, input string }{
		{`.*foo.*`, "foo"},
		{`.*foo.*`, "foo\nafoo"},
		{`.*foo.*`, "a foo b"},
		{`.*foo.*`, "xfoo bar"},
		{`.*(?:x)?foo.*`, "foo"},
		{`.*(?:x)?foo.*`, "foo\nafoo"},
		{`.*(?:x)?foo.*`, "xfoo"},
		{`.*(?:x)?foo.*`, "x foo"},
		{`.*foo.*`, "foo\nfoofoo"},
		{`.*ERROR[0-9]+`, "ERROR123 and ERROR456"},
		{`.+ERROR[0-9]+`, "xERROR1 and ERROR2"},
		{`.*?ERROR[0-9]+`, "ERROR123 and ERROR456"},
		{`[a-z]+ERROR[0-9]+`, "xERROR1 and ERROR2"},
		{`[a-z0-9]+a[0-9]*`, "aaa"},
		{`[a-z0-9]+a[0-9]*`, "aaaa"},
		{`[a-z0-9]+a[0-9]*`, "aa1a2"},
		{`[a-z0-9]+a[0-9]*`, "xxa1a2a3"},
		{`[a-z0-9]+a[0-9]*`, "a"},
	}
	for _, c := range cases {
		compareReverseWithStdlib(t, c.pattern, c.input)

		std := regexp.MustCompile(c.pattern)
		re := MustCompile(c.pattern)
		if got, want := re.FindStringSubmatchIndex(c.input), std.FindStringSubmatchIndex(c.input); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("pattern %q, input %q: FindStringSubmatchIndex = %v, stdlib = %v", c.pattern, c.input, got, want)
		}
		if got, want := re.FindAllStringSubmatchIndex(c.input, -1), std.FindAllStringSubmatchIndex(c.input, -1); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("pattern %q, input %q: FindAllStringSubmatchIndex = %v, stdlib = %v", c.pattern, c.input, got, want)
		}
		if got, want := re.Split(c.input, -1), std.Split(c.input, -1); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("pattern %q, input %q: Split = %q, stdlib = %q", c.pattern, c.input, got, want)
		}
	}
}

// TestReverseCoveringClassRepetitionDifferential checks byte-complete class
// repetitions (and adjacent universal dots) against stdlib on valid, invalid
// and multiline inputs.
func TestReverseCoveringClassRepetitionDifferential(t *testing.T) {
	patterns := []string{
		`[^\s]+\.txt`,
		`/api/[^ "]+`,
		`POST [^ ]* HTTP`,
		`password=[^&\s"]+`,
		`token=[^&\s"]+|api[_-]?key=[^&\s"]+`,
		`session[_-]?id=[^&\s"]+`,
		`(?s).+.+$`,
		`(?s).+[^\s]$`,
		`[^\s]+[^ ]+$`,
		`[^\s]{2}\.txt`,
		`[^é]+\.txt`,
		`(?i)k[^\s]+`,
	}
	inputs := []string{
		"", "a", "é", "ｽ", "é.txt", "\xbd.txt", "\xef\xbd\xbd.txt",
		"K", "k", "K", "a b", "a  b", "password=x&y", "password=é",
		"/api/x", "POST x HTTP", "x\nerror\n", "éinner", "inneré", "\xffinner",
	}
	for _, pattern := range patterns {
		for _, input := range inputs {
			compareReverseWithStdlib(t, pattern, input)
		}
	}
}

// TestReverseLookInvalidUTF8Differential checks that LookInvalidUTF8 is not
// lost in reverse paths: valid runes ending in a continuation byte must not be
// split into a fake U+FFFD, while orphan/truncated bytes must still match a
// literal U+FFFD and a dot.
func TestReverseLookInvalidUTF8Differential(t *testing.T) {
	fffd := "�"
	patterns := []string{
		fffd + `$`,
		`.$`,
		`..$`,
		`[^é]b$`,
		fffd + `\.txt`,
		`.*` + fffd + `\.txt`,
		`[^\s]+\.txt`,
		`(?m)^/.*\.php`,
		`.*error.*`,
	}
	inputs := []string{
		"é",
		"ｽ", // U+FF7D: EF BD BD (ends with BD, a continuation byte)
		"\xbd",
		"\xef\xbd",
		"\xef\xbf\xbd",
		"\xbd.txt",
		"\xef\xbd\xbd.txt",
		"\xef\xbf\xbd.txt",
		"\xc3\xa9.txt",
		"x\nerror\n",
		"/usr/local/index.php\nno",
		"plain text",
	}
	for _, p := range patterns {
		for _, in := range inputs {
			compareReverseWithStdlib(t, p, in)
		}
	}
}
