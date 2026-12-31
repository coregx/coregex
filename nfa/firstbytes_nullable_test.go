package nfa

import (
	"regexp/syntax"
	"testing"
)

func TestExtractFirstBytes_NullableBranches(t *testing.T) {
	tests := []struct {
		name       string
		pattern    string
		wantNil    bool
		wantBytes  string
		wantUseful bool
	}{
		{
			name:       "begin text or literal followed by literal",
			pattern:    `^(\A|a)b`,
			wantBytes:  "ab",
			wantUseful: true,
		},
		{
			name:       "empty branch or literal followed by literal",
			pattern:    `^(a|)b`,
			wantBytes:  "ab",
			wantUseful: true,
		},
		{
			name:       "word boundary or literal followed by literal",
			pattern:    `^(\b|a)b`,
			wantBytes:  "ab",
			wantUseful: true,
		},
		{
			name:       "non-word boundary or literal followed by literal",
			pattern:    `^(\B|a)b`,
			wantBytes:  "ab",
			wantUseful: true,
		},
		{
			name:       "multiline end anchor or literal followed by newline",
			pattern:    `^(a|(?m)$)\nb`,
			wantBytes:  "a\n",
			wantUseful: true,
		},
		{
			name:       "chained nullable alternations",
			pattern:    `^(\A|a)(\b|b)c`,
			wantBytes:  "abc",
			wantUseful: true,
		},
		{
			name:       "plus of zero-width anchor followed by literal",
			pattern:    `^(\A)+b`,
			wantBytes:  "b",
			wantUseful: true,
		},
		{
			name:       "repeat min>=1 of zero-width anchor followed by literal",
			pattern:    `^(\A){2,}b`,
			wantBytes:  "b",
			wantUseful: true,
		},
		{
			name:    "nullable top-level alternation with end anchor",
			pattern: `^(a|$)`,
			wantNil: true,
		},
		{
			name:    "nullable top-level alternation with begin anchor",
			pattern: `^(\A|a)`,
			wantNil: true,
		},
		{
			name:    "nullable top-level alternation with empty branch",
			pattern: `^(a|)`,
			wantNil: true,
		},
		{
			name:    "anchors only",
			pattern: `^$`,
			wantNil: true,
		},
		{
			name:    "empty char class",
			pattern: `^[^\S\s]`,
			wantNil: true,
		},
		{
			name:    "empty char class after populated branch",
			pattern: `^(a|([^\S\s]))b`,
			wantNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			re, err := syntax.Parse(tt.pattern, syntax.Perl)
			if err != nil {
				t.Fatalf("syntax.Parse(%q) failed: %v", tt.pattern, err)
			}

			fb := ExtractFirstBytes(re)
			if tt.wantNil {
				if fb != nil {
					t.Errorf("ExtractFirstBytes(%q) = non-nil (count=%d, complete=%v), want nil",
						tt.pattern, fb.Count(), fb.IsComplete())
				}
				return
			}

			if fb == nil {
				t.Fatalf("ExtractFirstBytes(%q) = nil, want bytes %q", tt.pattern, tt.wantBytes)
			}
			if fb.IsUseful() != tt.wantUseful {
				t.Errorf("IsUseful() = %v, want %v", fb.IsUseful(), tt.wantUseful)
			}
			if fb.Count() != len(tt.wantBytes) {
				t.Errorf("Count() = %d, want %d", fb.Count(), len(tt.wantBytes))
			}
			for i := 0; i < len(tt.wantBytes); i++ {
				b := tt.wantBytes[i]
				if !fb.Contains(b) {
					t.Errorf("expected byte %q to be in FirstByteSet for %q", b, tt.pattern)
				}
			}
		})
	}
}
