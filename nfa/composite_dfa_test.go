package nfa

import (
	"bytes"
	"math/rand/v2"
	"regexp"
	"regexp/syntax"
	"testing"
)

func TestCompositeEligibility(t *testing.T) {
	for _, pattern := range []string{
		"[a-z]+[éà]+", `[a-z]+[\x7f-\x{80}]+`, "(?i)[a-z]+[0-9]+",
		"[a-z]{0,0}[0-9]+", "[a-z]+?[0-9]+", "[a-z]*?[0-9]+", "[a-z]{1,3}?[0-9]+",
	} {
		re := parseRegexp(t, pattern)
		if IsCompositeCharClassPattern(re) || NewCompositeSearcher(re) != nil ||
			IsCompositeSequenceDFAPattern(re) || NewCompositeSequenceDFA(re) != nil {
			t.Errorf("unexpected composite support for %q", pattern)
		}
	}

	re := parseRegexp(t, "[a-z]{3,}[0-9]{3,}")
	cs := NewCompositeSearcher(re)
	if cs == nil || IsCompositeSequenceDFAPattern(re) || NewCompositeSequenceDFA(re) != nil {
		t.Fatal("counted minima require the composite searcher")
	}
	if cs.IsMatch([]byte("a1")) {
		t.Fatal("accepted too few letters and digits")
	}
	if start, end, ok := cs.SearchAt([]byte("abc123!wxyz4567"), 1); !ok || start != 7 || end != 15 {
		t.Fatalf("SearchAt = (%d, %d, %v), want (7, 15, true)", start, end, ok)
	}
}

func TestCompositeSequenceDFA_Restarts(t *testing.T) {
	dfa := NewCompositeSequenceDFA(parseRegexp(t, "[a-k]+[k-u]+[v-z]+"))
	// Vary the dead byte's position across the unrolled loop and its tail.
	for offset := range 5 {
		input := []byte("!aaaa"[:offset+1] + "alkakv")
		start, end, ok := dfa.SearchAt(input, 1)
		if !ok || start != offset+3 || end != len(input) {
			t.Errorf("SearchAt(%q, 1) = (%d, %d, %v)", input, start, end, ok)
		}
	}
	// Retrying every 'k' in this failed scan would take quadratic time.
	prefix := bytes.Repeat([]byte("kl"), 10000)
	if dfa.IsMatch(prefix) {
		t.Fatal("unexpected match without a final class byte")
	}
	if start, _, ok := dfa.Search(append(prefix, "kakv"...)); !ok || start != len(prefix) {
		t.Fatalf("expected a match at %d, got %d", len(prefix), start)
	}
}

func TestCompositeSequenceDFA_Randomized(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	classes := []string{"[ab]+", "[cd]+", "[ef]+", "[gh]+", "[a-d]+", "[b-f]+", "[ade]+", "[aceg]+"}
	for parts := 2; parts <= 4; parts++ {
		for trial := range 64 {
			pattern := ""
			for _, class := range classes[:parts] {
				if trial != 0 { // Start with disjoint classes, then allow overlaps.
					class = classes[rng.IntN(len(classes))]
				}
				pattern += class
			}
			dfa := NewCompositeSequenceDFA(parseRegexp(t, pattern))
			std := regexp.MustCompile(pattern)
			for range 32 {
				input := make([]byte, rng.IntN(48))
				for i := range input {
					input[i] = 'a' + byte(rng.IntN(8))
				}
				at := rng.IntN(len(input) + 1)
				want := std.FindIndex(input[at:])
				start, end, ok := dfa.SearchAt(input, at)
				if ok != (want != nil) || ok && (start != at+want[0] || end != at+want[1]) {
					t.Fatalf("%s SearchAt(%q, %d) = (%d, %d, %v), stdlib on suffix = %v",
						pattern, input, at, start, end, ok, want)
				}
			}
		}
	}
}

