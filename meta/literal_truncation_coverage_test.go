package meta

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestLiteralTruncationAndCoverage_E2E(t *testing.T) {
	long65 := strings.Repeat("a", 65)
	long64 := strings.Repeat("a", 64)

	cases := []struct {
		name    string
		pattern string
		inputs  []string
	}{
		{
			name:    "literal longer than 64 bytes",
			pattern: long65,
			inputs:  []string{long64, long65, "x" + long65 + "y", "x" + long64 + "y"},
		},
		{
			name:    "alternation with >64 byte literal",
			pattern: long65 + "|bbb",
			inputs:  []string{long64, long65, "bbb", "x" + long64 + "bbb"},
		},
		{
			name:    "AhoCorasick-sized literal alternation with multiline start anchor",
			pattern: `(?m)^[a-i][a-i]X`,
			inputs:  []string{"zaaX", "aaX", "z\naaX", "z\niiX", "zzz"},
		},
		{
			name:    "AhoCorasick-sized literal alternation with word boundary",
			pattern: `\b[a-i][a-i]X`,
			inputs:  []string{"zaaX", " aaX", "aaX", "z-iiX"},
		},
		{
			name:    "bots pattern covers all branches including indexing and robot",
			pattern: `(?i)bot|crawler|scanner|spider|indexing|crawl|robot|spider`,
			inputs: []string{
				"xxx indexing yyy",
				"xxx INDEXING yyy",
				"xxx robot yyy",
				"xxx ROBOT yyy",
				"xxx crawl yyy",
				"xxx spider yyy",
				"xxx scanner yyy",
				"xxx crawler yyy",
				"xxx bot yyy",
				"xxx human yyy",
			},
		},
		{
			name:    "suffix concat with preceding FoldCase literal",
			pattern: `.*(?i:foo)(bar|baz)`,
			inputs:  []string{"xyzfoobar", "xyzFOObar", "xyzFoObaz", "xyzbar"},
		},
		{
			name:    "anchored concat with incomplete inner suffix",
			pattern: `^foo(.*bar)$`,
			inputs:  []string{"fooXXXbar", "foobar", "fooXXXbaz", "bar"},
		},
		{
			name:    "suffix with large FoldCase literal",
			pattern: `.*(?i:abcdefgh)`,
			inputs:  []string{"xyzABCDEFGH", "xyzabcdefgh", "xyzabcdef", "xyzABCDEF"},
		},
		{
			name:    "dot-star with intermediate class before suffix does not skip reverse verify",
			pattern: `.*[0-9]\.txt`,
			inputs:  []string{"abc.txt", "abc9.txt", "9.txt", "a\nb9.txt", "a\nb.txt"},
		},
		{
			name:    "dot-star with intermediate class before suffix set does not skip reverse verify",
			pattern: `.*[0-9](bar|baz)`,
			inputs:  []string{"xyzbar", "xyz7bar", "xyz7baz", "xyzbaz"},
		},
		{
			name:    "dot-star with common suffix tail does not skip reverse verify",
			pattern: `.*(foo|bar)txt`,
			inputs:  []string{"zztxt", "zzfootxt", "zzbartxt"},
		},
		{
			name:    "reverse suffix LCS prefilter matches full suffix end",
			pattern: `.*(footxt|bartxt)`,
			inputs:  []string{"footxt", "bartxt", "zztxt", "a\nfootxt\nbartxt"},
		},
		{
			name:    "reverse suffix set tries all overlapping suffix lengths",
			pattern: `.*(x+foo|foobar)`,
			inputs:  []string{"foobar", "xxfoo", "foo", "a\nfoobar"},
		},
		{
			name:    "reverse suffix rejects hidden anchor inside final capture",
			pattern: `.*(foo\Abar)`,
			inputs:  []string{"foobar", "xfoobar"},
		},
		{
			name:    "multiline reverse suffix verifies intermediate FoldCase literal",
			pattern: `(?m)^a.*(?i:b)XYZ`,
			inputs:  []string{"aXYZ", "abXYZ", "aBXYZ", "x\naXYZ\nabXYZ"},
		},
		{
			name:    "mixed multiline-anchored and unanchored alternation",
			pattern: `(?m)^foo|[a-i][a-i]X`,
			inputs:  []string{"zaaX", "foo", "zfoo", "z\nfoo", "aaX"},
		},
		{
			name:    "partial coverage long match over 100 bytes",
			pattern: `[a-j][a-j][a-c]ABCDEFGHIJKLMNOPz+!`,
			inputs:  []string{"aaaABCDEFGHIJKLMNOP" + strings.Repeat("z", 200) + "!"},
		},
		{
			name:    "reverse inner dotall does not accept truncated FoldCase literal",
			pattern: `(?s).*(?i:123abcdefghij).*`,
			inputs:  []string{"123abcdefgh", "123ABCDEFGHIJ", "xx123abcdefghijyy"},
		},
		{
			name:    "lazy dot-star does not take greedy matchStartZero shortcut",
			pattern: `.*?foo`,
			inputs:  []string{"foofoo", "afoobfoo", "bar"},
		},
		{
			name:    "partial coverage long leftmost match >100 bytes preserves start 0",
			pattern: `[a-j][a-j][a-c]a+ABCDEFGHIJKLMNOP`,
			inputs:  []string{strings.Repeat("a", 200) + "ABCDEFGHIJKLMNOP"},
		},
		{
			name:    "reverse suffix set preserves greedy rightmost suffix start and branch order",
			pattern: `.*(foobar|oba)`,
			inputs:  []string{"foobar", "xfoobar", "oba"},
		},
		{
			name:    "multiline reverse suffix prefix shortcut rejects overlapping prefix/suffix and is greedy",
			pattern: `(?m)^foo.*foo`,
			inputs:  []string{"foo", "foofoo", "fooXfooYfoo", "x\nfoo\nfooXfoo"},
		},
		{
			name:    "multiline reverse suffix prefix shortcut greedy last suffix on line",
			pattern: `(?m)^a.*z`,
			inputs:  []string{"azz", "az\nazzz", "a"},
		},
		{
			name:    "multiline dotall crosses lines",
			pattern: `(?ms)^a.*XYZ`,
			inputs:  []string{"a\nXYZ", "b\na\nXYZ", "aXYZ"},
		},
		{
			name:    "mixed multiline-anchored alternation does not build reverseDFA erasing ^",
			pattern: `(?m)^foobar|bar|abcdefghijklmnopqrst`,
			inputs:  []string{"xfoobar", "foobar", "x\nfoobar", "abcdefghijklmnopqrst"},
		},
		{
			name:    "reverse inner with lazy trailing dotall star",
			pattern: `(?s).*foo.*?`,
			inputs:  []string{"foofoo", "afoobfoo"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			std := regexp.MustCompile(tc.pattern)
			eng, err := Compile(tc.pattern)
			if err != nil {
				t.Fatalf("Compile(%q) failed: %v", tc.pattern, err)
			}

			for _, in := range tc.inputs {
				b := []byte(in)
				wantMatch := std.Match(b)
				gotMatch := eng.IsMatch(b)
				if gotMatch != wantMatch {
					t.Errorf("IsMatch(%q) = %v, want %v (strategy=%s)", in, gotMatch, wantMatch, eng.Strategy())
				}

				wantIdx := std.FindIndex(b)
				gotStart, gotEnd, gotFound := eng.FindIndices(b)
				var gotIdx []int
				if gotFound {
					gotIdx = []int{gotStart, gotEnd}
				}
				if !reflect.DeepEqual(gotIdx, wantIdx) {
					t.Errorf("FindIndices(%q) = %v, want %v (strategy=%s)", in, gotIdx, wantIdx, eng.Strategy())
				}

				sAt, eAt, okAt := eng.FindIndicesAt(b, 0)
				var gotAt []int
				if okAt {
					gotAt = []int{sAt, eAt}
				}
				if !reflect.DeepEqual(gotAt, wantIdx) {
					t.Errorf("FindIndicesAt(%q, 0) = %v, want %v (strategy=%s)", in, gotAt, wantIdx, eng.Strategy())
				}

				m := eng.Find(b)
				var findIdx []int
				if m != nil {
					findIdx = []int{m.Start(), m.End()}
				}
				if !reflect.DeepEqual(findIdx, wantIdx) {
					t.Errorf("Find(%q) = %v, want %v (strategy=%s)", in, findIdx, wantIdx, eng.Strategy())
				}

				wantAll := std.FindAllIndex(b, -1)
				gotAll := eng.FindAllIndicesStreaming(b, -1, nil)
				if len(wantAll) != len(gotAll) {
					t.Errorf("FindAll(%q) len = %d, want %d (got=%v want=%v, strategy=%s)",
						in, len(gotAll), len(wantAll), gotAll, wantAll, eng.Strategy())
				} else {
					for i := range wantAll {
						if gotAll[i][0] != wantAll[i][0] || gotAll[i][1] != wantAll[i][1] {
							t.Errorf("FindAll(%q)[%d] = %v, want %v (strategy=%s)",
								in, i, gotAll[i], wantAll[i], eng.Strategy())
						}
					}
				}
			}
		})
	}
}

