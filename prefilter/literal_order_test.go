package prefilter

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/coregx/coregex/literal"
)

func TestTeddyFindMatchPatternOrder(t *testing.T) {
	for _, tc := range []struct{ count, buckets int }{{9, NumBucketsSlim}, {33, NumBucketsFat}} {
		patterns := make([][]byte, tc.count)
		for i := range patterns {
			patterns[i] = []byte(fmt.Sprintf("w%02d", i))
		}
		patterns[0] = []byte("aaa")
		for _, order := range [][2]string{{"foobar", "foo"}, {"foo", "foobar"}} {
			patterns[1], patterns[tc.buckets] = []byte(order[0]), []byte(order[1])
			var matcher MatchFinder
			if tc.buckets == NumBucketsSlim {
				matcher = NewTeddy(patterns, nil)
			} else {
				matcher = NewFatTeddy(patterns, nil)
			}
			for _, padding := range []int{0, 9, 10, 15, 65} {
				input := []byte("!" + strings.Repeat("x", padding) + "foobar")
				start, end := matcher.FindMatch(input, 1)
				if start != padding+1 || end != padding+1+len(order[0]) {
					t.Errorf("%d buckets, first %q, padding %d: got [%d %d]", tc.buckets, order[0], padding, start, end)
				}
			}
			single := []byte("xxxxxxxxxxxxxxxaaa")
			if n := testing.AllocsPerRun(100, func() { matcher.FindMatch(single, 0) }); n != 0 {
				t.Errorf("%d buckets: %.1f allocations per FindMatch", tc.buckets, n)
			}
		}
	}
}

func TestAhoCorasickPrefilterLeftmost(t *testing.T) {
	for _, patterns := range [][]string{
		{"oba", "foobar", "bar"},
		{"foobar", "baz", "foo"},
		{"foo", "foobar", "bar"},
		{"aba", "ababa", "xaba", "xxabab", "xxaba"},
	} {
		lits := make([]literal.Literal, len(patterns))
		for i, p := range patterns {
			lits[i] = literal.NewLiteral([]byte(p), false)
		}
		pf := newACPrefilter(literal.NewSeq(lits...)).(*AhoCorasickPrefilter)
		re := regexp.MustCompile(strings.Join(patterns, "|"))
		input := []byte("!!foobar xxababa foobaz")
		for at := 0; at <= len(input); at++ {
			want := re.FindIndex(input[at:])
			m, ok := pf.FindLeftmost(input, at)
			if ok != (want != nil) || ok && (m.Start != at+want[0] || m.End != at+want[1]) {
				t.Errorf("%s at %d: got %v, %v, want relative %v", re, at, m, ok, want)
			}
			if pos := pf.Find(input, at); want == nil && pos != -1 || want != nil && pos != at+want[0] {
				t.Errorf("%s at %d: Find = %d, want relative %v", re, at, pos, want)
			}
		}
	}
}
