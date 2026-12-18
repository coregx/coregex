package meta

import "testing"

// TestReverseLookGuards verifies that assertion-bearing patterns are not routed
// to reverse engines whose NFA drops the look, while the universal .* reverse
// strategies keep their fast paths.
func TestReverseLookGuards(t *testing.T) {
	notReverse := []string{
		`(?:\bfoo|\bbar).*`,
		`\bfoo|foo.*`,
		`�$`,
		`.$`,
		`[^a]$`,
		`[^\s]{2}\.txt`,
		`[^\s]\.txt`,
		`[^é]b$`,
		`[^é]+\.txt`,
		`(?s).+.+$`,
		`[^\s]+[^ ]+$`,
		`(?s).+[^\s]$`,
		`(?i)k[^\s]+`,
		`.*�\.txt`,
	}
	for _, p := range notReverse {
		engine, err := Compile(p)
		if err != nil {
			t.Fatalf("Compile(%q): %v", p, err)
		}
		if engine.reverseDFA != nil {
			t.Errorf("pattern %q: reverseDFA built for a pattern with a dropped look assertion", p)
		}
		switch engine.Strategy() {
		case UseReverseAnchored, UseReverseSuffix, UseReverseSuffixSet, UseReverseInner:
			t.Errorf("pattern %q selected reverse strategy %v", p, engine.Strategy())
		}
	}

	keep := []struct {
		pattern  string
		strategy Strategy
	}{
		{`.*@example\.com`, UseReverseSuffix},
		{`.*\.(txt|log|md)`, UseReverseSuffixSet},
		{`(?m)^/.*\.php`, UseMultilineReverseSuffix},
		{`.*error.*`, UseReverseInner},
		{`.+\.log`, UseReverseSuffix},
		{`[^\s]+\.txt`, UseReverseSuffix},
	}
	for _, tt := range keep {
		engine, err := Compile(tt.pattern)
		if err != nil {
			t.Fatalf("Compile(%q): %v", tt.pattern, err)
		}
		if engine.Strategy() != tt.strategy {
			t.Errorf("pattern %q: strategy = %v, want %v", tt.pattern, engine.Strategy(), tt.strategy)
		}
	}

	// Byte-complete class repetitions bounded by rune-boundary delimiters may
	// keep the bidirectional UseDFA path (reverseDFA built).
	dfaKeep := []string{
		`/api/[^ "]+`,
		`POST [^ ]* HTTP`,
		`password=[^&\s"]+`,
		`token=[^&\s"]+|api[_-]?key=[^&\s"]+`,
		`session[_-]?id=[^&\s"]+`,
	}
	for _, p := range dfaKeep {
		engine, err := Compile(p)
		if err != nil {
			t.Fatalf("Compile(%q): %v", p, err)
		}
		if engine.Strategy() != UseDFA {
			t.Errorf("pattern %q: strategy = %v, want UseDFA", p, engine.Strategy())
		}
		if engine.reverseDFA == nil {
			t.Errorf("pattern %q: reverseDFA is nil for a byte-complete class bounded by ASCII literals", p)
		}
	}
}
