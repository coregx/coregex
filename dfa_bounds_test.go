package coregex

import (
	"bytes"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/coregx/coregex/meta"
)

func TestLongDFAMatchParity(t *testing.T) {
	const pairs = `(?:ab|cd|ef|gh|ij|kl|mn|op|qr|st)+`
	for _, tc := range []struct {
		pattern  string
		strategy meta.Strategy
		unit     string
	}{
		{`(?:x|y)(` + pairs + `)(?:z|w)`, meta.UseBoth, "ab"},
		{`(?:x|y)(a+)(?:z|w)`, meta.UseDFA, "a"},
	} {
		re := MustCompile(tc.pattern)
		std := regexp.MustCompile(tc.pattern)
		if re.engine.Strategy() != tc.strategy {
			t.Fatalf("%q uses %s, want %s", tc.pattern, re.engine.Strategy(), tc.strategy)
		}
		for _, n := range []int{150, 500, 2000} {
			match := "x" + strings.Repeat(tc.unit, (n-2)/len(tc.unit)) + "z"
			for _, prefix := range []string{"", "é!_"} {
				input := prefix + match + "!" + match
				t.Run(fmt.Sprintf("%s/len=%d/off=%d", tc.strategy, n, len(prefix)), func(t *testing.T) {
					b := []byte(input)
					if got, want := re.Match(b), std.Match(b); got != want {
						t.Errorf("Match = %v, want %v", got, want)
					}
					if got, want := re.Find(b), std.Find(b); !bytes.Equal(got, want) {
						t.Errorf("Find len = %d, want %d", len(got), len(want))
					}
					if got, want := re.FindStringIndex(input), std.FindStringIndex(input); !reflect.DeepEqual(got, want) {
						t.Errorf("FindStringIndex = %v, want %v", got, want)
					}
					wantAll := std.FindAllStringIndex(input, -1)
					if got := re.FindAllStringIndex(input, -1); !reflect.DeepEqual(got, wantAll) {
						t.Errorf("FindAllStringIndex = %v, want %v", got, wantAll)
					}
					if got, want := re.FindSubmatchIndex(b), std.FindSubmatchIndex(b); !reflect.DeepEqual(got, want) {
						t.Errorf("FindSubmatchIndex = %v, want %v", got, want)
					}
					if got := re.Count(b, -1); got != len(wantAll) {
						t.Errorf("Count = %d, want %d", got, len(wantAll))
					}
					if got, want := re.ReplaceAllString(input, "<$1>"), std.ReplaceAllString(input, "<$1>"); got != want {
						t.Errorf("ReplaceAllString len = %d, want %d", len(got), len(want))
					}
				})
			}
		}
	}
}
