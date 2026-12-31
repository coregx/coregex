package meta

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/coregx/coregex/prefilter"
)

// Keep more than 64 distinct two-byte prefixes even after literal trimming.
func ahoLiteralAlternation() string {
	words := make([]string, 65)
	for i := range words {
		words[i] = fmt.Sprintf("%c%c0", 'a'+i/26, 'a'+i%26)
	}
	return strings.Join(words, "|")
}

func TestTeddyAndAhoCorasickOrder(t *testing.T) {
	large := ahoLiteralAlternation() + "|"
	for _, tc := range []struct {
		pattern  string
		strategy Strategy
	}{
		{"foo|baz|foobar", UseTeddy},
		{"aaa|foobar|ccc|ddd|eee|fff|ggg|hhh|foo", UseTeddy},
		{large + "foobar|oba", UseAhoCorasick},
		{large + "foobar|baz|foo", UseAhoCorasick},
		{large + "foo|baz|foobar", UseAhoCorasick},
		{large + "foobar|ob", UseAhoCorasick},
		{"(?:" + large + "foobar|oba)\\d+", UseNFA},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			e, err := Compile(tc.pattern)
			if err != nil {
				t.Fatal(err)
			}
			if e.Strategy() != tc.strategy {
				t.Fatalf("strategy = %v, want %v", e.Strategy(), tc.strategy)
			}
			if tc.strategy == UseNFA {
				if _, ok := e.prefilter.(*prefilter.AhoCorasickPrefilter); !ok {
					t.Fatalf("prefilter = %T, want AhoCorasick", e.prefilter)
				}
			}
			re := regexp.MustCompile(tc.pattern)
			input := []byte("xxxxxxxxxxxxxxxfoobar1 foobar2")
			for _, longest := range []bool{false, true} {
				e.SetLongest(longest)
				if longest {
					re.Longest()
				}
				for _, at := range []int{0, 1, 21} {
					want := re.FindIndex(input[at:])
					start, end := at+want[0], at+want[1]
					m := e.FindAt(input, at)
					if m == nil || m.Start() != start || m.End() != end {
						t.Errorf("Longest=%v FindAt(%d) = %v, want [%d %d]", longest, at, m, start, end)
					}
					s, f, ok := e.FindIndicesAt(input, at)
					if !ok || s != start || f != end {
						t.Errorf("Longest=%v FindIndicesAt(%d) = %d %d %v, want [%d %d]", longest, at, s, f, ok, start, end)
					}
					if at == 0 {
						if s, f, ok := e.FindIndices(input); !ok || s != start || f != end {
							t.Errorf("Longest=%v FindIndices = %d %d %v, want %v", longest, s, f, ok, want)
						}
					}
				}
			}
		})
	}
}

func TestFatTeddyFindAtSkipsGap(t *testing.T) {
	words := make([]string, 33)
	for i := range words {
		words[i] = fmt.Sprintf("w%02d", i)
	}
	e, err := Compile(strings.Join(words, "|"))
	if err != nil {
		t.Fatal(err)
	}
	if e.Strategy() != UseTeddy || e.fatTeddyFallback == nil {
		t.Fatal("expected Fat Teddy with small-haystack fallback")
	}
	if m := e.FindAt([]byte("w00 xxx w01"), 3); m == nil || m.Start() != 8 || m.End() != 11 {
		t.Errorf("FindAt = %v, want [8 11]", m)
	}
}

func TestTeddyAndAhoCorasickAnchors(t *testing.T) {
	large := "(?:" + ahoLiteralAlternation() + ")"
	for _, tc := range []struct {
		pattern string
		teddy   bool
	}{
		{`\b` + large + `\b`, false},
		{"(?m)^" + large, false},
		{"(?m)(?:^foo|bar)", false},
		{"(?m)(?:foo|^bar)", false},
		{"(?m)(^foo|^bar)", true},
		{"(?m)^(?:foo|bar)", true},
	} {
		e, err := Compile(tc.pattern)
		if err != nil {
			t.Fatal(err)
		}
		if e.Strategy() == UseAhoCorasick || (e.Strategy() == UseTeddy) != tc.teddy {
			t.Errorf("%s: unexpected strategy %v", tc.pattern, e.Strategy())
		}
		re := regexp.MustCompile(tc.pattern)
		for _, in := range []string{"xaa0x", "xaa0", "xaa0\naa0", " aa0 ", "xbar", "xfoo", "xfoo\nbar"} {
			want := re.FindStringIndex(in)
			s, f, ok := e.FindIndices([]byte(in))
			if e.IsMatch([]byte(in)) != (want != nil) || ok != (want != nil) || ok && (s != want[0] || f != want[1]) {
				t.Errorf("%s on %q: got %d %d %v, want %v", tc.pattern, in, s, f, ok, want)
			}
		}
	}
}