func TestConfigEdgeCasesAndNoQuadraticBlowup(t *testing.T) {
	t.Run("MaxLiterals=1 FoldCase inside concat does not skip fold literal", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiterals = 1
		eng, err := CompileWithConfig(`a(?i:b)c`, cfg)
		if err != nil {
			t.Fatalf("CompileWithConfig failed: %v", err)
		}
		if eng.IsMatch([]byte("ac")) {
			t.Error(`IsMatch("ac") = true, want false`)
		}
		if !eng.IsMatch([]byte("aBc")) {
			t.Error(`IsMatch("aBc") = false, want true`)
		}
	})

	t.Run("MaxLiterals=2 reverse inner dotall verifies full alternation branch", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiterals = 2
		eng, err := CompileWithConfig(`(?s).*((foo)X|(food)Y).*`, cfg)
		if err != nil {
			t.Fatalf("CompileWithConfig failed: %v", err)
		}
		if eng.IsMatch([]byte("foo")) {
			t.Error(`IsMatch("foo") = true, want false`)
		}
		if _, _, ok := eng.FindIndicesAt([]byte("foo"), 0); ok {
			t.Error(`FindIndicesAt("foo", 0) = true, want false`)
		}
		if !eng.IsMatch([]byte("zzfoodYww")) {
			t.Error(`IsMatch("zzfoodYww") = false, want true`)
		}
	})

	t.Run("long FoldCase suffix compiles without quadratic memory blowup", func(t *testing.T) {
		pat := `.*(?i:abcdefghi` + strings.Repeat("0", 4096) + `)`
		eng, err := Compile(pat)
		if err != nil {
			t.Fatalf("Compile failed: %v", err)
		}
		if eng.IsMatch([]byte("nope")) {
			t.Error(`IsMatch("nope") = true, want false`)
		}
	})

	t.Run("repeated non-matching candidates stay linear", func(t *testing.T) {
		longPat := strings.Repeat("a", 250) + "b"
		engLong, err := Compile(longPat)
		if err != nil {
			t.Fatalf("Compile long literal failed: %v", err)
		}
		if engLong.IsMatch([]byte(strings.Repeat("a", 20000))) {
			t.Error("long literal unexpectedly matched all-'a' input")
		}

		engRev, err := Compile(`.*X.*Y`)
		if err != nil {
			t.Fatalf("Compile .*X.*Y failed: %v", err)
		}
		if engRev.Find([]byte(strings.Repeat("Y", 20000))) != nil {
			t.Error(".*X.*Y unexpectedly matched all-'Y' input")
		}

		engML, err := Compile(`(?m)^a[a-j][a-j][a-j].*Z`)
		if err != nil {
			t.Fatalf("Compile multiline pattern failed: %v", err)
		}
		if engML.IsMatch([]byte(strings.Repeat("Z", 20000))) {
			t.Error("multiline pattern unexpectedly matched all-'Z' input")
		}
	})
}

