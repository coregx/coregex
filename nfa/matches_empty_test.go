package nfa

import (
	"fmt"
	"strings"
	"testing"
)

func TestMatchesEmpty_ParityWithPikeVM(t *testing.T) {
	patterns := []string{
		"",
		"a",
		"a*",
		"a+",
		"a?",
		"(?:|a)*",
		"(a?)",
		"()",
		"(?:)",
		"^",
		"$",
		"^$",
		`\A`,
		`\z`,
		`\A\z`,
		`(?m)^`,
		`(?m)$`,
		`(?m)^$`,
		`\b`,
		`\B`,
		`\b|a`,
		`\B|a`,
		".",
		".*",
		".+",
		"(?s).*",
		"(a|b)*",
		"(a*|b+)",
		"(a+|b*)",
		"a{0,3}",
		"a{1,3}",
		"(?:a*){0,5}",
		"\uFFFD",
		"\uFFFD?",
		// Large NFA (>256 states) exercising heap-backed visited fallback
		strings.Repeat("ab", 150) + "?",
		strings.Repeat("ab", 150) + "+",
	}

	compiler := NewDefaultCompiler()
	for _, pat := range patterns {
		t.Run(pat, func(t *testing.T) {
			n, err := compiler.Compile(pat)
			if err != nil {
				t.Fatalf("Compile(%q) error: %v", pat, err)
			}
			want := NewPikeVM(n).IsMatch(nil)
			got := n.MatchesEmpty()
			if got != want {
				t.Errorf("MatchesEmpty(%q) = %v, PikeVM.IsMatch(nil) = %v", pat, got, want)
			}
		})
	}
}

func TestMatchesEmpty_SyntheticGraphs(t *testing.T) {
	t.Run("nil_and_empty_nfa", func(t *testing.T) {
		var nilNFA *NFA
		if nilNFA.MatchesEmpty() {
			t.Error("nil NFA must not match empty")
		}
		empty := &NFA{}
		if empty.MatchesEmpty() {
			t.Error("empty NFA must not match empty")
		}
	})

	t.Run("epsilon_cycle_without_match", func(t *testing.T) {
		b := NewBuilder()
		s0 := b.AddEpsilon(InvalidState)
		s1 := b.AddSplit(s0, InvalidState)
		_ = b.Patch(s0, s1)
		b.SetStarts(s0, s0)
		n, err := b.Build()
		if err != nil {
			t.Fatalf("Build error: %v", err)
		}
		if n.MatchesEmpty() {
			t.Error("cycle without match state must return false")
		}
		if NewPikeVM(n).IsMatch(nil) != n.MatchesEmpty() {
			t.Error("disagreed with PikeVM")
		}
	})

	t.Run("epsilon_cycle_with_match_exit", func(t *testing.T) {
		b := NewBuilder()
		m := b.AddMatch()
		s0 := b.AddEpsilon(InvalidState)
		s1 := b.AddSplit(s0, m)
		_ = b.Patch(s0, s1)
		b.SetStarts(s0, s0)
		n, err := b.Build()
		if err != nil {
			t.Fatalf("Build error: %v", err)
		}
		if !n.MatchesEmpty() {
			t.Error("cycle with match exit must return true")
		}
		if NewPikeVM(n).IsMatch(nil) != n.MatchesEmpty() {
			t.Error("disagreed with PikeVM")
		}
	})

	t.Run("all_look_variants", func(t *testing.T) {
		looks := []struct {
			look Look
			want bool
		}{
			{LookStartText, true},
			{LookEndText, true},
			{LookStartLine, true},
			{LookEndLine, true},
			{LookWordBoundary, false},
			{LookNoWordBoundary, true},
			{LookInvalidUTF8, false},
		}
		for _, tc := range looks {
			b := NewBuilder()
			m := b.AddMatch()
			l := b.AddLook(tc.look, m)
			b.SetStarts(l, l)
			n, err := b.Build()
			if err != nil {
				t.Fatalf("Build(%v) error: %v", tc.look, err)
			}
			got := n.MatchesEmpty()
			wantVM := NewPikeVM(n).IsMatch(nil)
			if got != tc.want || got != wantVM {
				t.Errorf("look %v: MatchesEmpty=%v want=%v PikeVM=%v", tc.look, got, tc.want, wantVM)
			}
		}
	})

	t.Run("consuming_states_do_not_match_empty", func(t *testing.T) {
		b := NewBuilder()
		m := b.AddMatch()
		r1 := b.AddRuneAny(m)
		r2 := b.AddRuneAnyNotNL(m)
		f := b.AddFail()
		sp := b.AddSplit(r1, r2)
		root := b.AddSplit(sp, f)
		b.SetStarts(root, root)
		n, err := b.Build()
		if err != nil {
			t.Fatalf("Build error: %v", err)
		}
		if n.MatchesEmpty() {
			t.Error("consuming/fail states must not match empty")
		}
	})

	t.Run("out_of_bounds_start_safe", func(t *testing.T) {
		n := &NFA{
			states:        []State{{id: 0, kind: StateMatch}},
			startAnchored: 99,
		}
		if n.MatchesEmpty() {
			t.Error("out-of-bounds startAnchored must return false safely")
		}
	})

	t.Run("fail_state_target_386_safe", func(t *testing.T) {
		// On 32-bit (386), FailState (0xfffffffe) converts to int(-2) and bypasses
		// signed Builder.Validate bounds; construct directly so both 32- and 64-bit test it.
		n := &NFA{
			states:        []State{{id: 0, kind: StateEpsilon, next: FailState}},
			startAnchored: 0,
		}
		if n.MatchesEmpty() {
			t.Error("FailState target must return false safely without panicking")
		}
	})
}

func TestMatchesEmpty_ZeroAllocs(t *testing.T) {
	compiler := NewDefaultCompiler()
	for _, pat := range []string{
		`^(fast|safe)[a-z0-9_-]{3,32}$`,
		`(?:|a)*`,
		`(\w+)@(\w+)\.(\w+)`,
		`(?m)^(?:\d{1,3}\.){3}\d{1,3}$`,
		strings.Repeat("a?", 33),
	} {
		n, err := compiler.Compile(pat)
		if err != nil {
			t.Fatalf("Compile(%q): %v", pat, err)
		}
		if n.States() > 256 {
			continue
		}
		allocs := testing.AllocsPerRun(100, func() {
			_ = n.MatchesEmpty()
		})
		if allocs != 0 {
			t.Errorf("MatchesEmpty(%q) [states=%d] allocs = %v, want 0", pat, n.States(), allocs)
		}
	}

	// Oversized NFA (>256 states) must still return exact result without panic.
	bigPat := fmt.Sprintf("^(?:%s)?$", strings.Repeat("ab", 150))
	bigNFA, err := compiler.Compile(bigPat)
	if err != nil {
		t.Fatalf("Compile big pattern: %v", err)
	}
	if bigNFA.States() <= 256 {
		t.Fatalf("expected >256 states, got %d", bigNFA.States())
	}
	if got, want := bigNFA.MatchesEmpty(), NewPikeVM(bigNFA).IsMatch(nil); got != want {
		t.Errorf("big NFA MatchesEmpty=%v, want=%v", got, want)
	}
}
