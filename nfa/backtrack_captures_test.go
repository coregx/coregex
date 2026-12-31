package nfa

import (
	"bytes"
	"math"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

type literalSkipAhead struct {
	needle []byte
}

func (l literalSkipAhead) Find(haystack []byte, start int) int {
	if start >= len(haystack) {
		return -1
	}
	idx := bytes.Index(haystack[start:], l.needle)
	if idx == -1 {
		return -1
	}
	return start + idx
}

func TestBoundedBacktracker_SearchCapturesInto_Parity(t *testing.T) {
	cases := []struct {
		pattern string
		inputs  []string
		needle  string
	}{
		{
			pattern: `(\w+)@(\w+)\.(\w+)`,
			inputs:  []string{"user@example.com", "prefix user@example.com suffix", "no match", ""},
		},
		{
			pattern: `((a)?b)+`,
			inputs:  []string{"b", "ab", "abb", "bab", "abab", "xyz"},
		},
		{
			pattern: `(a|ab)(b|c)?`,
			inputs:  []string{"ab", "abc", "ac", "a", "z"},
		},
		{
			pattern: `(?m)^(\w+)=(\d+)$`,
			inputs:  []string{"a=1\nb=22", "nope\nkey=42\ntail", "nope"},
		},
		{
			pattern: `\b(foo)(\d+)?\b`,
			inputs:  []string{"xfoo123 foo456 bar", "foo", "xfoo", "fooy"},
			needle:  "foo",
		},
		{
			pattern: `(.*?)END`,
			inputs:  []string{"firstENDsecondEND", "END", "no end"},
		},
		{
			pattern: `(.)`,
			inputs:  []string{"a\xffb", "\x80\xc0", "é\xff", ""},
		},
		{
			pattern: "(\uFFFD)",
			inputs:  []string{"a\xffb", "a\xef\xbf\xbdb", "abc"},
		},
	}

	for _, tc := range cases {
		stdRe := regexp.MustCompile(tc.pattern)
		bt := NewBoundedBacktrackerSmall(compileTestNFA(t, tc.pattern))
		st := NewBacktrackerState()
		var sa SkipAhead
		if tc.needle != "" {
			sa = literalSkipAhead{needle: []byte(tc.needle)}
		}
		var dst []int

		for _, in := range tc.inputs {
			b := []byte(in)
			want := stdRe.FindSubmatchIndex(b)

			got, handled := bt.SearchCapturesAtInto(b, 0, dst[:0], st, sa)
			if !handled {
				t.Fatalf("SearchCapturesAtInto(%q, %q) unexpectedly returned handled=false", tc.pattern, in)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("SearchCapturesAtInto(%q, %q) = %v, want %v", tc.pattern, in, got, want)
			}
			if got != nil {
				dst = got
				spanGot, spanHandled := bt.SearchCapturesInSpanInto(b, got[0], got[1], nil, st)
				if !spanHandled {
					t.Fatalf("SearchCapturesInSpanInto(%q, %q) returned handled=false", tc.pattern, in)
				}
				if !reflect.DeepEqual(spanGot, want) {
					t.Errorf("SearchCapturesInSpanInto(%q, %q, [%d,%d]) = %v, want %v",
						tc.pattern, in, got[0], got[1], spanGot, want)
				}
			}
		}
	}
}

func TestBoundedBacktracker_SearchCapturesInto_ReDoSLinearTime(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		input   string
	}{
		{
			name:    "nested_plus_evil",
			pattern: `^(a+)+b$`,
			input:   strings.Repeat("a", 500),
		},
		{
			name:    "optional_chain_classic",
			pattern: strings.Repeat("(a?)", 25) + strings.Repeat("a", 25),
			input:   strings.Repeat("a", 24),
		},
		{
			name:    "overlapping_alt_loop",
			pattern: `^((a|a)+)+b$`,
			input:   strings.Repeat("a", 200),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bt := NewBoundedBacktrackerSmall(compileTestNFA(t, tc.pattern))
			st := NewBacktrackerState()
			got, handled := bt.SearchCapturesAtInto([]byte(tc.input), 0, nil, st, nil)
			if !handled {
				t.Fatalf("expected handled=true")
			}
			if got != nil {
				t.Fatalf("expected nil match, got %v", got)
			}
		})
	}
}