func TestCompositeSequenceDFA_Basic(t *testing.T) {
	tests := []struct {
		pattern string
		input   string
		want    bool
	}{
		// Basic patterns
		{"[a-z]+[0-9]+", "abc123", true},
		{"[a-z]+[0-9]+", "test456end", true},
		{"[a-z]+[0-9]+", "a1", true},
		{"[a-z]+[0-9]+", "123", false},
		{"[a-z]+[0-9]+", "abc", false},
		{"[a-z]+[0-9]+", "", false},

		// Mixed case
		{"[a-zA-Z]+[0-9]+", "ABC123", true},
		{"[a-zA-Z]+[0-9]+", "abc456", true},
		{"[a-zA-Z]+[0-9]+", "Test789", true},

		// Three parts
		{"[a-z]+[0-9]+[a-z]+", "abc123def", true},
		{"[a-z]+[0-9]+[a-z]+", "abc123", false},
		{"[a-z]+[0-9]+[a-z]+", "a1b", true},
	}

	for _, tt := range tests {
		t.Run(tt.pattern+"_"+tt.input, func(t *testing.T) {
			re, err := syntax.Parse(tt.pattern, syntax.Perl)
			if err != nil {
				t.Fatalf("Parse error: %v", err)
			}

			dfa := NewCompositeSequenceDFA(re)
			if dfa == nil {
				t.Fatalf("Failed to create CompositeSequenceDFA for %s", tt.pattern)
			}

			got := dfa.IsMatch([]byte(tt.input))
			if got != tt.want {
				t.Errorf("IsMatch(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestCompositeSequenceDFA_Search(t *testing.T) {
	re, _ := syntax.Parse("[a-z]+[0-9]+", syntax.Perl)
	dfa := NewCompositeSequenceDFA(re)

	tests := []struct {
		input     string
		wantStart int
		wantEnd   int
		wantOK    bool
	}{
		{"abc123", 0, 6, true},
		{"prefix abc123 suffix", 7, 13, true},
		{"123", -1, -1, false},
		{"", -1, -1, false},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			start, end, ok := dfa.Search([]byte(tt.input))
			if ok != tt.wantOK {
				t.Errorf("Search(%q).ok = %v, want %v", tt.input, ok, tt.wantOK)
			}
			if ok && (start != tt.wantStart || end != tt.wantEnd) {
				t.Errorf("Search(%q) = (%d, %d), want (%d, %d)",
					tt.input, start, end, tt.wantStart, tt.wantEnd)
			}
		})
	}
}

func TestCompositeSequenceDFA_OverlappingCharClasses(t *testing.T) {
	tests := []struct {
		pattern   string
		input     string
		wantMatch bool
		wantStart int
		wantEnd   int
	}{
		// \w includes [a-zA-Z0-9_], so \w+ and [0-9]+ overlap on digits
		{"[a-zA-Z0-9]+[0-9]+", "abc123", true, 0, 6},
		{"[a-zA-Z0-9]+[0-9]+", "123456", true, 0, 6},
		{"[a-zA-Z0-9]+[0-9]+", "a1", true, 0, 2},
		{"[a-zA-Z0-9]+[0-9]+", "abc", false, -1, -1}, // No digits for [0-9]+

		// Triple overlap: all three parts can match digits
		{"[0-9a-z]+[0-9]+[0-9a-z]+", "a1b", true, 0, 3},
		{"[0-9a-z]+[0-9]+[0-9a-z]+", "123", true, 0, 3},
		{"[a-k]+[l-v]+[aw-x]+[y-z]+", "alalwy", true, 2, 6},
		{"[a-k]+[k-u]+[v-z]+", "alkakv", true, 2, 6},

		// Embedded in text
		{"[a-zA-Z0-9]+[0-9]+", "prefix abc123 suffix", true, 7, 13},
		{"[a-zA-Z0-9]+[0-9]+", "test99end", true, 0, 6},
	}

	for _, tt := range tests {
		t.Run(tt.pattern+"_"+tt.input, func(t *testing.T) {
			re, err := syntax.Parse(tt.pattern, syntax.Perl)
			if err != nil {
				t.Fatalf("Parse error: %v", err)
			}

			dfa := NewCompositeSequenceDFA(re)
			if dfa == nil {
				t.Fatalf("Failed to create CompositeSequenceDFA for %s", tt.pattern)
			}

			// Test IsMatch
			gotMatch := dfa.IsMatch([]byte(tt.input))
			if gotMatch != tt.wantMatch {
				t.Errorf("IsMatch(%q) = %v, want %v", tt.input, gotMatch, tt.wantMatch)
			}

			// Test Search positions
			start, end, ok := dfa.Search([]byte(tt.input))
			if ok != tt.wantMatch {
				t.Errorf("Search(%q).ok = %v, want %v", tt.input, ok, tt.wantMatch)
			}
			if ok && (start != tt.wantStart || end != tt.wantEnd) {
				t.Errorf("Search(%q) = (%d, %d), want (%d, %d)",
					tt.input, start, end, tt.wantStart, tt.wantEnd)
			}
		})
	}
}

// Benchmark comparing CompositeSearcher vs CompositeSequenceDFA
func BenchmarkCompositeSequenceDFA(b *testing.B) {
	// Generate 1MB of test data
	var buf bytes.Buffer
	patterns := []string{
		"hello world ", "test123 ", "foo456bar ", "abc ", "xyz789 ",
		"quick brown fox ", "lazy dog ", "word42 ", "sample99text ",
	}
	for buf.Len() < 1024*1024 {
		for _, p := range patterns {
			buf.WriteString(p)
		}
	}
	input := buf.Bytes()

	b.Run("NonOverlap_CompositeSearcher", func(b *testing.B) {
		re, _ := syntax.Parse("[a-zA-Z]+[0-9]+", syntax.Perl)
		cs := NewCompositeSearcher(re)
		b.SetBytes(int64(len(input)))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			pos := 0
			for {
				_, end, ok := cs.SearchAt(input, pos)
				if !ok {
					break
				}
				pos = end
			}
		}
	})

	b.Run("NonOverlap_CompositeSequenceDFA", func(b *testing.B) {
		re, _ := syntax.Parse("[a-zA-Z]+[0-9]+", syntax.Perl)
		dfa := NewCompositeSequenceDFA(re)
		b.SetBytes(int64(len(input)))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			pos := 0
			for {
				_, end, ok := dfa.SearchAt(input, pos)
				if !ok {
					break
				}
				pos = end
			}
		}
	})

	b.Run("Overlap_CompositeSearcher", func(b *testing.B) {
		re, _ := syntax.Parse("[a-zA-Z0-9]+[0-9]+", syntax.Perl)
		cs := NewCompositeSearcher(re)
		b.SetBytes(int64(len(input)))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			pos := 0
			for {
				_, end, ok := cs.SearchAt(input, pos)
				if !ok {
					break
				}
				pos = end
			}
		}
	})

	b.Run("Overlap_CompositeSequenceDFA", func(b *testing.B) {
		re, _ := syntax.Parse("[a-zA-Z0-9]+[0-9]+", syntax.Perl)
		dfa := NewCompositeSequenceDFA(re)
		b.SetBytes(int64(len(input)))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			pos := 0
			for {
				_, end, ok := dfa.SearchAt(input, pos)
				if !ok {
					break
				}
				pos = end
			}
		}
	})
}

