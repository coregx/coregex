package meta

import (
	"regexp"
	"strings"
	"testing"

	"github.com/coregx/coregex/nfa"
)

func TestBacktrackerIndicesAt(t *testing.T) {
	for _, tc := range []struct {
		pattern, input string
		oversized      bool
	}{
		{`^(a|ab)`, "ab", false},
		{`a|ab`, "ab", false},
		{`^(.|..)`, "ab", false},
		{`^.*z`, strings.Repeat("a", 4096) + "éz", false},
		{`^(?:a{500}|a{501})`, strings.Repeat("a", 40000), true},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			input := []byte(tc.input)
			cfg := DefaultConfig()
			cfg.EnableDFA = tc.oversized
			e, err := CompileWithConfig(tc.pattern, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if e.strategy == UseNFA {
				// Exercise the optional backtracker for the unanchored alternation.
				e.strategy = UseBoundedBacktracker
			}
			if e.strategy != UseBoundedBacktracker || e.boundedBacktracker == nil {
				t.Fatal("expected bounded backtracker")
			}
			if e.boundedBacktracker.CanHandle(len(input)) == tc.oversized {
				t.Fatal("unexpected backtracker capacity")
			}
			if tc.oversized && (e.dfa == nil || e.reverseDFA == nil) {
				t.Fatal("expected bidirectional DFA fallback")
			}
			std := regexp.MustCompile(tc.pattern)
			for _, longest := range []bool{false, true} {
				e.SetLongest(longest)
				if longest {
					std.Longest()
				}
				want := std.FindIndex(input)
				start, end, ok := e.FindIndicesAt(input, 0)
				if !ok || start != want[0] || end != want[1] {
					t.Errorf("Longest=%v: FindIndicesAt = (%d, %d, %v), want %v", longest, start, end, ok, want)
				}
				state := e.getSearchState()
				start, end, ok = e.findIndicesAtWithState(input, 0, state)
				e.putSearchState(state)
				if !ok || start != want[0] || end != want[1] {
					t.Errorf("Longest=%v: findIndicesAtWithState = (%d, %d, %v), want %v", longest, start, end, ok, want)
				}
			}
		})
	}
}

func TestBacktrackerWindowAssertions(t *testing.T) {
	for _, tc := range []struct{ pattern, tail string }{
		{`^\b[a-z]{20}a+$`, "!"},
		{`^\b[a-z]{20}a+\z`, "!"},
		{`^\b[a-z]{20}a+\b`, "a"},
		{`^\b[a-z]{20}a+!\B`, "!a"},
		{`^\b.+$`, "\n"},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			e, err := Compile(tc.pattern)
			if err != nil {
				t.Fatal(err)
			}
			if e.strategy != UseBoundedBacktracker || e.reverseDFA != nil {
				t.Fatal("expected bounded backtracker with PikeVM fallback")
			}
			// Exercise the capacity boundary without allocating a full visited table.
			e.boundedBacktracker = nfa.NewBoundedBacktrackerSmall(e.nfa)
			bt := e.boundedBacktracker
			if e.asciiBoundedBacktracker != nil {
				e.asciiBoundedBacktracker = nfa.NewBoundedBacktrackerSmall(e.asciiNFA)
				bt = e.asciiBoundedBacktracker
			}
			input := []byte(strings.Repeat("a", bt.MaxInputSize()+1-len(tc.tail)) + tc.tail)
			want := regexp.MustCompile(tc.pattern).FindIndex(input)
			state := e.getSearchState()
			defer e.putSearchState(state)
			start, end, ok := e.findIndicesAtWithState(input, 0, state)
			if ok != (want != nil) || ok && (start != want[0] || end != want[1]) {
				t.Errorf("findIndicesAtWithState = (%d, %d, %v), want %v", start, end, ok, want)
			}
		})
	}
}