func TestBoundedBacktracker_SearchCapturesInto_BuilderEdgeCases(t *testing.T) {
	t.Run("non_split_epsilon_cycle_terminates", func(t *testing.T) {
		b := NewBuilder()
		e1 := b.AddEpsilon(InvalidState)
		e2 := b.AddEpsilon(e1)
		_ = b.Patch(e1, e2)
		b.SetStarts(e1, e1)
		n, err := b.Build()
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		bt := NewBoundedBacktrackerSmall(n)
		st := NewBacktrackerState()
		got, handled := bt.SearchCapturesAtInto([]byte("abc"), 0, nil, st, nil)
		if !handled || got != nil {
			t.Fatalf("epsilon cycle got=(%v, %v), want (nil, true)", got, handled)
		}
	})

	t.Run("overlapping_sparse_transitions_preserved", func(t *testing.T) {
		b := NewBuilder()
		fail := b.AddFail()
		match := b.AddMatch()
		sp := b.AddSparse([]Transition{
			{Lo: 'a', Hi: 'a', Next: fail},
			{Lo: 'a', Hi: 'a', Next: match},
		})
		b.SetStarts(sp, sp)
		n, err := b.Build(WithCaptureCount(1))
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		bt := NewBoundedBacktrackerSmall(n)
		st := NewBacktrackerState()
		got, handled := bt.SearchCapturesAtInto([]byte("a"), 0, nil, st, nil)
		if !handled || !reflect.DeepEqual(got, []int{0, 1}) {
			t.Fatalf("overlapping sparse got=(%v, %v), want ([0 1], true)", got, handled)
		}
	})

	t.Run("invalid_utf8_runeany_width_one", func(t *testing.T) {
		b := NewBuilder()
		m := b.AddMatch()
		r := b.AddRuneAny(m)
		b.SetStarts(r, r)
		n, err := b.Build(WithCaptureCount(1))
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		bt := NewBoundedBacktrackerSmall(n)
		st := NewBacktrackerState()
		got, handled := bt.SearchCapturesAtInto([]byte("\xc2X"), 0, nil, st, nil)
		if !handled || !reflect.DeepEqual(got, []int{0, 1}) {
			t.Fatalf("RuneAny(\\xc2X) got=(%v, %v), want ([0 1], true)", got, handled)
		}
	})

	t.Run("utf8_rune_boundary_no_mid_rune_match", func(t *testing.T) {
		bt := NewBoundedBacktrackerSmall(compileTestNFA(t, `(\B)`))
		st := NewBacktrackerState()
		got, handled := bt.SearchCapturesAtInto([]byte("aéa"), 0, nil, st, nil)
		if !handled || got != nil {
			t.Fatalf("(\\B) on aéa got=(%v, %v), want (nil, true)", got, handled)
		}
	})

	t.Run("can_handle_captures_overflow_guard", func(t *testing.T) {
		bt := NewBoundedBacktrackerSmall(compileTestNFA(t, `(a|b)+`))
		if bt.CanHandleCaptures(math.MaxInt) {
			t.Fatal("CanHandleCaptures(math.MaxInt) must be false")
		}
		if bt.CanHandleCaptures(-1) {
			t.Fatal("CanHandleCaptures(-1) must be false")
		}
	})

	t.Run("overlapping_sparse_with_invalid_target_no_panic", func(t *testing.T) {
		// Regression: InvalidState target in overlapping StateSparse must not
		// collide with the capture-undo sentinel (btFrame{state: InvalidState}).
		for _, capCount := range []int{1, 2} {
			b := NewBuilder()
			f := b.AddFail()
			m := b.AddMatch()
			sp := b.AddSparse([]Transition{
				{Lo: 'a', Hi: 'a', Next: f},
				{Lo: 'a', Hi: 'a', Next: InvalidState},
				{Lo: 'a', Hi: 'a', Next: m},
			})
			root := b.AddByteRange('x', 'x', sp)
			b.SetStarts(root, root)
			n, err := b.Build(WithCaptureCount(capCount))
			if err != nil {
				t.Fatalf("Build(capCount=%d): %v", capCount, err)
			}
			bt := NewBoundedBacktrackerSmall(n)
			got, handled := bt.SearchCapturesAtInto([]byte("xa"), 0, nil, NewBacktrackerState(), nil)
			want := []int{0, 2}
			if capCount == 2 {
				want = []int{0, 2, -1, -1}
			}
			if !handled || !reflect.DeepEqual(got, want) {
				t.Fatalf("capCount=%d got=(%v, %v), want (%v, true)", capCount, got, handled, want)
			}
		}
	})

	t.Run("fail_state_target_386_safe", func(t *testing.T) {
		// On 32-bit (386), FailState (0xfffffffe) converts to int(-2) and bypasses
		// signed Builder.Validate bounds; construct directly so both 32- and 64-bit test it.
		n := &NFA{
			states:          []State{{id: 0, kind: StateEpsilon, next: FailState}},
			startAnchored:   0,
			startUnanchored: 0,
		}
		bt := NewBoundedBacktrackerSmall(n)
		got, handled := bt.SearchCapturesAtInto([]byte("abc"), 0, nil, NewBacktrackerState(), nil)
		if !handled || got != nil {
			t.Fatalf("FailState got=(%v, %v), want (nil, true)", got, handled)
		}
	})

	t.Run("utf8_interior_at_offset_skipped", func(t *testing.T) {
		bt := NewBoundedBacktrackerSmall(compileTestNFA(t, `(\B)`))
		st := NewBacktrackerState()
		// Offset 2 is the continuation byte 0xa9 inside 'é' in "aéa".
		got, handled := bt.SearchCapturesAtInto([]byte("aéa"), 2, nil, st, nil)
		if !handled || got != nil {
			t.Fatalf("(\\B) on aéa at=2 got=(%v, %v), want (nil, true)", got, handled)
		}
	})

	t.Run("non_monotonic_skip_ahead_terminates_safely", func(t *testing.T) {
		bt := NewBoundedBacktrackerSmall(compileTestNFA(t, `(foo)`))
		st := NewBacktrackerState()
		// A buggy SkipAhead returning 0 forever must not loop infinitely or panic.
		badSA := buggySkipAhead{ret: 0}
		got, handled := bt.SearchCapturesAtInto([]byte("bar"), 0, nil, st, badSA)
		if !handled || got != nil {
			t.Fatalf("badSA(0) got=(%v, %v), want (nil, true)", got, handled)
		}
		badOOB := buggySkipAhead{ret: 999}
		got, handled = bt.SearchCapturesAtInto([]byte("bar"), 0, nil, st, badOOB)
		if !handled || got != nil {
			t.Fatalf("badSA(999) got=(%v, %v), want (nil, true)", got, handled)
		}
	})
}

