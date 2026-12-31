package onepass

import (
	"errors"
	"reflect"
	"regexp"
	"regexp/syntax"
	"testing"

	"github.com/coregx/coregex/nfa"
)

func compileAnchoredNFA(t *testing.T, pattern string) *nfa.NFA {
	t.Helper()
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		t.Fatalf("syntax.Parse(%q): %v", pattern, err)
	}
	c := nfa.NewCompiler(nfa.CompilerConfig{UTF8: true, Anchored: true})
	compiled, err := c.CompileRegexp(re)
	if err != nil {
		t.Fatalf("CompileRegexp(%q): %v", pattern, err)
	}
	return compiled
}

func TestOnePass_SearchPrefix(t *testing.T) {
	tests := []struct {
		name           string
		pattern        string
		input          string
		wantPrefixSafe bool
		wantDefinitive bool
		wantMatch      bool
	}{
		{
			name:           "anchored_disjoint_alt_digits_with_trailer",
			pattern:        `^(\d+|[a-f]{8}-[a-f]{4}|[g-z]+)`,
			input:          "1234567890 trailing text",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      true,
		},
		{
			name:           "anchored_disjoint_alt_nomatch_definitive",
			pattern:        `^(\d+|[a-f]{8}-[a-f]{4}|[g-z]+)`,
			input:          "ZZZZZ not matching",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      false,
		},
		{
			name:           "alt_prefix_match_a",
			pattern:        `^(a|bc)`,
			input:          "a trailing",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      true,
		},
		{
			name:           "alt_prefix_match_bc",
			pattern:        `^(a|bc)`,
			input:          "bcdef",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      true,
		},
		{
			name:           "alt_prefix_nomatch",
			pattern:        `^(a|bc)`,
			input:          "xyz",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      false,
		},
		{
			name:           "optional_multibyte_full_match",
			pattern:        `^(a)(bc)?`,
			input:          "abc",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      true,
		},
		{
			name:           "optional_multibyte_short_match",
			pattern:        `^(a)(bc)?`,
			input:          "aX",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      true,
		},
		{
			name:           "optional_multibyte_partial_fail_inconclusive",
			pattern:        `^(a)(bc)?`,
			input:          "abX",
			wantPrefixSafe: true,
			wantDefinitive: false,
			wantMatch:      false,
		},
		{
			name:           "optional_multibyte_nomatch_definitive",
			pattern:        `^(a)(bc)?`,
			input:          "X",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      false,
		},
		{
			name:           "greedy_alt_empty_second_prefix_safe",
			pattern:        `^(x(?:y|))`,
			input:          "xy",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      true,
		},
		{
			name:           "greedy_alt_empty_second_fallback_empty",
			pattern:        `^(x(?:y|))`,
			input:          "xz",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      true,
		},
		{
			name:           "empty_first_alt_not_prefix_safe",
			pattern:        `^(x(?:|y))`,
			input:          "xy",
			wantPrefixSafe: false,
		},
		{
			name:           "non_greedy_not_prefix_safe",
			pattern:        `^(a+?)`,
			input:          "aaa",
			wantPrefixSafe: false,
		},
		{
			name:           "loop_retained_inner_capture",
			pattern:        `^((a)|b)*`,
			input:          "ab",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      true,
		},
		{
			name:           "self_loop_start_state_a_star_b",
			pattern:        `a*(b)`,
			input:          "ab",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      true,
		},
		{
			name:           "self_loop_start_state_a_star",
			pattern:        `a*`,
			input:          "aa",
			wantPrefixSafe: true,
			wantDefinitive: true,
			wantMatch:      true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			compiledNFA := compileAnchoredNFA(t, tc.pattern)
			dfa, err := Build(compiledNFA)
			if err != nil {
				t.Fatalf("Build(%q) unexpected error: %v", tc.pattern, err)
			}

			if got := dfa.PrefixSafe(); got != tc.wantPrefixSafe {
				t.Fatalf("PrefixSafe(%q) = %v, want %v", tc.pattern, got, tc.wantPrefixSafe)
			}
			if !tc.wantPrefixSafe {
				return
			}

			cache := NewCache(dfa.NumCaptures())
			gotSlots, definitive := dfa.SearchPrefix([]byte(tc.input), cache)
			if definitive != tc.wantDefinitive {
				t.Fatalf("SearchPrefix(%q, %q) definitive=%v, want %v (slots=%v)",
					tc.pattern, tc.input, definitive, tc.wantDefinitive, gotSlots)
			}
			if !tc.wantDefinitive {
				if gotSlots != nil {
					t.Fatalf("inconclusive SearchPrefix returned non-nil slots: %v", gotSlots)
				}
				return
			}

			stdSlots := regexp.MustCompile(tc.pattern).FindStringSubmatchIndex(tc.input)
			if !tc.wantMatch {
				if gotSlots != nil || stdSlots != nil {
					t.Fatalf("expected no match: got=%v stdlib=%v", gotSlots, stdSlots)
				}
				return
			}
			if !reflect.DeepEqual(gotSlots, stdSlots) {
				t.Fatalf("SearchPrefix(%q, %q) = %v, stdlib = %v", tc.pattern, tc.input, gotSlots, stdSlots)
			}
		})
	}
}

