package meta

import (
	"slices"
	"testing"
)

func TestOnePassCaptureDispatch(t *testing.T) {
	tests := []struct {
		pattern, input string
		at             int
		want           []int
		searches       uint64
	}{
		{`^prefix([a-z]+)$`, "prefixabc", 0, []int{6, 9}, 1},
		{`^prefix([a-z]+)$`, "prefixabc!", 0, nil, 1},
		{`^(a)\B`, "a", 0, nil, 1},
		{`^(a)`, "ab", 0, []int{0, 1}, 1},
		{`^(a)`, "aa", 1, nil, 0},
		{`(a)+?`, "aa", 0, []int{0, 1}, 1},
		{`(a)+?`, "zaa", 0, []int{1, 2}, 1},
		{`(a)+?`, "zaa", 2, []int{2, 3}, 0},
		{`(\x{FFFD}+)`, "\xff", 0, []int{0, 1}, 1},
		{`(?m)^(a)$`, "x\na", 0, []int{2, 3}, 1},
		{`\b(a)`, "xa a", 1, []int{3, 4}, 0},
		{`(a)`, "a", -1, nil, 0},
	}
	for _, tc := range tests {
		t.Run(tc.pattern, func(t *testing.T) {
			e, err := Compile(tc.pattern)
			if err != nil {
				t.Fatal(err)
			}
			m := e.FindSubmatchAt([]byte(tc.input), tc.at)
			if (m == nil) != (tc.want == nil) || (m != nil && !slices.Equal(m.GroupIndex(1), tc.want)) {
				t.Errorf("FindSubmatchAt(%q, %d) = %v, want group 1 at %v", tc.input, tc.at, m, tc.want)
			}
			if searches := e.Stats().OnePassSearches; searches != tc.searches {
				t.Errorf("OnePassSearches = %d, want %d", searches, tc.searches)
			}
		})
	}
}

func TestOnePassBypassedForLongest(t *testing.T) {
	e, err := Compile(`(a|ab)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, longest := range []bool{false, true, false} {
		e.ResetStats()
		e.SetLongest(longest)
		matches := e.FindAllSubmatch([]byte("ab ab"), -1)
		want, searches := "a", uint64(1)
		if longest {
			want, searches = "ab", 0
		}
		if len(matches) != 2 {
			t.Fatalf("longest=%v: got %d matches, want 2", longest, len(matches))
		}
		for _, m := range matches {
			if got := m.GroupString(1); got != want {
				t.Errorf("longest=%v: group 1 = %q, want %q", longest, got, want)
			}
		}
		if got := e.Stats().OnePassSearches; got != searches {
			t.Errorf("longest=%v: OnePassSearches = %d, want %d", longest, got, searches)
		}
	}
}
