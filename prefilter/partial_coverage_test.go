package prefilter

import (
	"regexp/syntax"
	"testing"

	"github.com/coregx/coregex/literal"
)

func TestPartialCoverageRejectedByPrefilter(t *testing.T) {
	cfg := literal.DefaultConfig()
	cfg.MaxLiterals = 2
	ext := literal.New(cfg)

	rePartial, err := syntax.Parse(`[abc]de`, syntax.Perl)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	partialPref := ext.ExtractPrefixes(rePartial)
	if !partialPref.IsPartialCoverage() {
		t.Fatal("expected partial-coverage prefix sequence")
	}

	if pf := NewBuilder(partialPref, nil).Build(); pf != nil {
		t.Errorf("NewBuilder(partialPref, nil).Build() = %T, want nil", pf)
	}
	if WouldBeFast(partialPref) {
		t.Error("WouldBeFast(partialPref) = true, want false")
	}

	// Partial suffixes alone must also return nil.
	reSufPartial, err := syntax.Parse(`.*(foo|bar|baz)`, syntax.Perl)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	partialSuf := ext.ExtractSuffixes(reSufPartial)
	if !partialSuf.IsPartialCoverage() {
		t.Fatal("expected partial-coverage suffix sequence")
	}
	if pf := NewBuilder(nil, partialSuf).Build(); pf != nil {
		t.Errorf("NewBuilder(nil, partialSuf).Build() = %T, want nil", pf)
	}

	// Partial prefixes must NOT fall back to suffixes (would break forward prefix alignment).
	completeSuf := literal.NewSeq(literal.NewLiteral([]byte("xyz"), false))
	if pf := NewBuilder(partialPref, completeSuf).Build(); pf != nil {
		t.Errorf("NewBuilder(partialPref, completeSuf).Build() = %T, want nil", pf)
	}
}
