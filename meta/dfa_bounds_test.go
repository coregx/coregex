package meta

import (
	"regexp"
	"strings"
	"testing"

	"github.com/coregx/coregex/prefilter"
)

const longMatchPairs = `(?:ab|cd|ef|gh|ij|kl|mn|op|qr|st)+`

func checkMetaBoundsParity(t *testing.T, e *Engine, pattern, input string) {
	t.Helper()
	std := regexp.MustCompile(pattern)
	if e.longest {
		std.Longest()
	}
	b := []byte(input)
	want := std.FindAllIndex(b, -1)

	if got := e.IsMatch(b); got != (len(want) != 0) {
		t.Errorf("IsMatch = %v, want %v", got, len(want) != 0)
	}
	all := e.FindAllIndicesStreaming(b, -1, nil)
	if count := e.Count(b, -1); len(all) != len(want) || count != len(want) {
		t.Errorf("FindAll = %v, Count = %d, want %v", all, count, want)
	}

	at := 0
	for i := 0; i <= len(want); i++ {
		wantS, wantE := -1, -1
		wantOK := i < len(want)
		if wantOK {
			wantS, wantE = want[i][0], want[i][1]
			if i < len(all) && all[i] != [2]int{wantS, wantE} {
				t.Errorf("FindAll[%d] = %v, want %v", i, all[i], want[i])
			}
		}
		if i == 0 {
			m := e.Find(b)
			if (m != nil) != wantOK || (m != nil && (m.Start() != wantS || m.End() != wantE)) {
				t.Errorf("Find = %v, want [%d %d] (%v)", m, wantS, wantE, wantOK)
			}
			s, end, ok := e.FindIndices(b)
			if ok != wantOK || s != wantS || end != wantE {
				t.Errorf("FindIndices = (%d, %d, %v), want (%d, %d, %v)", s, end, ok, wantS, wantE, wantOK)
			}
		}
		m := e.FindAt(b, at)
		if (m != nil) != wantOK || (m != nil && (m.Start() != wantS || m.End() != wantE)) {
			t.Errorf("FindAt(%d) = %v, want [%d %d] (%v)", at, m, wantS, wantE, wantOK)
		}
		s, end, ok := e.FindIndicesAt(b, at)
		if ok != wantOK || s != wantS || end != wantE {
			t.Errorf("FindIndicesAt(%d) = (%d, %d, %v), want (%d, %d, %v)", at, s, end, ok, wantS, wantE, wantOK)
		}
		at = wantE
	}
}

func TestDFALongMatchBounds(t *testing.T) {
	for _, tc := range []struct {
		pattern, head, unit, tail string
		strategy                  Strategy
	}{
		{`(?:x|y)` + longMatchPairs + `(?:z|w)`, "x", "ab", "z", UseBoth},
		{longMatchPairs + `(?:z|w)`, "", "ab", "z", UseBoth},
		{`(?:x|y)a+(?:z|w)`, "x", "a", "z", UseDFA},
		{`(?:ab|cd)+e`, "", "ab", "e", UseDFA},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			e, err := Compile(tc.pattern)
			if err != nil {
				t.Fatal(err)
			}
			if e.Strategy() != tc.strategy {
				t.Fatalf("strategy = %s, want %s", e.Strategy(), tc.strategy)
			}
			for _, n := range []int{150, 500, 2000} {
				match := tc.head + strings.Repeat(tc.unit, n/len(tc.unit)) + tc.tail
				checkMetaBoundsParity(t, e, tc.pattern, match+"!"+match)
				checkMetaBoundsParity(t, e, tc.pattern, strings.Repeat("_", 137)+match)
			}
			// Non-match should also agree with stdlib
			checkMetaBoundsParity(t, e, tc.pattern, strings.Repeat("q", 500))
		})
	}
}

func TestAdaptiveIncompleteMatchFinder(t *testing.T) {
	const pattern = `(apple|grape|lemon|melon|peach|plumb|mango)\d{3,10}`
	dfa, err := Compile(pattern)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := dfa.prefilter.(prefilter.MatchFinder); !ok || dfa.prefilter.IsComplete() {
		t.Fatalf("expected incomplete MatchFinder prefilter, got %T", dfa.prefilter)
	}

	cfg := DefaultConfig()
	cfg.EnablePrefilter = false
	both, err := CompileWithConfig(pattern, cfg)
	if err != nil || both.Strategy() != UseBoth {
		t.Fatalf("expected UseBoth, got %v, %v", both, err)
	}
	both.prefilter = dfa.prefilter

	for _, e := range []*Engine{dfa, both} {
		for _, longest := range []bool{false, true} {
			e.SetLongest(longest)
			checkMetaBoundsParity(t, e, pattern, "appleX grape456 lemon0 mango12345!")
			checkMetaBoundsParity(t, e, pattern, "apple grape12 peach")
		}
	}
}

func TestUseBothAndUseDFALongestParity(t *testing.T) {
	for _, tc := range []struct {
		pattern, input string
		strategy       Strategy
	}{
		{`(?:x|y)` + longMatchPairs + `(?:z|zw)`, "xabzw!ycdzw", UseBoth},
		{`(?:x|y)a+(?:z|zw)`, "xaazw!yazw", UseDFA},
		{`^ab|b`, "zab", UseDFA},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			e, err := Compile(tc.pattern)
			if err != nil {
				t.Fatal(err)
			}
			for _, longest := range []bool{false, true, false} {
				e.SetLongest(longest)
				checkMetaBoundsParity(t, e, tc.pattern, tc.input)
			}
		})
	}
}
