package lazy

import (
	"regexp"
	"testing"
)

// Exercise the same transitions with different lookahead bytes, in both
// directions, so incorrect byte classes cannot hide behind a cold cache.
func TestWordBoundaryMatchPriority(t *testing.T) {
	tests := []struct {
		pattern string
		inputs  []string
	}{
		{`\b\w+`, []string{"hello world", " hello", "éfoo bar"}},
		{`\b\w+?`, []string{"hello world", " hello"}},
		{`\b\d+`, []string{"12345", "x1234 567"}},
		{`\bfoo\d+`, []string{"foo12345", "xfoo123 foo456"}},
		{`foo\b\s+\w+`, []string{"foo barbaz", "foo\tbar baz"}},
		{`\d+\b\s+\d+`, []string{"12 345", "a12 345 678"}},
		{`(?s)[0-9]+\b[^a]{0,2}\d?`, []string{"12 34", "12a"}},
		{`foo\b`, []string{"foo bar", "foobar", "foo_", "foo", "fooé"}},
		{`foo\B`, []string{"foobar", "foo bar", "foo_", "foo", "fooé"}},
		{`\bfoo\b`, []string{"bar foo baz", "barfoo", "foo foo"}},
		{`a\b|ab`, []string{"a ", "ab", "aba ab"}},
		{`a\B|ab`, []string{"ab", "a "}},
		{`ab|a\B`, []string{"ab", "ac"}},
		{`\w+\B`, []string{"abcd ef", "a b", "abc"}},
		{`\w+?\B`, []string{"abcd ef", "a b", "abc"}},
		{`\b(?:foo|foobar)`, []string{"foobar", " bar foobar"}},
		{`\b(?:foobar|foo)`, []string{"foobar", "foo "}},
		{`\b\w+\b|\b`, []string{"abc def", " abc", ""}},
		{`\b`, []string{"", "a", "  abc", "!"}},
		{`\B`, []string{"", "a", "ab", "!"}},
		{`(?m)foo$\b`, []string{"foo\n", "foo!", "foo"}},
		{`(?m)\b^foo`, []string{"foo", " foo", "\nfoo"}},
	}
	for _, tc := range tests {
		t.Run(tc.pattern, func(t *testing.T) {
			d, err := CompilePattern(tc.pattern)
			if err != nil {
				t.Fatal(err)
			}
			cache := d.NewCache()
			std := regexp.MustCompile(tc.pattern)
			for _, input := range tc.inputs {
				checkBoundarySearch(t, d, cache, []byte(input), std.FindStringIndex(input))
			}
		})
	}
}

func checkBoundarySearch(t *testing.T, d *DFA, cache *DFACache, input []byte, match []int) {
	t.Helper()
	start, end := 0, -1
	if match != nil {
		start, end = match[0], match[1]
	}
	if got := d.Find(cache, input); got != end {
		t.Errorf("Find(%q) = %d, want %d", input, got, end)
	}
	if got := d.IsMatch(cache, input); got != (match != nil) {
		t.Errorf("IsMatch(%q) = %v, want %v", input, got, match != nil)
	}
	if got := d.FindAt(cache, input, start); got != end {
		t.Errorf("FindAt(%q, %d) = %d, want %d", input, start, got, end)
	}
	if got := d.SearchAt(cache, input, start); got != end {
		t.Errorf("SearchAt(%q, %d) = %d, want %d", input, start, got, end)
	}
	if got := d.IsMatchAt(cache, input, start); got != (match != nil) {
		t.Errorf("IsMatchAt(%q, %d) = %v, want %v", input, start, got, match != nil)
	}
	if got := d.SearchAtAnchored(cache, input, start); got != end {
		t.Errorf("SearchAtAnchored(%q, %d) = %d, want %d", input, start, got, end)
	}
	if got := d.searchEarliestMatchAnchored(cache, input, start); got != (match != nil) {
		t.Errorf("searchEarliestMatchAnchored(%q, %d) = %v, want %v", input, start, got, match != nil)
	}
}

