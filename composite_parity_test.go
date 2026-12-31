package coregex

import (
	"reflect"
	"regexp"
	"testing"
)

func TestCompositeParity(t *testing.T) {
	for _, tc := range []struct{ pattern, input string }{
		{`[a-z]+[éà]+`, "aé"},
		{`[a-z]+[\x{00c3}\x{00a9}]+`, "aé"},
		{`[a-z]+[éà]+`, "a\xe9"},
		{`(?i)[a-z]+[0-9]+`, "K1 ſ23"},
		{`(?i)[a-c]+[0-9]+`, "AbC123"},
		{`[a-k]+[l-v]+[aw-x]+[y-z]+`, "alalwy!alalwy"},
		{`[a-k]+[k-u]+[v-z]+`, "alkakv!alkakv"},
		{`[a-z]{3,}[0-9]{3,}`, "a1"},
		{`[a-z]{3,}[0-9]{3,}`, "abc12 ab123 abcd1234 xyz789"},
		{`[a-z]{0,0}[0-9]+`, "abc123"},
		{`[a-z]+[0-9]{0}`, "abc123"},
		{`[a-z]+[0-9]+?`, "abc123"},
		{`[a-z]*[0-9]*`, ""},
		{`[a-z]*[0-9]*`, "éabc12!日\xff34"},
	} {
		t.Run(tc.pattern+"/"+tc.input, func(t *testing.T) {
			re, std := MustCompile(tc.pattern), regexp.MustCompile(tc.pattern)
			b := []byte(tc.input)
			for _, longest := range []bool{false, true} {
				if longest {
					re.Longest()
					std.Longest()
				}
				if got, want := re.Match(b), std.Match(b); got != want {
					t.Errorf("longest=%v Match = %v, want %v", longest, got, want)
				}
				if got, want := re.FindIndex(b), std.FindIndex(b); !reflect.DeepEqual(got, want) {
					t.Errorf("longest=%v FindIndex = %v, want %v", longest, got, want)
				}
				if got, want := re.FindAll(b, -1), std.FindAll(b, -1); !reflect.DeepEqual(got, want) {
					t.Errorf("longest=%v FindAll = %q, want %q", longest, got, want)
				}
				got, want := re.FindAllIndex(b, -1), std.FindAllIndex(b, -1)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("longest=%v FindAllIndex = %v, want %v", longest, got, want)
				}
				if count := re.Count(b, -1); count != len(want) {
					t.Errorf("longest=%v Count = %d, want %d", longest, count, len(want))
				}
				for at := 1; at <= len(b); at++ {
					m, idx := re.engine.FindAt(b, at), std.FindIndex(b[at:])
					if (m == nil) != (idx == nil) || m != nil && (m.Start() != at+idx[0] || m.End() != at+idx[1]) {
						t.Errorf("longest=%v FindAt(%d) = %v, stdlib on suffix = %v", longest, at, m, idx)
					}
				}
			}
		})
	}
}