type buggySkipAhead struct {
	ret int
}

func (b buggySkipAhead) Find(_ []byte, _ int) int {
	return b.ret
}

func TestBoundedBacktracker_SearchCapturesInto_GenWraparound(t *testing.T) {
	bt := NewBoundedBacktrackerSmall(compileTestNFA(t, `(\w+)=(\d+)`))
	st := NewBacktrackerState()

	longNoMatch := []byte(strings.Repeat("x", 300))
	shortMatch := []byte("k=1")
	longMatch := []byte(strings.Repeat("x", 280) + " foo=999")

	// First longNoMatch grows capRowGen to ~301 rows (capGen=1); second reuses it at capGen=2.
	if got, handled := bt.SearchCapturesAtInto(longNoMatch, 0, nil, st, nil); !handled || got != nil {
		t.Fatalf("grow longNoMatch: got=(%v, %v)", got, handled)
	}
	if got, handled := bt.SearchCapturesAtInto(longNoMatch, 0, nil, st, nil); !handled || got != nil {
		t.Fatalf("populate gen-2 longNoMatch: got=(%v, %v)", got, handled)
	}
	if st.capGen != 2 {
		t.Fatalf("expected capGen == 2, got %d", st.capGen)
	}

	// Trigger wraparound while active slice is tiny (4 rows), landing on capGen == 1.
	st.capGen = 65535
	if got, handled := bt.SearchCapturesAtInto(shortMatch, 0, nil, st, nil); !handled || !reflect.DeepEqual(got, []int{0, 3, 0, 1, 2, 3}) {
		t.Fatalf("wraparound shortMatch: got=(%v, %v)", got, handled)
	}
	if st.capGen != 1 {
		t.Fatalf("expected wrapped capGen == 1, got %d", st.capGen)
	}

	// Expand back to 288 bytes: capGen increments to 2 — the EXACT generation
	// previously written to tail rows by longNoMatch. Without a full-capacity
	// clear on wraparound, stale visited bits at generation 2 suppress this match.
	got, handled := bt.SearchCapturesAtInto(longMatch, 0, nil, st, nil)
	if st.capGen != 2 {
		t.Fatalf("expected expanded capGen == 2, got %d", st.capGen)
	}
	want := []int{281, 288, 281, 284, 285, 288}
	if !handled || !reflect.DeepEqual(got, want) {
		t.Fatalf("post-wraparound longMatch: got=(%v, %v), want (%v, true)", got, handled, want)
	}
}

