package coregex

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestLiteralAlternationParity(t *testing.T) {
	words := make([]string, 65)
	for i := range words {
		words[i] = fmt.Sprintf("%c%c0", 'a'+i/26, 'a'+i%26)
	}
	large := strings.Join(words, "|")
	words[1], words[16] = "foobar", "foo"
	for _, pattern := range []string{
		"foo|baz|foobar", "(foo|baz|foobar)",
		"aaa|foobar|ccc|ddd|eee|fff|ggg|hhh|foo",
		strings.Join(words[:33], "|"),
		large + "|foo|baz|foobar", "(" + large + "|foo|baz|foobar)",
		large + "|foobar|oba", large + "|foobar|baz|foo",
		"(" + large + "|foobar|oba)[0-9]+",
	} {
		for _, mode := range []string{"first", "longest", "posix"} {
			re, std := MustCompile(pattern), regexp.MustCompile(pattern)
			switch mode {
			case "longest":
				re.Longest()
				std.Longest()
			case "posix":
				re, std = MustCompilePOSIX(pattern), regexp.MustCompilePOSIX(pattern)
			}
			for _, input := range []string{"foobar", "xxxxxxxxxxxxxxxfoobar1 foobar2 baz"} {
				check := func(method string, got, want any) {
					t.Helper()
					if !reflect.DeepEqual(got, want) {
						t.Errorf("%s %s %q on %q: got %v, want %v", mode, method, pattern, input, got, want)
					}
				}
				check("MatchString", re.MatchString(input), std.MatchString(input))
				check("FindStringIndex", re.FindStringIndex(input), std.FindStringIndex(input))
				check("FindAllStringIndex", re.FindAllStringIndex(input, -1), std.FindAllStringIndex(input, -1))
				check("FindStringSubmatchIndex", re.FindStringSubmatchIndex(input), std.FindStringSubmatchIndex(input))
				check("FindAllStringSubmatchIndex", re.FindAllStringSubmatchIndex(input, -1), std.FindAllStringSubmatchIndex(input, -1))
			}
		}
	}

	for _, pattern := range []string{`(?m)(?:^foo|bar)`, `\b(?:` + large + `)\b`, `(?m)^(?:` + large + `)`} {
		re, std := MustCompile(pattern), regexp.MustCompile(pattern)
		input := "xbar xfoo xaa0x\naa0\nfoo"
		if got, want := re.FindAllStringIndex(input, -1), std.FindAllStringIndex(input, -1); !reflect.DeepEqual(got, want) {
			t.Errorf("%q on %q: got %v, want %v", pattern, input, got, want)
		}
	}
}

func TestCopyCompileModeParity(t *testing.T) {
	for _, pattern := range []string{`^abc$`, `foo|baz|foobar`, `\d`} {
		original, err := CompilePOSIX(pattern)
		std, stdErr := regexp.CompilePOSIX(pattern)
		if (err == nil) != (stdErr == nil) {
			t.Fatalf("CompilePOSIX(%q): got %v, want %v", pattern, err, stdErr)
		}
		if stdErr != nil {
			continue
		}
		clone := original.Copy()
		if clone == nil || !clone.longest {
			t.Fatalf("Copy lost POSIX mode for %q", pattern)
		}
		for _, input := range []string{"x\nabc\ny", "foobar", "5d"} {
			if got, want := clone.FindStringIndex(input), std.FindStringIndex(input); !reflect.DeepEqual(got, want) {
				t.Errorf("copy of %q on %q: got %v, want %v", pattern, input, got, want)
			}
		}
		p, c := clone.LiteralPrefix()
		if want, complete := std.LiteralPrefix(); p != want || c != complete {
			t.Errorf("POSIX prefix of %q: got (%q, %v), want (%q, %v)", pattern, p, c, want, complete)
		}
	}

	cfg := DefaultConfig()
	cfg.EnableDFA = false
	cfg.MaxLiterals = 77
	re, err := CompileWithConfig("foo|baz|foobar", cfg)
	if err != nil {
		t.Fatal(err)
	}
	clone := re.Copy()
	if clone == nil || clone.config != cfg || clone.engine.Strategy() != re.engine.Strategy() {
		t.Fatal("Copy lost custom configuration")
	}
	clone.Longest()
	if re.FindString("foobar") != "foo" || clone.Copy().FindString("foobar") != "foobar" {
		t.Fatal("copies must preserve independent Longest settings")
	}
}

func TestLiteralPrefixAnchorAndRuneErrorParity(t *testing.T) {
	for _, pattern := range []string{
		"\ufffd", "a\ufffdb", "a(é\ufffd)b", "^a\ufffd$",
		`^abc$`, `^abc`, `abc$`, `(?m)^abc`, `(?m)^abc$`, `\Aabc\z`,
		`^abc.*$`, `^(abc)$`, `a^b`, `a(?i:12b)`, `abc+`, `(ab)+`,
	} {
		prefix, complete := MustCompile(pattern).LiteralPrefix()
		want, full := regexp.MustCompile(pattern).LiteralPrefix()
		if prefix != want || complete != full {
			t.Errorf("%q: got (%q, %v), want (%q, %v)", pattern, prefix, complete, want, full)
		}
	}
	// ^abc.* has valid non-complete literal prefix "abc" (matches Go's LiteralPrefix contract).
	if prefix, complete := MustCompile(`^abc.*`).LiteralPrefix(); prefix != "abc" || complete {
		t.Errorf("^abc.*: got (%q, %v), want (\"abc\", false)", prefix, complete)
	}
}

func TestReaderByteOffsetParity(t *testing.T) {
	for _, tc := range []struct{ pattern, input string }{
		{"a", "\xffa"},
		{"(.)", "\xffa"},
		{"(a)(.)?(b)", "é\xffa\xfeb"},
		{"(a)(x)?(b)", "\xff\xfeab\xff"},
		{"(\ufffd)(a)", "\ufffd\xffa"},
		{"(é)(a)", "界éa"},
		{"$", "a\xff"},
		{"z", "\xffa"},
	} {
		re, std := MustCompile(tc.pattern), regexp.MustCompile(tc.pattern)
		reader := func() *strings.Reader { return strings.NewReader(tc.input) }
		if got, want := re.FindReaderIndex(reader()), std.FindReaderIndex(reader()); !reflect.DeepEqual(got, want) {
			t.Errorf("FindReaderIndex %q on %q: got %v, want %v", tc.pattern, tc.input, got, want)
		}
		if got, want := re.FindReaderSubmatchIndex(reader()), std.FindReaderSubmatchIndex(reader()); !reflect.DeepEqual(got, want) {
			t.Errorf("FindReaderSubmatchIndex %q on %q: got %v, want %v", tc.pattern, tc.input, got, want)
		}
	}
}