// Legacy benchmark
func BenchmarkCompositeSequenceDFA_Legacy(b *testing.B) {
	// Generate 1MB of test data
	var buf bytes.Buffer
	patterns := []string{
		"hello world ", "test123 ", "foo456bar ", "abc ", "xyz789 ",
		"quick brown fox ", "lazy dog ", "word42 ", "sample99text ",
	}
	for buf.Len() < 1024*1024 {
		for _, p := range patterns {
			buf.WriteString(p)
		}
	}
	input := buf.Bytes()

	b.Run("CompositeSearcher", func(b *testing.B) {
		re, _ := syntax.Parse("[a-zA-Z]+[0-9]+", syntax.Perl)
		cs := NewCompositeSearcher(re)
		b.SetBytes(int64(len(input)))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			pos := 0
			for {
				_, end, ok := cs.SearchAt(input, pos)
				if !ok {
					break
				}
				pos = end
			}
		}
	})

	b.Run("CompositeSequenceDFA", func(b *testing.B) {
		re, _ := syntax.Parse("[a-zA-Z]+[0-9]+", syntax.Perl)
		dfa := NewCompositeSequenceDFA(re)
		b.SetBytes(int64(len(input)))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			pos := 0
			for {
				_, end, ok := dfa.SearchAt(input, pos)
				if !ok {
					break
				}
				pos = end
			}
		}
	})
}
