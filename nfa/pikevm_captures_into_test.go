package nfa

import (
	"reflect"
	"regexp"
	"regexp/syntax"
	"testing"
)

func compileTestNFA(t *testing.T, pattern string) *NFA {
	t.Helper()
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		t.Fatalf("syntax.Parse(%q): %v", pattern, err)
	}
	c := NewCompiler(CompilerConfig{UTF8: true})
	compiled, err := c.CompileRegexp(re)
	if err != nil {
		t.Fatalf("CompileRegexp(%q): %v", pattern, err)
	}
	return compiled
}

// poisonSlotTables fills every cell of both SlotTable and NextSlotTable with
// a sentinel value to prove that removing O(states*slots) table resets never
// exposes stale slot entries to any capture search.
func poisonSlotTables(vm *PikeVM) {
	vm.ensureInternalState()
	vm.ensureSlotTables(&vm.internalState)
	const sentinel = 999999
	for i := range vm.internalState.SlotTable.table {
		vm.internalState.SlotTable.table[i] = sentinel
	}
	for i := range vm.internalState.NextSlotTable.table {
		vm.internalState.NextSlotTable.table[i] = sentinel
	}
}

func TestPikeVM_SearchCapturesInto_PoisonedSlotTables(t *testing.T) {
	cases := []struct {
		pattern string
		inputs  []string
	}{
		{
			pattern: `(\w+)@(\w+)\.(\w+)`,
			inputs:  []string{"user@example.com", "prefix user@example.com suffix", "no match here", ""},
		},
		{
			pattern: `(a)?(b)?(c)`,
			inputs:  []string{"c", "ac", "bc", "abc", "xxbcxx", "zz"},
		},
		{
			pattern: `((a)?b)+`,
			inputs:  []string{"b", "ab", "abb", "abab", "bab", "xyz"},
		},
		{
			pattern: `(?P<x>a)?(?P<y>b)`,
			inputs:  []string{"b", "ab", "xxb", "yy"},
		},
		{
			pattern: `()()`,
			inputs:  []string{"", "abc"},
		},
		{
			pattern: `^(\d+|[a-f0-9]{8})-(\w+)$`,
			inputs:  []string{"123-abc", "deadbeef-xyz", "nope"},
		},
		{
			pattern: `(\bfoo)(\d+)?`,
			inputs:  []string{"foo", "foo42", "bar foo99 baz", "xfoo123"},
		},
	}

	for _, tc := range cases {
		stdRe := regexp.MustCompile(tc.pattern)
		vm := NewPikeVM(compileTestNFA(t, tc.pattern))
		var dst []int

		for _, in := range tc.inputs {
			b := []byte(in)

			// Interleave non-capture SearchWithSlotTable and poisoned tables.
			poisonSlotTables(vm)
			vm.SearchWithSlotTable(b, SearchModeFind)

			poisonSlotTables(vm)
			got := vm.SearchCapturesAtInto(b, 0, dst[:0])
			want := stdRe.FindSubmatchIndex(b)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("SearchCapturesAtInto(%q, %q) = %v, want %v", tc.pattern, in, got, want)
			}
			if got != nil {
				dst = got
				// Verify SearchCapturesInSpanInto on exact match span after poisoning.
				poisonSlotTables(vm)
				spanGot := vm.SearchCapturesInSpanInto(b, got[0], got[1], nil)
				if !reflect.DeepEqual(spanGot, want) {
					t.Errorf("SearchCapturesInSpanInto(%q, %q, [%d,%d]) = %v, want %v",
						tc.pattern, in, got[0], got[1], spanGot, want)
				}
			}
		}
	}
}

func TestPikeVM_SearchCapturesInto_RuneAnyContinuationPoisoned(t *testing.T) {
	// Manually build an NFA containing StateRuneAny and StateRuneAnyNotNL:
	//   CaptureStart(0) -> CaptureStart(1) -> RuneAny -> CaptureEnd(1) -> CaptureEnd(0) -> Match
	buildRuneAnyNFA := func(notNL bool) *NFA {
		b := NewBuilder()
		matchID := b.AddMatch()
		cap0End := b.AddCapture(0, false, matchID)
		cap1End := b.AddCapture(1, false, cap0End)
		var runeID StateID
		if notNL {
			runeID = b.AddRuneAnyNotNL(cap1End)
		} else {
			runeID = b.AddRuneAny(cap1End)
		}
		cap1Start := b.AddCapture(1, true, runeID)
		cap0Start := b.AddCapture(0, true, cap1Start)
		b.SetStarts(cap0Start, cap0Start)
		n, err := b.Build(WithCaptureCount(2))
		if err != nil {
			t.Fatalf("builder.Build: %v", err)
		}
		return n
	}

	// Exercise continuation-byte handling (0x80..0xBF) where addContinuationThreadToNext
	// must carry group 1's start slot from SlotTable into NextSlotTable without
	// exposing poisoned cells (999999) when a subsequent ASCII byte completes the rune.
	inputs := []struct {
		text      string
		want      []int
		wantNotNL []int
	}{
		{"a", []int{0, 1, 0, 1}, []int{0, 1, 0, 1}},
		{"\x80a", []int{0, 2, 0, 2}, []int{0, 2, 0, 2}},
		{"\x80\xbf\x90a", []int{0, 4, 0, 4}, []int{0, 4, 0, 4}},
		{"\n", []int{0, 1, 0, 1}, nil},
		{"\n\x80a", []int{0, 1, 0, 1}, []int{1, 3, 1, 3}},
	}

	for _, notNL := range []bool{false, true} {
		vm := NewPikeVM(buildRuneAnyNFA(notNL))
		for _, tc := range inputs {
			poisonSlotTables(vm)
			got := vm.SearchCapturesAtInto([]byte(tc.text), 0, nil)
			want := tc.want
			if notNL {
				want = tc.wantNotNL
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("RuneAny(notNL=%v, %q) = %v, want %v", notNL, tc.text, got, want)
			}
		}
	}
}

