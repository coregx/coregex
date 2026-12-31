package nfa

import (
	"math"
	"reflect"
	"regexp"
	"testing"
	"unicode/utf8"
)

func TestCompileRepeatMin_CapturesMatchStdlib(t *testing.T) {
	patterns := []string{
		`(a?){1,}`,
		`(a?){2,}`,
		`(a?){3,}`,
		`(a?){1,}?`,
		`(a?){2,}?`,
		`(a?){0,}`,
		`(a?){0,}?`,
		`(a?){1,2}`,
		`(a?){1,2}?`,
		`(a|){1,}`,
		`(a*){1,}`,
		`(a*){1,}?`,
		`((a?)){1,}`,
		`((a)?){1,}`,
		`((a?){1,})b`,
	}
	inputs := []string{"", "a", "aa", "aaa", "b", "ba", "baa"}

	compiler := NewDefaultCompiler()
	for _, pat := range patterns {
		std := regexp.MustCompile(pat)
		compiled, err := compiler.Compile(pat)
		if err != nil {
			t.Fatalf("Compile(%q) failed: %v", pat, err)
		}
		vm := NewPikeVM(compiled)

		for _, in := range inputs {
			want := std.FindStringSubmatchIndex(in)
			m := vm.SearchWithSlotTableCaptures([]byte(in))
			var got []int
			if m != nil {
				for _, pair := range m.Captures {
					if pair == nil {
						got = append(got, -1, -1)
					} else {
						got = append(got, pair[0], pair[1])
					}
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("pattern %q on %q: PikeVM SlotTable captures = %v, stdlib = %v", pat, in, got, want)
			}

			// Verify legacy COW SearchWithCaptures also does not corrupt captures on non-empty inputs.
			if len(in) > 0 {
				mCOW := vm.SearchWithCaptures([]byte(in))
				var gotCOW []int
				if mCOW != nil {
					for _, pair := range mCOW.Captures {
						if pair == nil {
							gotCOW = append(gotCOW, -1, -1)
						} else {
							gotCOW = append(gotCOW, pair[0], pair[1])
						}
					}
				}
				if !reflect.DeepEqual(gotCOW, want) {
					t.Errorf("pattern %q on %q: PikeVM COW captures = %v, stdlib = %v", pat, in, gotCOW, want)
				}
			}
		}
	}
}

func TestCompileLiteral_FoldCaseFFFDMatchesInvalidUTF8(t *testing.T) {
	patterns := []string{
		`(?i)^(\x{FFFD})`,
		`(?i)\x{FFFD}`,
		`(?i)[\x{FFFD}]`,
		`(?i)a\x{FFFD}b`,
		`(?i)[\x{FFFD}a]`,
	}
	inputs := []string{
		"\xff",
		"\x80",
		"\xef\xbf\xbd",
		"a\xffb",
		"A\xffB",
		"a\xef\xbf\xbdb",
		"A\xef\xbf\xbdB",
		"a",
		"A",
		"\xc3\xa9",
		"xyz",
	}

	compiler := NewDefaultCompiler()
	for _, pat := range patterns {
		std := regexp.MustCompile(pat)
		compiled, err := compiler.Compile(pat)
		if err != nil {
			t.Fatalf("Compile(%q) failed: %v", pat, err)
		}
		vm := NewPikeVM(compiled)

		for _, in := range inputs {
			b := []byte(in)
			wantMatch := std.Match(b)
			gotMatch := vm.IsMatch(b)
			if gotMatch != wantMatch {
				t.Errorf("pattern %q on %x: PikeVM.IsMatch = %v, want %v", pat, b, gotMatch, wantMatch)
			}

			wantIdx := std.FindIndex(b)
			s, e, ok := vm.Search(b)
			var gotIdx []int
			if ok {
				gotIdx = []int{s, e}
			}
			if !reflect.DeepEqual(gotIdx, wantIdx) {
				t.Errorf("pattern %q on %x: PikeVM.Search = %v, want %v", pat, b, gotIdx, wantIdx)
			}
		}
	}
}

func TestSplitUTF84ByteRanges_Exhaustive(t *testing.T) {
	ranges := [][2]rune{
		{0x10000, 0x10000},
		{0x10000, 0x100BF},
		{0x10000, 0x10100},
		{0x10040, 0x1013F},
		{0x10001, 0x10FFFE},
		{0x1F600, 0x1F64F},
		{0x3FFFF, 0x40000},
		{0x7FFFF, 0x80000},
		{0xFFFFF, 0x100000},
		{0x10FF00, 0x10FFFF},
		{0x10000, 0x10FFFF},
	}

	for _, rng := range ranges {
		lo, hi := rng[0], rng[1]
		var loB, hiB [4]byte
		utf8.EncodeRune(loB[:], lo)
		utf8.EncodeRune(hiB[:], hi)

		seqs := splitUTF84ByteRanges(loB, hiB)
		if len(seqs) == 0 || len(seqs) > 7 {
			t.Fatalf("range [%X, %X]: len(seqs) = %d, want in [1, 7]", lo, hi, len(seqs))
		}

		// Exhaustively verify every supplementary Unicode codepoint U+10000..U+10FFFF
		var buf [4]byte
		for r := rune(0x10000); r <= 0x10FFFF; r++ {
			utf8.EncodeRune(buf[:], r)
			matches := 0
			for _, seq := range seqs {
				if buf[0] >= seq[0].lo && buf[0] <= seq[0].hi &&
					buf[1] >= seq[1].lo && buf[1] <= seq[1].hi &&
					buf[2] >= seq[2].lo && buf[2] <= seq[2].hi &&
					buf[3] >= seq[3].lo && buf[3] <= seq[3].hi {
					matches++
				}
			}
			want := r >= lo && r <= hi
			if want && matches != 1 {
				t.Fatalf("range [%X, %X]: rune U+%X matched %d sequences, want 1", lo, hi, r, matches)
			}
			if !want && matches != 0 {
				t.Fatalf("range [%X, %X]: rune U+%X falsely matched %d sequences, want 0", lo, hi, r, matches)
			}
		}
	}
}

func TestCompileUTF84ByteRange_NFAExactness(t *testing.T) {
	patterns := []string{
		`^([\x{10000}-\x{10100}])`,
		`^[\x{1F600}-\x{1F64F}]$`,
		`^[\x{3FFFF}-\x{40100}]$`,
		`^[\x{10000}-\x{10FFFF}]$`,
	}
	testRunes := []rune{
		'a',
		0xFFFF,
		0x10000,
		0x100FF,
		0x10100,
		0x10101,
		0x1F5FF,
		0x1F600, // 😀
		0x1F64F,
		0x1F650,
		0x3FFFE,
		0x3FFFF,
		0x40000,
		0x40100,
		0x40101,
		0x10FFFE,
		0x10FFFF,
	}

	compiler := NewDefaultCompiler()
	for _, pat := range patterns {
		std := regexp.MustCompile(pat)
		compiled, err := compiler.Compile(pat)
		if err != nil {
			t.Fatalf("Compile(%q) failed: %v", pat, err)
		}
		vm := NewPikeVM(compiled)
		bt := NewBoundedBacktracker(compiled)

		for _, r := range testRunes {
			in := []byte(string(r))
			want := std.Match(in)
			if got := vm.IsMatch(in); got != want {
				t.Errorf("pattern %q on U+%X: PikeVM.IsMatch = %v, want %v", pat, r, got, want)
			}
			if got := bt.IsMatch(in); got != want {
				t.Errorf("pattern %q on U+%X: BoundedBacktracker.IsMatch = %v, want %v", pat, r, got, want)
			}
		}

		// Invalid 4-byte UTF-8 sequences must never match a valid 4-byte range class.
		for _, bad := range [][]byte{
			{0xF0, 0x80, 0x80, 0x80}, // overlong
			{0xF4, 0x90, 0x80, 0x80}, // > U+10FFFF
			{0xF0, 0x90, 0xC0, 0x80}, // non-continuation byte
		} {
			if vm.IsMatch(bad) {
				t.Errorf("pattern %q falsely matched invalid 4-byte UTF-8 %x", pat, bad)
			}
		}
	}
}

func TestBoundedBacktrackerCanHandle_NoOverflow(t *testing.T) {
	bt := &BoundedBacktracker{
		numStates:      10002,
		maxVisitedSize: 16 * 1024 * 1024,
	}
	if bt.CanHandle(-1) {
		t.Error("CanHandle(-1) = true, want false")
	}
	if bt.CanHandle(math.MaxInt) {
		t.Error("CanHandle(math.MaxInt) = true, want false")
	}
	if bt.CanHandle(250000) {
		t.Error("CanHandle(250000) = true, want false (exceeds maxVisitedSize)")
	}
	if !bt.CanHandle(bt.MaxInputSize()) {
		t.Error("CanHandle(MaxInputSize()) = false, want true")
	}
	if bt.CanHandle(bt.MaxInputSize() + 1) {
		t.Error("CanHandle(MaxInputSize()+1) = true, want false")
	}

	// Zero-state and smaller-than-numStates visited budget must return false safely.
	zeroBT := &BoundedBacktracker{numStates: 0, maxVisitedSize: 1024}
	if zeroBT.CanHandle(0) {
		t.Error("zero-state CanHandle(0) = true, want false")
	}
	tinyBT := &BoundedBacktracker{numStates: 100, maxVisitedSize: 50}
	if tinyBT.CanHandle(0) {
		t.Error("tiny-budget CanHandle(0) = true, want false")
	}
}
