package literal

import (
	"regexp/syntax"
	"strings"
	"testing"
)

func TestTruncationMarksIncomplete(t *testing.T) {
	t.Run("prefix OpLiteral truncation sets Complete=false", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiteralLen = 4
		ext := New(cfg)

		re, err := syntax.Parse("abcdefgh", syntax.Perl)
		if err != nil {
			t.Fatalf("Parse failed: %v", err)
		}
		seq := ext.ExtractPrefixes(re)
		if seq.Len() != 1 {
			t.Fatalf("Len() = %d, want 1", seq.Len())
		}
		if got := string(seq.Get(0).Bytes); got != "abcd" {
			t.Errorf("Bytes = %q, want %q", got, "abcd")
		}
		if seq.Get(0).Complete {
			t.Error("truncated prefix literal must have Complete=false")
		}
		if seq.AllComplete() {
			t.Error("AllComplete() must be false after MaxLiteralLen truncation")
		}
	})

	t.Run("suffix OpLiteral truncation sets Complete=false", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiteralLen = 4
		ext := New(cfg)

		re, err := syntax.Parse("abcdefgh", syntax.Perl)
		if err != nil {
			t.Fatalf("Parse failed: %v", err)
		}
		seq := ext.ExtractSuffixes(re)
		if seq.Len() != 1 {
			t.Fatalf("Len() = %d, want 1", seq.Len())
		}
		if got := string(seq.Get(0).Bytes); got != "efgh" {
			t.Errorf("Bytes = %q, want %q", got, "efgh")
		}
		if seq.Get(0).Complete {
			t.Error("truncated suffix literal must have Complete=false")
		}
	})

	t.Run("suffix OpConcat prepend truncation sets Complete=false", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiteralLen = 5
		ext := New(cfg)

		re, err := syntax.Parse(`abcdef(gh|ij)`, syntax.Perl)
		if err != nil {
			t.Fatalf("Parse failed: %v", err)
		}
		seq := ext.ExtractSuffixes(re)
		if seq.Len() != 2 {
			t.Fatalf("Len() = %d, want 2", seq.Len())
		}
		for i := 0; i < seq.Len(); i++ {
			lit := seq.Get(i)
			if len(lit.Bytes) != 5 {
				t.Errorf("lit[%d] len = %d, want 5 (%q)", i, len(lit.Bytes), lit.Bytes)
			}
			if lit.Complete {
				t.Errorf("lit[%d] %q must have Complete=false after suffix truncation", i, lit.Bytes)
			}
		}
	})

	t.Run("case-fold prefix and suffix truncation set Complete=false", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiteralLen = 4
		ext := New(cfg)

		// 1 letter + 6 digits -> only 2 case variants, exceeds MaxLiteralLen=4
		re, err := syntax.Parse(`(?i)a123456`, syntax.Perl)
		if err != nil {
			t.Fatalf("Parse failed: %v", err)
		}

		pref := ext.ExtractPrefixes(re)
		if pref.Len() != 2 {
			t.Fatalf("prefix Len() = %d, want 2", pref.Len())
		}
		for i := 0; i < pref.Len(); i++ {
			if pref.Get(i).Complete {
				t.Errorf("prefix lit[%d] %q must have Complete=false", i, pref.Get(i).Bytes)
			}
		}

		reSuf, err := syntax.Parse(`(?i)123456a`, syntax.Perl)
		if err != nil {
			t.Fatalf("Parse failed: %v", err)
		}
		suf := ext.ExtractSuffixes(reSuf)
		if suf.Len() != 2 {
			t.Fatalf("suffix Len() = %d, want 2", suf.Len())
		}
		for i := 0; i < suf.Len(); i++ {
			got := string(suf.Get(i).Bytes)
			if got != "456A" && got != "456a" {
				t.Errorf("suffix lit[%d] = %q, want 456A or 456a", i, got)
			}
			if suf.Get(i).Complete {
				t.Errorf("suffix lit[%d] %q must have Complete=false", i, got)
			}
		}
	})

	t.Run("expandCharClass multi-byte rune truncation sets Complete=false", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiteralLen = 1
		ext := New(cfg)

		// 'é' is 2 bytes in UTF-8: [0xC3, 0xA9]
		re, err := syntax.Parse(`[éü]`, syntax.Perl)
		if err != nil {
			t.Fatalf("Parse failed: %v", err)
		}

		pref := ext.ExtractPrefixes(re)
		if pref.Len() != 2 {
			t.Fatalf("prefix Len() = %d, want 2", pref.Len())
		}
		for i := 0; i < pref.Len(); i++ {
			if pref.Get(i).Complete {
				t.Errorf("truncated char class prefix %x must have Complete=false", pref.Get(i).Bytes)
			}
		}

		suf := ext.ExtractSuffixes(re)
		if suf.Len() != 2 {
			t.Fatalf("suffix Len() = %d, want 2", suf.Len())
		}
		// 'é' ends in 0xA9, 'ü' ends in 0xBC (not lead byte 0xC3)
		if suf.Get(0).Bytes[0] != 0xA9 || suf.Get(1).Bytes[0] != 0xBC {
			t.Errorf("suffix bytes = [%x, %x], want [a9, bc]", suf.Get(0).Bytes, suf.Get(1).Bytes)
		}
		if suf.Get(0).Complete || suf.Get(1).Complete {
			t.Error("truncated char class suffix must have Complete=false")
		}
	})
}