func TestPikeVM_SearchCapturesInto_ZeroAllocs(t *testing.T) {
	compiled := compileTestNFA(t, `(\w+)@(\w+)\.(\w+)`)
	vm := NewPikeVM(compiled)
	input := []byte("contact user@example.com for details")
	dst := make([]int, 0, compiled.CaptureCount()*2)

	// Warm up internal state and slot tables.
	if got := vm.SearchCapturesAtInto(input, 0, dst); got == nil {
		t.Fatal("expected match")
	}
	if got := vm.SearchCapturesInSpanInto(input, 8, 24, dst); got == nil {
		t.Fatal("expected span match")
	}

	allocsAt := testing.AllocsPerRun(100, func() {
		got := vm.SearchCapturesAtInto(input, 0, dst[:0])
		if got == nil {
			t.Fatal("expected match")
		}
	})
	if allocsAt != 0 {
		t.Errorf("SearchCapturesAtInto allocs = %v, want 0", allocsAt)
	}

	allocsSpan := testing.AllocsPerRun(100, func() {
		got := vm.SearchCapturesInSpanInto(input, 8, 24, dst[:0])
		if got == nil {
			t.Fatal("expected span match")
		}
	})
	if allocsSpan != 0 {
		t.Errorf("SearchCapturesInSpanInto allocs = %v, want 0", allocsSpan)
	}
}

func TestPikeVM_ZeroCaptureBuilderAndSkipAheadClear(t *testing.T) {
	t.Run("zero_capture_count_no_panic", func(t *testing.T) {
		b := NewBuilder()
		m := b.AddMatch()
		b.SetStarts(m, m)
		n, err := b.Build() // default CaptureCount == 0
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		vm := NewPikeVM(n)
		got := vm.SearchWithCapturesInSpan(nil, 0, 0)
		if got == nil || got.Start != 0 || got.End != 0 || len(got.Captures) != 1 {
			t.Fatalf("SearchWithCapturesInSpan(zero-cap) = %+v, want [0,0]", got)
		}
	})

	t.Run("skip_ahead_clears_stale_visited", func(t *testing.T) {
		// Regression: after failing at pos 3 (\b mismatch), skip-ahead jumps to pos 5;
		// Visited must be cleared so the seed at pos 5 is not suppressed.
		vm := NewPikeVM(compileTestNFA(t, `(\bfoo)+$`))
		vm.SetSkipAhead(literalSkipAhead{needle: []byte("foo")})
		got := vm.SearchCapturesAtInto([]byte("fooz foo"), 0, nil)
		want := []int{5, 8, 5, 8}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("SearchCapturesAtInto(`(\\bfoo)+$`, \"fooz foo\") = %v, want %v", got, want)
		}
	})

	t.Run("unanchored_respects_utf8_rune_boundaries", func(t *testing.T) {
		vm := NewPikeVM(compileTestNFA(t, `(\B)`))
		if got := vm.SearchCapturesAtInto([]byte("aéa"), 0, nil); got != nil {
			t.Fatalf("SearchCapturesAtInto(`(\\B)`, \"aéa\", 0) = %v, want nil", got)
		}
		// Interior byte offset 2 inside 'é' must also skip to next rune boundary.
		if got := vm.SearchCapturesAtInto([]byte("aéa"), 2, nil); got != nil {
			t.Fatalf("SearchCapturesAtInto(`(\\B)`, \"aéa\", 2) = %v, want nil", got)
		}
	})

	t.Run("high_capture_index_386_safe", func(t *testing.T) {
		b := NewBuilder()
		m := b.AddMatch()
		s := b.AddCapture(1<<30, true, m)
		b.SetStarts(s, s)
		n, err := b.Build(WithCaptureCount(2))
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		got := NewPikeVM(n).SearchWithCapturesInSpan(nil, 0, 0)
		if got == nil || got.Start != 0 || got.End != 0 {
			t.Fatalf("SearchWithCapturesInSpan(1<<30) = %+v, want [0,0]", got)
		}
	})
}