func TestPartialCoverageConfig_NoDroppedBranches(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxLiterals = 2

	cases := []struct {
		name    string
		pattern string
		inputs  []string
	}{
		{
			name:    "char class overflow in prefix concat",
			pattern: `([abc]de)`,
			inputs:  []string{"ade", "bde", "cde", "xxxcde", "xyz"},
		},
		{
			name:    "suffix alternation overflow",
			pattern: `.*(aaa|bbb|ccc)`,
			inputs:  []string{"xxxaaa", "xxxbbb", "xxxccc", "xxxddd"},
		},
		{
			name:    "fully anchored suffix alternation overflow",
			pattern: `^.*(aaa|bbb|ccc)$`,
			inputs:  []string{"xxxaaa", "xxxbbb", "xxxccc", "xxxddd"},
		},
		{
			name:    "inner alternation overflow",
			pattern: `.*(aaa|bbb|ccc).*`,
			inputs:  []string{"xxxaaayyy", "xxxbbbyyy", "xxxcccyyy", "xxxdddyyy"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			std := regexp.MustCompile(tc.pattern)
			eng, err := CompileWithConfig(tc.pattern, cfg)
			if err != nil {
				t.Fatalf("CompileWithConfig(%q) failed: %v", tc.pattern, err)
			}
			for _, in := range tc.inputs {
				b := []byte(in)
				if got, want := eng.IsMatch(b), std.Match(b); got != want {
					t.Errorf("IsMatch(%q) = %v, want %v (strategy=%s)", in, got, want, eng.Strategy())
				}
				wantIdx := std.FindIndex(b)
				s, e, found := eng.FindIndices(b)
				var gotIdx []int
				if found {
					gotIdx = []int{s, e}
				}
				if !reflect.DeepEqual(gotIdx, wantIdx) {
					t.Errorf("FindIndices(%q) = %v, want %v (strategy=%s)", in, gotIdx, wantIdx, eng.Strategy())
				}
				m := eng.Find(b)
				var mIdx []int
				if m != nil {
					mIdx = []int{m.Start(), m.End()}
				}
				if !reflect.DeepEqual(mIdx, wantIdx) {
					t.Errorf("Find(%q) = %v, want %v (strategy=%s)", in, mIdx, wantIdx, eng.Strategy())
				}
			}
		})
	}

	t.Run("70-branch alternation truncated at MaxLiterals=10 matches last branch", func(t *testing.T) {
		alts := make([]string, 70)
		for i := range alts {
			alts[i] = fmt.Sprintf("p%02d%c", i, 'a'+i%26)
		}
		pat := strings.Join(alts, "|")
		std := regexp.MustCompile(pat)

		cfg10 := DefaultConfig()
		cfg10.MaxLiterals = 10
		eng, err := CompileWithConfig(pat, cfg10)
		if err != nil {
			t.Fatalf("CompileWithConfig failed: %v", err)
		}

		for _, idx := range []int{0, 9, 10, 35, 69} {
			in := []byte("prefix_" + alts[idx] + "_suffix")
			wantIdx := std.FindIndex(in)
			if !eng.IsMatch(in) {
				t.Errorf("IsMatch missed branch %d (%q)", idx, alts[idx])
			}
			m := eng.Find(in)
			if m == nil || m.Start() != wantIdx[0] || m.End() != wantIdx[1] {
				t.Errorf("Find(%q) = %v, want %v", in, m, wantIdx)
			}
			s, e, ok := eng.FindIndices(in)
			if !ok || s != wantIdx[0] || e != wantIdx[1] {
				t.Errorf("FindIndices(%q) = (%d,%d,%v), want %v", in, s, e, ok, wantIdx)
			}
		}
	})
}