func TestOnePass_RejectsConflictingSlotPaths(t *testing.T) {
	// Branch 1 has no capture on 'a'; branch 2 has empty capture () on 'a'.
	// Both consume 'a' to the same target state, so slots conflict -> must not be one-pass.
	compiledNFA := compileAnchoredNFA(t, `^(?:a|()a)`)
	dfa, err := Build(compiledNFA)
	if !errors.Is(err, ErrNotOnePass) {
		t.Fatalf("Build(`^(?:a|()a)`) = (%v, %v), want ErrNotOnePass", dfa, err)
	}
}

func TestOnePass_RejectsUnsupportedRuneAnyStates(t *testing.T) {
	for _, notNL := range []bool{false, true} {
		b := nfa.NewBuilder()
		m := b.AddMatch()
		var r nfa.StateID
		if notNL {
			r = b.AddRuneAnyNotNL(m)
		} else {
			r = b.AddRuneAny(m)
		}
		b.SetStarts(r, r)
		built, err := b.Build(nfa.WithAnchored(true))
		if err != nil {
			t.Fatalf("Build NFA: %v", err)
		}
		dfa, err := Build(built)
		if !errors.Is(err, ErrNotOnePass) {
			t.Fatalf("Build(RuneAny notNL=%v) = (%v, %v), want ErrNotOnePass", notNL, dfa, err)
		}
	}
}

func TestOnePass_PublicBuilderEdgeCases(t *testing.T) {
	t.Run("zero_capture_synthesizes_group_zero", func(t *testing.T) {
		b := nfa.NewBuilder()
		m := b.AddMatch()
		a := b.AddByteRange('a', 'a', m)
		b.SetStarts(a, a)
		built, err := b.Build(nfa.WithAnchored(true)) // default CaptureCount == 0
		if err != nil {
			t.Fatalf("Build NFA: %v", err)
		}
		dfa, err := Build(built)
		if err != nil {
			t.Fatalf("onepass.Build: %v", err)
		}
		cache := NewCache(dfa.NumCaptures())
		got, def := dfa.SearchPrefix([]byte("a"), cache)
		if !def || !reflect.DeepEqual(got, []int{0, 1}) {
			t.Fatalf("SearchPrefix(zero-cap) = (%v, %v), want ([0 1], true)", got, def)
		}
	})

	t.Run("high_capture_index_no_uint32_wrap", func(t *testing.T) {
		b := nfa.NewBuilder()
		m := b.AddMatch()
		c := b.AddCapture(0x80000001, true, m)
		a := b.AddByteRange('a', 'a', c)
		b.SetStarts(a, a)
		built, err := b.Build(nfa.WithAnchored(true), nfa.WithCaptureCount(2))
		if err != nil {
			t.Fatalf("Build NFA: %v", err)
		}
		dfa, err := Build(built)
		if err != nil {
			t.Fatalf("onepass.Build: %v", err)
		}
		cache := NewCache(dfa.NumCaptures())
		got, def := dfa.SearchPrefix([]byte("a"), cache)
		if !def || !reflect.DeepEqual(got, []int{0, 1, -1, -1}) {
			t.Fatalf("SearchPrefix(high capture idx) = (%v, %v), want ([0 1 -1 -1], true)", got, def)
		}
	})

	t.Run("explicit_group0_after_byte_does_not_overwrite_start0", func(t *testing.T) {
		b := nfa.NewBuilder()
		m := b.AddMatch()
		c0 := b.AddCapture(0, true, m)
		a := b.AddByteRange('a', 'a', c0)
		b.SetStarts(a, a)
		built, err := b.Build(nfa.WithAnchored(true), nfa.WithCaptureCount(1))
		if err != nil {
			t.Fatalf("Build NFA: %v", err)
		}
		dfa, err := Build(built)
		if err != nil {
			t.Fatalf("onepass.Build: %v", err)
		}
		cache := NewCache(dfa.NumCaptures())
		got, def := dfa.SearchPrefix([]byte("a"), cache)
		if !def || !reflect.DeepEqual(got, []int{0, 1}) {
			t.Fatalf("SearchPrefix(group0 after byte) = (%v, %v), want ([0 1], true)", got, def)
		}
	})

	t.Run("invalid_split_target_no_panic", func(t *testing.T) {
		b := nfa.NewBuilder()
		m := b.AddMatch()
		sp := b.AddSplit(m, nfa.InvalidState)
		b.SetStarts(sp, sp)
		built, err := b.Build(nfa.WithAnchored(true), nfa.WithCaptureCount(1))
		if err != nil {
			t.Fatalf("Build NFA: %v", err)
		}
		dfa, err := Build(built)
		if err != nil {
			t.Fatalf("onepass.Build: %v", err)
		}
		cache := NewCache(dfa.NumCaptures())
		got, def := dfa.SearchPrefix([]byte(""), cache)
		if !def || !reflect.DeepEqual(got, []int{0, 0}) {
			t.Fatalf("SearchPrefix(invalid split target) = (%v, %v), want ([0 0], true)", got, def)
		}
	})
}
