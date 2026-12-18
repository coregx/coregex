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
func TestReverseSearchNFAFallbackReversesInput(t *testing.T) {
	config := DefaultConfig().WithDeterminizationLimit(1)
	tests := []struct {
		pattern string
		input   string
		start   int
		end     int
		want    int
	}{
		{"hello", "hello world", 0, 5, 0},
		{"abc", "zzabc", 0, 5, 2},
		{"foo|bar", "xfoo", 0, 4, 1},
		{"a+", "bbbaaab", 0, 6, 3},
		{"é", "bé", 0, 3, 1},
		{`\pL`, "bé", 0, 3, 1},
		{"abc", "zzabd", 0, 5, -1},
	}

	for _, tt := range tests {
		t.Run(tt.pattern+"_"+tt.input, func(t *testing.T) {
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