func TestPartialCoveragePropagation(t *testing.T) {
	t.Run("Clone preserves partialCoverage", func(t *testing.T) {
		seq := NewSeq(NewLiteral([]byte("foo"), false))
		seq.partialCoverage = true
		cloned := seq.Clone()
		if !cloned.IsPartialCoverage() {
			t.Error("Clone() lost partialCoverage=true")
		}
	})

	t.Run("CrossForward propagates other.partialCoverage", func(t *testing.T) {
		left := NewSeq(NewLiteral([]byte("pre"), true))
		right := NewSeq(NewLiteral([]byte("a"), true))
		right.partialCoverage = true

		left.CrossForward(right)
		if !left.IsPartialCoverage() {
			t.Error("CrossForward() did not propagate partialCoverage from other")
		}
	})

	t.Run("CrossForward ignores other.partialCoverage when left has no exact literals", func(t *testing.T) {
		left := NewSeq(NewLiteral([]byte("pre"), false))
		right := NewSeq(NewLiteral([]byte("a"), true))
		right.partialCoverage = true

		left.CrossForward(right)
		if left.IsPartialCoverage() {
			t.Error("CrossForward() should not set partialCoverage when left was not extended")
		}
	})

	t.Run("expandCharClass exact fit vs overflow", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiterals = 2
		ext := New(cfg)

		reExact, _ := syntax.Parse(`[ab]`, syntax.Perl)
		if seq := ext.ExtractPrefixes(reExact); seq.IsPartialCoverage() {
			t.Error("[ab] with MaxLiterals=2 should NOT be partialCoverage")
		}

		reOver, _ := syntax.Parse(`[abc]`, syntax.Perl)
		if seq := ext.ExtractPrefixes(reOver); !seq.IsPartialCoverage() {
			t.Error("[abc] with MaxLiterals=2 MUST be partialCoverage")
		}

		reConcat, _ := syntax.Parse(`[abc]de`, syntax.Perl)
		if seq := ext.ExtractPrefixes(reConcat); !seq.IsPartialCoverage() {
			t.Error("[abc]de with MaxLiterals=2 MUST propagate partialCoverage through CrossForward")
		}
	})

	t.Run("extractPrefixesAlternate truncating at MaxLiterals sets partialCoverage", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiterals = 3
		ext := New(cfg)

		re, _ := syntax.Parse(`aaa1|bbb2|ccc3|ddd4|eee5`, syntax.Perl)
		seq := ext.ExtractPrefixes(re)
		if !seq.IsPartialCoverage() {
			t.Error("5 distinct 3-byte prefixes with MaxLiterals=3 MUST set partialCoverage")
		}
	})

	t.Run("extractPrefixesAlternate processes all branches on crossLimit overflow", func(t *testing.T) {
		ext := New(DefaultConfig())
		re, _ := syntax.Parse(`(?i)bot|crawler|scanner|spider|indexing|crawl|robot|spider`, syntax.Perl)
		seq := ext.ExtractPrefixes(re)
		if seq.IsPartialCoverage() {
			t.Error("bots pattern fits in 52 3-byte prefixes <= 64 and must have full branch coverage")
		}
		foundInd := false
		for i := 0; i < seq.Len(); i++ {
			if string(seq.Get(i).Bytes) == "ind" {
				foundInd = true
				break
			}
		}
		if !foundInd {
			t.Error("bots pattern prefixes missing 'ind' from indexing branch")
		}
	})

	t.Run("handleCrossProductOverflow sets partialCoverage", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiterals = 4
		ext := New(cfg)

		re, _ := syntax.Parse(`[0-9]test`, syntax.Perl)
		seq := ext.ExtractPrefixes(re)
		if !seq.IsPartialCoverage() {
			t.Error("[0-9]test truncated to MaxLiterals=4 MUST set partialCoverage")
		}
	})

	t.Run("extractSuffixes OpAlternate exact fit vs overflow", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiterals = 2
		ext := New(cfg)

		reExact, _ := syntax.Parse(`.*(foo|bar)`, syntax.Perl)
		if seq := ext.ExtractSuffixes(reExact); seq.IsPartialCoverage() {
			t.Error(".*(foo|bar) with MaxLiterals=2 should NOT be partialCoverage")
		}

		reOver, _ := syntax.Parse(`.*(foo|bar|baz)`, syntax.Perl)
		if seq := ext.ExtractSuffixes(reOver); !seq.IsPartialCoverage() {
			t.Error(".*(foo|bar|baz) with MaxLiterals=2 MUST be partialCoverage")
		}
	})

	t.Run("extractInner OpAlternate exact fit vs overflow", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiterals = 2
		ext := New(cfg)

		reExact, _ := syntax.Parse(`.*(foo|bar).*`, syntax.Perl)
		infoExact := ext.ExtractInnerForReverseSearch(reExact)
		if infoExact == nil || infoExact.Literals.IsPartialCoverage() {
			t.Error(".*(foo|bar).* with MaxLiterals=2 should NOT be partialCoverage")
		}

		reOver, _ := syntax.Parse(`.*(foo|bar|qux).*`, syntax.Perl)
		infoOver := ext.ExtractInnerForReverseSearch(reOver)
		if infoOver == nil || !infoOver.Literals.IsPartialCoverage() {
			t.Error(".*(foo|bar|qux).* with MaxLiterals=2 MUST be partialCoverage")
		}
	})
}

