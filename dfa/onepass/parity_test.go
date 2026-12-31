package onepass

import (
	"errors"
	"regexp"
	"slices"
	"testing"

	"github.com/coregx/coregex/nfa"
)

// These patterns must build. Falling back to PikeVM would hide OnePass bugs.
func requireOnePass(t *testing.T, pattern string) *DFA {
	t.Helper()
	d, err := Build(compilePattern(t, pattern))
	if err != nil {
		t.Fatalf("Build(%q): %v", pattern, err)
	}
	return d
}

func TestOnePassParity(t *testing.T) {
	tests := []struct {
		pattern string
		inputs  []string
	}{
		{`^(a)\B`, []string{"a", "ab", "a!"}},
		{`^(a)\bb`, []string{"ab"}},
		{`(\b|ba)`, []string{"", "ba", "!ba"}},
		{`(?ms)b([a-b])^`, []string{"ba", "bb\n"}},
		{`(?ms)$(1{1,2}|(?:ab){1,}?)`, []string{"ab", "11"}},
		{`^(a)$`, []string{"a", "ab", "a\n", ""}},
		{`\Aprefix([a-z]+)\z`, []string{"prefixabc", "prefixabc!"}},
		{`(a)\A`, []string{"a"}},
		{`(a)\zb`, []string{"ab"}},
		{`(?m)^(a)$`, []string{"a", "a\nb", "ab"}},
		{`(?m)(a)$\n^b`, []string{"a\nb", "a\rb"}},
		{`(\A\b[a-z]+\b\z)`, []string{"abc", "abc!", "abc0"}},
		{`(\B)`, []string{"", "é", "!", "a"}},
		{`^(a)`, []string{"ab", "a", "b"}},
		{`^(a)+?`, []string{"aa", "aaa!"}},
		{`^(a){1,}?`, []string{"aa"}},
		{`^(a)*?`, []string{"aa", ""}},
		{`^(a)??`, []string{"a", ""}},
		{`(|.{1,2})`, []string{"a", "abc", "\xff"}},
		{`([a-c]{1,}?)`, []string{"ab"}},
		{`(a||b)`, []string{"a", "b", "c"}},
		{`^(a)+?$`, []string{"aaa", "aaa!"}},
		{`^(a)+?\b`, []string{"aaa!", "aa0"}},
		{`^(a)+`, []string{"aa!", "ab"}},
		{`a*`, []string{"", "aaa!"}},
		{`a*?`, []string{"aa"}},
		{`^(a)(b)(c)(d)(e)(f)(g)(h)(i)(j)(k)(l)(m)(n)(o)+`, []string{"abcdefghijklmnoo!"}},
		{`(a)*`, []string{"aaa!", "b", ""}},
		{`((ab)*)`, []string{"aba", "abax", "abab!", "ax"}},
		{`(a)((b)c)?`, []string{"ab!", "ab", "abc!"}},
		{`(\x{FFFD}+)`, []string{"\xff", "\xff\xfe!", "�\xff", "\xef", "\xef\xbf", "é", "\xffé"}},
		{`(?i)(\x{FFFD}+)`, []string{"\xff", "�\xff!"}},
		{`(\x{FFFD})+`, []string{"\xff�\xfe", "\xef\xff!"}},
		{`(\x{FFFD})+?`, []string{"\xff\xfe", "��"}},
		{`(\x{FFFD})(\x{FFFD})`, []string{"\xff\xfe", "�\xff", "\xff�"}},
		{`((\x{FFFD})a)?`, []string{"\xffb", "é", "\xffa"}},
		{`(.)+`, []string{"a\xc2!", "\xe2\x82", "aé\xf0", "\xed\xa0\x80", "a\n"}},
		{`(a)?(\x{FFFD})?`, []string{"aé", "a\xff", "a\xef", "é"}},
		{`(é)|(\x{FFFD})`, []string{"é", "\xc3", "\xc3x", "�"}},
		{`(\x{FFFD}|)`, []string{"\xff", "é"}},
		{`(\b\x{FFFD})`, []string{"\xff", "�"}},
	}

	for _, tc := range tests {
		t.Run(tc.pattern, func(t *testing.T) {
			d := requireOnePass(t, tc.pattern)
			cache := NewCache(d.NumCaptures())
			std := regexp.MustCompile(`\A(?:` + tc.pattern + `)`)
			for _, input := range tc.inputs {
				want := std.FindStringSubmatchIndex(input)
				got := d.Search([]byte(input), cache)
				if !slices.Equal(got, want) {
					t.Errorf("Search(%q) = %v, want %v", input, got, want)
				}
				if ok := d.IsMatch([]byte(input)); ok != (want != nil) {
					t.Errorf("IsMatch(%q) = %v, want %v", input, ok, want != nil)
				}
			}
		})
	}
}

