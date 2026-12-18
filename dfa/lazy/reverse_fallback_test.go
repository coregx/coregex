package lazy

import (
	"testing"

	"github.com/coregx/coregex/nfa"
)

func compileReverseDFAWithConfig(t *testing.T, pattern string, config Config) (*DFA, *DFACache) {
	t.Helper()
	compiler := nfa.NewDefaultCompiler()
	fwdNFA, err := compiler.Compile(pattern)
	if err != nil {
		t.Fatalf("NFA compile %q error: %v", pattern, err)
	}
	revNFA := nfa.ReverseAnchored(fwdNFA)
	dfa, err := CompileWithConfig(revNFA, config)
	if err != nil {
		t.Fatalf("Reverse DFA compile %q error: %v", pattern, err)
	}
	cache := dfa.NewCache()
	return dfa, cache
}

// TestReverseSearchNFAFallbackReversesInput forces determinization to fail
// (tiny limit) so the reverse search paths take the NFA fallback. The reverse
// NFA expects the haystack bytes backward, so the fallback must reverse them;
// running the reverse NFA over the forward haystack gives false negatives.
//
// `ab|cb` accepts both reversed branches on the first byte, producing two
// successors and forcing the fallback; `\pL` has a branching UTF-8 automaton.
func TestReverseSearchNFAFallbackReversesInput(t *testing.T) {
	config := DefaultConfig().WithDeterminizationLimit(1)
	tests := []struct {
		name    string
		pattern string
		input   string
		start   int
		end     int
		want    int
	}{
		{"directional_branch", `ab|cb`, "ab", 0, 2, 0},
		{"directional_branch_window", `ab|cb`, "xxab", 2, 4, 2},
		{"directional_branch_second_alt", `ab|cb`, "xxcb", 0, 4, 2},
		{"directional_branch_not_at_haystack_end", `ab|cb`, "abzz", 0, 2, 0},
		{"directional_branch_no_match", `ab|cb`, "xxcd", 0, 4, -1},
		{"unicode_class", `\pL`, "bé", 0, 3, 1},
		{"unicode_class_window", `\pL`, "xxé", 2, 4, 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dfa, cache := compileReverseDFAWithConfig(t, tt.pattern, config)
			input := []byte(tt.input)

			if got := dfa.SearchReverse(cache, input, tt.start, tt.end); got != tt.want {
				t.Errorf("SearchReverse(%q, %d, %d) = %d, want %d", tt.input, tt.start, tt.end, got, tt.want)
			}
			if got := dfa.SearchReverseLimited(cache, input, tt.start, tt.end, tt.start); got != tt.want {
				t.Errorf("SearchReverseLimited(%q, %d, %d, %d) = %d, want %d", tt.input, tt.start, tt.end, tt.start, got, tt.want)
			}
			if got := dfa.IsMatchReverse(cache, input, tt.start, tt.end); got != (tt.want >= 0) {
				t.Errorf("IsMatchReverse(%q, %d, %d) = %v, want %v", tt.input, tt.start, tt.end, got, tt.want >= 0)
			}
		})
	}
}

// TestSearchReverseLimitedFallbackRespectsMinStart checks that an NFA fallback
// which would cross the anti-quadratic guard returns SearchReverseLimitedQuadratic
// instead of scanning the full [start,end) window again.
func TestSearchReverseLimitedFallbackRespectsMinStart(t *testing.T) {
	config := DefaultConfig().WithDeterminizationLimit(1)
	input := []byte("ab")

	dfa, cache := compileReverseDFAWithConfig(t, `ab|cb`, config)
	if got := dfa.SearchReverseLimited(cache, input, 0, len(input), 0); got != 0 {
		t.Fatalf("SearchReverseLimited(minStart=0) = %d, want 0", got)
	}

	dfa2, cache2 := compileReverseDFAWithConfig(t, `ab|cb`, config)
	if got := dfa2.SearchReverseLimited(cache2, input, 0, len(input), 1); got != SearchReverseLimitedQuadratic {
		t.Fatalf("SearchReverseLimited(minStart=1) = %d, want SearchReverseLimitedQuadratic (%d)",
			got, SearchReverseLimitedQuadratic)
	}
}