func TestWordBoundaryAtOffset(t *testing.T) {
	for _, tc := range []struct {
		pattern, input string
		at, want       int
	}{
		{`\b`, "x", 1, 1},
		{`\B`, "x", 1, -1},
		{`\b`, "!", 1, -1},
		{`\B`, "!", 1, 1},
		{`\bfoo`, "xfoo", 1, -1},
		{`\Bfoo`, "xfoo", 1, 4},
	} {
		d, err := CompilePattern(tc.pattern)
		if err != nil {
			t.Fatal(err)
		}
		c, h := d.NewCache(), []byte(tc.input)
		if got := d.FindAt(c, h, tc.at); got != tc.want {
			t.Errorf("%q FindAt(%q, %d) = %d, want %d", tc.pattern, h, tc.at, got, tc.want)
		}
		if got := d.IsMatchAt(c, h, tc.at); got != (tc.want >= 0) {
			t.Errorf("%q IsMatchAt(%q, %d) = %v", tc.pattern, h, tc.at, got)
		}
		if got := d.SearchAtAnchored(c, h, tc.at); got != tc.want {
			t.Errorf("%q SearchAtAnchored(%q, %d) = %d, want %d", tc.pattern, h, tc.at, got, tc.want)
		}
	}
}

func TestPrefilterBoundaryGreedy(t *testing.T) {
	for _, pattern := range []string{`foo\b\s+\w+`, `foo\b\s+\w+?`, `foo\B\w+`, `foo\b`} {
		d, c := buildDFAWithPrefilter(t, pattern, "foo")
		std := regexp.MustCompile(pattern)
		for _, input := range []string{"foo barbaz", "foobar", "foobar foo barbaz", "foo"} {
			checkBoundarySearch(t, d, c, []byte(input), std.FindStringIndex(input))
		}
	}
}

func TestPrefilterFallbackRespectsStartAt(t *testing.T) {
	d, c := buildDFAWithPrefilter(t, `foo.`, "foo")
	std := regexp.MustCompile(`foo.`)
	for _, input := range []string{"fooAfoo\xff", "fooAfoo\xff", "fooAfoo\xc3", "fooAfoo"} {
		// The first invalid byte triggers determinization failure. The
		// second search takes the cached QuitState. A partial rune quits at EOI.
		want := -1
		if m := std.FindStringIndex(input[4:]); m != nil {
			want = 4 + m[1]
		}
		if got := d.FindAt(c, []byte(input), 4); got != want {
			t.Errorf("FindAt(%q, 4) = %d, want %d", input, got, want)
		}
	}
	if c.pikevm == nil {
		t.Fatal("expected invalid UTF-8 to trigger fallback")
	}
}