func TestOnePassSearchAtContext(t *testing.T) {
	tests := []struct {
		pattern, input string
		at             int
		want           []int
	}{
		{`^(a)`, "xa", 1, nil},
		{`\A(a)`, "xa", 1, nil},
		{`(?m)^(a)$`, "x\na\n", 2, []int{2, 3, 2, 3}},
		{`(?m)^(a)$`, "xa", 1, nil},
		{`\b(a)`, "xa", 1, nil},
		{`\B(a)`, "xa", 1, []int{1, 2, 1, 2}},
		{`\b(a)`, "éa", 2, []int{2, 3, 2, 3}},
		{`(\b)\z`, "xa", 2, []int{2, 2, 2, 2}},
		{`(a)*?`, "xaa", 1, []int{1, 1, -1, -1}},
		{`(a)+`, "xaa!", 1, []int{1, 3, 2, 3}},
		{`(\B)`, "é", 1, nil},
		{`(\B)`, "!\x80", 1, []int{1, 1, 1, 1}},
		{`(\x{FFFD}+)`, "é", 1, nil},
		{`(\x{FFFD}+)`, "é\xff!", 2, []int{2, 3, 2, 3}},
	}
	for _, tc := range tests {
		d := requireOnePass(t, tc.pattern)
		got := d.SearchAt([]byte(tc.input), tc.at, NewCache(d.NumCaptures()))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q.SearchAt(%q, %d) = %v, want %v", tc.pattern, tc.input, tc.at, got, tc.want)
		}
	}
}

func TestOnePassSearchAllocs(t *testing.T) {
	d := requireOnePass(t, `^((.)x)*`)
	cache := NewCache(d.NumCaptures())
	input := []byte("ax\xffxé!")
	allocs := testing.AllocsPerRun(1000, func() {
		if got := d.Search(input, cache); !slices.Equal(got, []int{0, 4, 2, 4, 2, 3}) {
			t.Fatalf("wrong captures after failed continuation: %v", got)
		}
	})
	if allocs != 0 {
		t.Errorf("Search allocated %v times per call", allocs)
	}
}

// Even when byte paths converge, their capture slots and assertions must
// never be merged. Unknown assertions must not be treated as epsilon.
func TestOnePassRejectsAmbiguousEffects(t *testing.T) {
	for _, kind := range []string{"captures", "assertions", "unknown look", "invalid UTF-8 shape"} {
		t.Run(kind, func(t *testing.T) {
			b := nfa.NewBuilder()
			match := b.AddMatch()
			a := b.AddByteRange('a', 'a', match)
			other := b.AddByteRange('a', 'a', match)
			var start nfa.StateID
			switch kind {
			case "captures":
				start = b.AddSplit(a, b.AddCapture(1, true, other))
			case "assertions":
				start = b.AddSplit(a, b.AddLook(nfa.LookStartText, other))
			case "unknown look":
				start = b.AddLook(nfa.Look(255), a)
			case "invalid UTF-8 shape":
				start = b.AddLook(nfa.LookInvalidUTF8, a)
			}
			b.SetStart(start)
			n, err := b.Build(nfa.WithCaptureCount(2))
			if err != nil {
				t.Fatal(err)
			}
			if d, err := Build(n); d != nil || !errors.Is(err, ErrNotOnePass) {
				t.Fatalf("Build() = (%v, %v), want (nil, ErrNotOnePass)", d, err)
			}
		})
	}
}
