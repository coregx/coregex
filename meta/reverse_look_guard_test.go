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
		`[^\s]+\.txt`,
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
}