func TestBoundedBacktracker_SearchCapturesInto_BudgetFallback(t *testing.T) {
	bt := NewBoundedBacktrackerSmall(compileTestNFA(t, `(\w+)@(\w+)\.(\w+)`))
	st := NewBacktrackerState()

	// Exceeds 256 KiB visited budget -> must return (nil, false) for PikeVM fallback.
	oversized := bytes.Repeat([]byte("x"), 300*1024)
	got, handled := bt.SearchCapturesAtInto(oversized, 0, nil, st, nil)
	if handled || got != nil {
		t.Fatalf("oversized input: got=(%v, %v), want (nil, false)", got, handled)
	}
}

func TestBoundedBacktracker_SearchCapturesInto_ZeroAllocs(t *testing.T) {
	compiled := compileTestNFA(t, `(\w+)@(\w+)\.(\w+)`)
	bt := NewBoundedBacktrackerSmall(compiled)
	st := NewBacktrackerState()
	matchIn := []byte("contact user@example.com for details")
	noMatchIn := []byte("no email address in this line")
	dst := make([]int, 0, compiled.CaptureCount()*2)

	// Warm up BacktrackerState slices.
	if got, ok := bt.SearchCapturesAtInto(matchIn, 0, dst, st, nil); !ok || got == nil {
		t.Fatal("expected match")
	}
	if got, ok := bt.SearchCapturesAtInto(noMatchIn, 0, nil, st, nil); !ok || got != nil {
		t.Fatal("expected no match")
	}

	if a := testing.AllocsPerRun(100, func() {
		got, ok := bt.SearchCapturesAtInto(matchIn, 0, dst[:0], st, nil)
		if !ok || got == nil {
			t.Fatal("expected match")
		}
	}); a != 0 {
		t.Errorf("SearchCapturesAtInto(match, pre-sized dst) allocs = %v, want 0", a)
	}

	if a := testing.AllocsPerRun(100, func() {
		got, ok := bt.SearchCapturesAtInto(noMatchIn, 0, nil, st, nil)
		if !ok || got != nil {
			t.Fatal("expected no match")
		}
	}); a != 0 {
		t.Errorf("SearchCapturesAtInto(no-match, nil dst) allocs = %v, want 0", a)
	}

	if a := testing.AllocsPerRun(100, func() {
		got, ok := bt.SearchCapturesInSpanInto(matchIn, 8, 24, dst[:0], st)
		if !ok || got == nil {
			t.Fatal("expected span match")
		}
	}); a != 0 {
		t.Errorf("SearchCapturesInSpanInto(match, pre-sized dst) allocs = %v, want 0", a)
	}
}