func TestExtractSuffixesSoundness(t *testing.T) {
	ext := New(DefaultConfig())

	t.Run("incomplete suffix is not prepended with preceding literal", func(t *testing.T) {
		re, _ := syntax.Parse(`foo(.*bar)`, syntax.Perl)
		suf := ext.ExtractSuffixes(re)
		if suf.Len() != 1 || string(suf.Get(0).Bytes) != "bar" || suf.Get(0).Complete {
			t.Errorf("ExtractSuffixes(`foo(.*bar)`) = %v, want single incomplete 'bar'", suf.literals)
		}
	})

	t.Run("FoldCase preceding literal is not prepended raw in suffix concat", func(t *testing.T) {
		re, _ := syntax.Parse(`.*(?i:foo)(bar|baz)`, syntax.Perl)
		suf := ext.ExtractSuffixes(re)
		if suf.Len() != 2 {
			t.Fatalf("Len() = %d, want 2", suf.Len())
		}
		got0, got1 := string(suf.Get(0).Bytes), string(suf.Get(1).Bytes)
		if got0 != "bar" || got1 != "baz" {
			t.Errorf("got suffixes [%q, %q], want [bar, baz]", got0, got1)
		}
		if suf.Get(0).Complete || suf.Get(1).Complete {
			t.Error("suffixes after FoldCase literal must be incomplete")
		}
	})

	t.Run("FoldCase suffix overflow trims from end, not start", func(t *testing.T) {
		re, _ := syntax.Parse(`.*(?i:abcdefgh)`, syntax.Perl)
		suf := ext.ExtractSuffixes(re)
		if suf.Len() != 64 {
			t.Fatalf("Len() = %d, want 64 (2^6)", suf.Len())
		}
		for i := 0; i < suf.Len(); i++ {
			lit := suf.Get(i)
			if strings.ToLower(string(lit.Bytes)) != "cdefgh" {
				t.Fatalf("lit[%d] = %q, want case-variant of 'cdefgh'", i, lit.Bytes)
			}
			if lit.Complete {
				t.Errorf("trimmed case-fold suffix lit[%d] must have Complete=false", i)
			}
		}
	})
}