func TestCacheClearPreservesSearchWindow(t *testing.T) {
	const pattern = "abcdefghij"
	cfg := DefaultConfig().WithMaxStates(4)
	d, err := CompilePatternWithConfig(pattern, cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := []byte("xx" + pattern)
	for _, tc := range []struct {
		name string
		run  func(*DFACache) int
	}{
		{"anchored", func(c *DFACache) int { return d.SearchAtAnchored(c, h, 2) }},
		{"anchored boolean", func(c *DFACache) int {
			if d.searchEarliestMatchAnchored(c, h, 2) {
				return len(h)
			}
			return -1
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := d.NewCache()
			if got := tc.run(c); got != len(h) || c.ClearCount() == 0 {
				t.Errorf("got end %d with %d clears, want %d after cache clear", got, c.ClearCount(), len(h))
			}
		})
	}
	// A failed anchored attempt must never pick up a later match.
	noClear, err := CompilePatternWithConfig(pattern, cfg.WithMaxCacheClears(0))
	if err != nil {
		t.Fatal(err)
	}
	if got := noClear.SearchAtAnchored(noClear.NewCache(), []byte("abcde-"+pattern), 0); got != -1 {
		t.Errorf("unanchored fallback returned %d, want -1", got)
	}

	d.prefilter = buildMemchrPrefilter('a')
	c := d.NewCache()
	if got := d.FindAt(c, []byte(pattern+" "+pattern), len(pattern)); got != 2*len(pattern)+1 || c.ClearCount() == 0 {
		t.Errorf("prefilter got end %d with %d clears, want second match after clear", got, c.ClearCount())
	}
}

func TestReverseCacheClearPreservesEnd(t *testing.T) {
	const pattern = "abcdefghij"
	cfg := DefaultConfig().WithMaxStates(4)
	cfg.BreakAtMatch = false
	d, _ := compileReverseDFAWithConfig(t, pattern, cfg)
	h := []byte("xx" + pattern + "zz")
	end := len(h) - 2
	c := d.NewCache()
	if got := d.SearchReverse(c, h, 2, end); got != 2 || c.ClearCount() == 0 {
		t.Errorf("SearchReverse = %d with %d clears, want 2 after clear", got, c.ClearCount())
	}
	if got := d.SearchReverseLimited(d.NewCache(), h, 2, end, 2); got != 2 {
		t.Errorf("SearchReverseLimited = %d, want 2", got)
	}
	if !d.IsMatchReverse(d.NewCache(), h, 2, end) {
		t.Error("IsMatchReverse missed match after cache clear")
	}
}

// Word boundaries depend on bytes outside [start,end), even when the
// reverse search is anchored at end and consumes the entire window.
func TestReverseWordBoundaryWindow(t *testing.T) {
	for _, tc := range []struct {
		pattern, input   string
		start, end, want int
	}{
		{`\bfoo\b`, " foo ", 1, 4, 1},
		{`\bfoo\b`, "xfoo ", 1, 4, -1},
		{`\bfoo\b`, " foox", 1, 4, -1},
		{`\Bfoo\B`, "xfoox", 1, 4, 1},
		{`\Bfoo\B`, " foo ", 1, 4, -1},
		{`\b\w+`, "hello world", 0, 5, 0},
		{`\b\w+`, "hello world", 1, 5, -1},
		{`\w+\B`, "hello", 0, 4, 0},
		{`\d+\b\s+\d+`, "12 345", 0, 6, 0},
	} {
		for _, cfg := range []Config{DefaultConfig(), DefaultConfig().WithCacheCapacity(1)} {
			cfg.BreakAtMatch = false
			d, c := compileReverseDFAWithConfig(t, tc.pattern, cfg)
			h := []byte(tc.input)
			if got := d.SearchReverse(c, h, tc.start, tc.end); got != tc.want {
				t.Errorf("%q SearchReverse(%q, %d, %d) = %d, want %d (capacity %d)", tc.pattern, h, tc.start, tc.end, got, tc.want, cfg.CacheCapacityBytes)
			}
			if got := d.SearchReverseLimited(c, h, tc.start, tc.end, tc.start); got != tc.want {
				t.Errorf("%q SearchReverseLimited(%q, %d, %d) = %d, want %d", tc.pattern, h, tc.start, tc.end, got, tc.want)
			}
			if got := d.IsMatchReverse(c, h, tc.start, tc.end); got != (tc.want >= 0) {
				t.Errorf("%q IsMatchReverse(%q, %d, %d) = %v", tc.pattern, h, tc.start, tc.end, got)
			}
		}
	}
}

func TestSearchFirstAtBoundary(t *testing.T) {
	d, err := CompilePattern(`foo\b`)
	if err != nil {
		t.Fatal(err)
	}
	c := d.NewCache()
	for _, input := range []string{"foo bar", "foobar", "foo foo", "foo"} {
		h := []byte(input)
		if got, want := d.SearchFirstAt(c, h, 0), d.Find(c, h); got != want {
			t.Errorf("SearchFirstAt(%q) = %d, want %d", input, got, want)
		}
	}
}

func BenchmarkLazyDFAWordBoundary(b *testing.B) {
	d, err := CompilePattern(`\b\w+\b`)
	if err != nil {
		b.Fatal(err)
	}
	c, h := d.NewCache(), []byte("hello world")
	if got := d.Find(c, h); got != 5 {
		b.Fatalf("Find = %d, want 5", got)
	}
	b.ReportAllocs()
	for b.Loop() {
		d.Find(c, h)
	}
}
