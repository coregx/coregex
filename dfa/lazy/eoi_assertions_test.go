package lazy

import (
	"testing"

	"github.com/coregx/coregex/nfa"
)

func TestLazyDFA_AtEndOfInputPreservesContext(t *testing.T) {
	patterns := []string{
		`\b`,
		`\B`,
		`^`,
		`$`,
		`\A`,
		`\z`,
		`(?m)^`,
		`(?m)$`,
		`^$`,
		`a*`,
		`a?`,
	}
	inputs := []string{"", "x", "!", "x\n", "!\n", "\n"}

	for _, pat := range patterns {
		dfa, err := CompilePattern(pat)
		if err != nil {
			t.Fatalf("CompilePattern(%q) failed: %v", pat, err)
		}
		compiler := nfa.NewDefaultCompiler()
		compiledNFA, err := compiler.Compile(pat)
		if err != nil {
			t.Fatalf("nfa.Compile(%q) failed: %v", pat, err)
		}
		pikevm := nfa.NewPikeVM(compiledNFA)

		for _, in := range inputs {
			b := []byte(in)
			at := len(b)
			cache := dfa.NewCache()

			_, wantEnd, wantMatch := pikevm.SearchAt(b, at)
			wantPos := -1
			if wantMatch {
				wantPos = wantEnd
			}

			if got := dfa.FindAt(cache, b, at); got != wantPos {
				t.Errorf("%q on %q at=%d: FindAt=%d, want %d", pat, in, at, got, wantPos)
			}
			if got := dfa.SearchAt(cache, b, at); got != wantPos {
				t.Errorf("%q on %q at=%d: SearchAt=%d, want %d", pat, in, at, got, wantPos)
			}
			if got := dfa.SearchAtAnchored(cache, b, at); got != wantPos {
				t.Errorf("%q on %q at=%d: SearchAtAnchored=%d, want %d", pat, in, at, got, wantPos)
			}
			if got := dfa.SearchFirstAt(cache, b, at); got != wantPos {
				t.Errorf("%q on %q at=%d: SearchFirstAt=%d, want %d", pat, in, at, got, wantPos)
			}
			if got := dfa.IsMatchAt(cache, b, at); got != wantMatch {
				t.Errorf("%q on %q at=%d: IsMatchAt=%v, want %v", pat, in, at, got, wantMatch)
			}

			// Out-of-bounds negative 'at' must safely return no-match.
			if got := dfa.FindAt(cache, b, -1); got != -1 {
				t.Errorf("%q on %q at=-1: FindAt=%d, want -1", pat, in, got)
			}
			if got := dfa.SearchAt(cache, b, -1); got != -1 {
				t.Errorf("%q on %q at=-1: SearchAt=%d, want -1", pat, in, got)
			}
			if got := dfa.SearchAtAnchored(cache, b, -1); got != -1 {
				t.Errorf("%q on %q at=-1: SearchAtAnchored=%d, want -1", pat, in, got)
			}
			if got := dfa.SearchFirstAt(cache, b, -1); got != -1 {
				t.Errorf("%q on %q at=-1: SearchFirstAt=%d, want -1", pat, in, got)
			}
			if got := dfa.IsMatchAt(cache, b, -1); got {
				t.Errorf("%q on %q at=-1: IsMatchAt=true, want false", pat, in)
			}
		}
	}

	// Anchored-mode NFA (without ^) must still allow SearchAtAnchored at len(haystack).
	anchoredCompiler := nfa.NewCompiler(nfa.CompilerConfig{UTF8: true, Anchored: true})
	anchoredNFA, err := anchoredCompiler.Compile(`a?`)
	if err != nil {
		t.Fatalf("anchored compile failed: %v", err)
	}
	anchoredDFA, err := Compile(anchoredNFA)
	if err != nil {
		t.Fatalf("Compile anchored DFA failed: %v", err)
	}
	ac := anchoredDFA.NewCache()
	if got := anchoredDFA.SearchAtAnchored(ac, []byte("x"), 1); got != 1 {
		t.Errorf("anchored-mode a? SearchAtAnchored(\"x\", 1) = %d, want 1", got)
	}
}

func TestLazyDFA_EOIAssertionChains(t *testing.T) {
	patterns := []string{
		`a$\b`,
		`a\b$`,
		`a$\b$`,
		`a\z\b`,
		`a$\B`,
		`!$\B`,
		`!\B$`,
		`!$\b`,
		`(?m)a$\b`,
		`(?m)a\b$`,
		`(?m)!$\B`,
		`(?m)!$\b`,
	}
	inputs := []string{"a", "!", "ab", "! ", "xa", "x!"}

	for _, pat := range patterns {
		dfa, err := CompilePattern(pat)
		if err != nil {
			t.Fatalf("CompilePattern(%q) failed: %v", pat, err)
		}
		compiler := nfa.NewDefaultCompiler()
		compiledNFA, err := compiler.Compile(pat)
		if err != nil {
			t.Fatalf("nfa.Compile(%q) failed: %v", pat, err)
		}
		pikevm := nfa.NewPikeVM(compiledNFA)
		warmCache := dfa.NewCache()

		for _, in := range inputs {
			b := []byte(in)
			wantStart, wantEnd, wantMatch := pikevm.SearchAt(b, 0)
			wantPos := -1
			if wantMatch {
				wantPos = wantEnd
			}
			wantAnchored := -1
			if wantMatch && wantStart == 0 {
				wantAnchored = wantEnd
			}

			for _, tc := range []struct {
				label string
				cache *DFACache
			}{
				{"fresh", dfa.NewCache()},
				{"warm", warmCache},
			} {
				if got := dfa.IsMatch(tc.cache, b); got != wantMatch {
					t.Errorf("%q on %q (%s): IsMatch=%v, want %v", pat, in, tc.label, got, wantMatch)
				}
				if got := dfa.Find(tc.cache, b); got != wantPos {
					t.Errorf("%q on %q (%s): Find=%d, want %d", pat, in, tc.label, got, wantPos)
				}
				if got := dfa.SearchAt(tc.cache, b, 0); got != wantPos {
					t.Errorf("%q on %q (%s): SearchAt(0)=%d, want %d", pat, in, tc.label, got, wantPos)
				}
				if got := dfa.SearchFirstAt(tc.cache, b, 0); got != wantPos {
					t.Errorf("%q on %q (%s): SearchFirstAt(0)=%d, want %d", pat, in, tc.label, got, wantPos)
				}
				if got := dfa.SearchAtAnchored(tc.cache, b, 0); got != wantAnchored {
					t.Errorf("%q on %q (%s): SearchAtAnchored(0)=%d, want %d", pat, in, tc.label, got, wantAnchored)
				}
			}
		}
	}

	// Regression guard: ensure word-boundary alternation priority is preserved.
	dfa, err := CompilePattern(`(?m)\ba\n|a$`)
	if err != nil {
		t.Fatalf("CompilePattern failed: %v", err)
	}
	if got := dfa.Find(dfa.NewCache(), []byte("a\n")); got != 2 {
		t.Errorf("(?m)\\ba\\n|a$ on \"a\\n\": Find = %d, want 2", got)
	}
}
