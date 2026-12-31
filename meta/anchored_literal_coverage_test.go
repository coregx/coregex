package meta

// Tests for anchored literal detection and matching,
// including Unicode encoding and char class tables.

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"

	"github.com/coregx/coregex/nfa"
)

func TestAnchoredLiteralUnicode(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		input   string
		want    bool
	}{
		// 2-byte UTF-8: Cyrillic (U+0400-U+04FF)
		{"cyrillic_match", `^/.*фото\.jpg$`, "/path/to/фото.jpg", true},
		{"cyrillic_nomatch", `^/.*фото\.jpg$`, "/path/to/photo.jpg", false},
		// 3-byte UTF-8: CJK (U+4E00-U+9FFF)
		{"cjk_match", `^.*文件\.txt$`, "some文件.txt", true},
		{"cjk_nomatch", `^.*文件\.txt$`, "somefile.txt", false},
		// Mixed ASCII and Unicode
		{"mixed_match", `^.*данные$`, "test данные", true},
		{"mixed_nomatch", `^.*данные$`, "test data", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine, err := Compile(tt.pattern)
			if err != nil {
				t.Fatal(err)
			}

			got := engine.IsMatch([]byte(tt.input))
			if got != tt.want {
				t.Errorf("IsMatch(%q) = %v, want %v", tt.input, got, tt.want)
			}

			re := regexp.MustCompile(tt.pattern)
			stdGot := re.MatchString(tt.input)
			if got != stdGot {
				t.Errorf("stdlib mismatch: ours=%v, stdlib=%v", got, stdGot)
			}
		})
	}
}

func TestExtractLiteralUTF8(t *testing.T) {
	tests := []struct {
		name     string
		r        rune
		wantLen  int
		wantByte byte // first byte
	}{
		// 1-byte: ASCII
		{"ascii_a", 'a', 1, 'a'},
		{"ascii_zero", 0, 1, 0},
		{"ascii_max", 0x7F, 1, 0x7F},
		// 2-byte: U+0080-U+07FF
		{"two_byte_min", 0x80, 2, 0xC2},
		{"cyrillic", 0x0444, 2, 0xD1},
		{"two_byte_max", 0x07FF, 2, 0xDF},
		// 3-byte: U+0800-U+FFFF
		{"cjk", 0x6587, 3, 0xE6},
		{"three_byte_max", 0xFFFF, 3, 0xEF},
		// 4-byte: U+10000-U+10FFFF
		{"emoji", 0x1F600, 4, 0xF0},
		{"four_byte_max", 0x10FFFF, 4, 0xF4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := extractLiteral(&syntax.Regexp{Op: syntax.OpLiteral, Rune: []rune{tt.r}})
			if len(buf) != tt.wantLen {
				t.Fatalf("extractLiteral(%U) length = %d, want %d", tt.r, len(buf), tt.wantLen)
			}
			if buf[0] != tt.wantByte {
				t.Errorf("extractLiteral(%U) first byte = 0x%02X, want 0x%02X", tt.r, buf[0], tt.wantByte)
			}

			// Verify round-trip
			decoded := decodeUTF8(buf)
			if decoded != tt.r {
				t.Errorf("round-trip: encoded %U, decoded %U", tt.r, decoded)
			}
		})
	}
}

func TestAnchoredLiteral_CharClassBridge(t *testing.T) {
	// Patterns like ^prefix[charclass]+suffix$ exercise isCharClassPlus
	patterns := []struct {
		name    string
		pattern string
		input   string
		want    bool
	}{
		{"word_bridge", `^/[\w-]+\.php$`, "/hello-world.php", true},
		{"word_bridge_no_match", `^/[\w-]+\.php$`, "/hello world.php", false},
		{"digit_bridge", `^v[\d]+\.[\d]+$`, "v1.0", true},
		{"digit_bridge_no_match", `^v[\d]+\.[\d]+$`, "version1.0", false},
		{"alpha_bridge", `^[a-zA-Z]+\d+$`, "abc123", true},
	}

	for _, tt := range patterns {
		t.Run(tt.name, func(t *testing.T) {
			engine, err := Compile(tt.pattern)
			if err != nil {
				t.Fatal(err)
			}

			re := regexp.MustCompile(tt.pattern)
			got := engine.IsMatch([]byte(tt.input))
			std := re.MatchString(tt.input)
			if got != std {
				t.Errorf("IsMatch(%q) = %v, stdlib = %v (strategy=%s)",
					tt.input, got, std, engine.Strategy())
			}
		})
	}
}

func TestBuildCharClassTable_Branches(t *testing.T) {
	// Non-charclass
	t.Run("non_charclass", func(t *testing.T) {
		re := &syntax.Regexp{Op: syntax.OpLiteral, Rune: []rune{'a'}}
		got := buildCharClassTable(re)
		if got != nil {
			t.Error("expected nil for non-charclass")
		}
	})

	for _, ranges := range [][]rune{
		{0x7F, 0x80}, {0x80, 0xFF}, {250, 260}, {0x100, 0x200}, {'a', 'z', '中', '文'},
	} {
		re := &syntax.Regexp{Op: syntax.OpCharClass, Rune: ranges}
		if got := buildCharClassTable(re); got != nil {
			t.Errorf("expected non-ASCII ranges %U to be rejected", ranges)
		}
	}
}

func TestDetectAnchoredLiteral_Branches(t *testing.T) {
	// Pattern with charclass bridge: ^.*[a-z]+world$
	t.Run("charclass_bridge", func(t *testing.T) {
		re, err := syntax.Parse(`^.*[a-z]+world$`, syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		info := DetectAnchoredLiteral(re)
		if info != nil {
			t.Logf("Detected: prefix=%q suffix=%q minLen=%d", info.Prefix, info.Suffix, info.MinLength)
		}
	})

	// Non-concat pattern
	t.Run("non_concat", func(t *testing.T) {
		re := &syntax.Regexp{Op: syntax.OpLiteral, Rune: []rune{'a'}}
		info := DetectAnchoredLiteral(re)
		if info != nil {
			t.Error("expected nil for non-concat")
		}
	})

	// Too few subs
	t.Run("too_few_subs", func(t *testing.T) {
		re := &syntax.Regexp{
			Op: syntax.OpConcat,
			Sub: []*syntax.Regexp{
				{Op: syntax.OpBeginText},
				{Op: syntax.OpEndText},
			},
		}
		info := DetectAnchoredLiteral(re)
		if info != nil {
			t.Error("expected nil for too few subs")
		}
	})

	// Pattern with prefix: ^prefix.*suffix$
	t.Run("with_prefix", func(t *testing.T) {
		re, err := syntax.Parse(`^prefix.*suffix$`, syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		info := DetectAnchoredLiteral(re)
		if info != nil {
			t.Logf("Detected: prefix=%q suffix=%q minLen=%d", info.Prefix, info.Suffix, info.MinLength)
			if string(info.Prefix) != "prefix" {
				t.Errorf("prefix = %q, want 'prefix'", info.Prefix)
			}
			if string(info.Suffix) != "suffix" {
				t.Errorf("suffix = %q, want 'suffix'", info.Suffix)
			}
		}
	})
}

func TestAnchoredLiteralFallback(t *testing.T) {
	patterns := []string{
		`(?m)^foo.*bar$`, `(?m)\Afoo.*bar$`, `(?m)^foo.*bar\z`,
		`(?i)^foo.*bar$`, `^(?i:foo).*bar$`, `^foo.*(?i:bar)$`,
		`^\x{D800}.*a$`, `^a.*\x{DFFF}$`,
		`^\x{FFFD}.*a$`, `^a.*\x{FFFD}$`, `^a.*[\p{L}]+b$`, `^a.*[é]+b$`,
		`^a.*[^x]+b$`, `^a.*[^\s]+b$`, `^a.*[\x80-\xff]+b$`, `^a.*(?i:[a-z]+)b$`,
		`^(foo).*bar$`, `^foo(.*)bar$`, `^foo.*(bar)$`, `^foo.*([a-z]+)bar$`,
		`^foo.{1,}bar$`, `^foo.*[a-z]{1,}bar$`, `^.*foo.*bar$`, `^a?.*suffix$`,
	}
	for _, pattern := range patterns {
		t.Run(pattern, func(t *testing.T) {
			re, err := syntax.Parse(pattern, syntax.Perl)
			if err != nil {
				t.Fatal(err)
			}
			if info := DetectAnchoredLiteral(re); info != nil {
				t.Errorf("unexpected detection: %+v", info)
			}
			engine, err := Compile(pattern)
			if err != nil {
				t.Fatal(err)
			}
			if engine.Strategy() == UseAnchoredLiteral {
				t.Error("expected fallback from UseAnchoredLiteral")
			}
		})
	}
}

func TestAnchoredLiteralWildcardSplits(t *testing.T) {
	tests := []struct {
		pattern string
		dotall  bool
	}{
		{`^é.*ÿ$`, false},
		{`^é.+ÿ$`, false},
		{`^é.*[\s]+ÿ$`, false},
		{`^é.+[\s]+ÿ$`, false},
		{`^é.*[\w-]+ÿ$`, false},
		{`^é.+[\w-]+ÿ$`, false},
		{`(?s)^é.*[\s]+ÿ$`, true},
		{`^é(?s:.+)[\s]+ÿ$`, true},
		{`(?s)^é(?-s:.*)[\s]+ÿ$`, false},
		{`(?m)\Aé.*\d+ÿ\z`, false},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			re, err := syntax.Parse(tt.pattern, syntax.Perl)
			if err != nil {
				t.Fatal(err)
			}
			info := DetectAnchoredLiteral(re)
			if info == nil || info.WildcardDotall != tt.dotall {
				t.Fatalf("expected detection with dotall=%t, got %+v", tt.dotall, info)
			}
			if string(info.Prefix) != "é" || string(info.Suffix) != "ÿ" ||
				info.MinLength != 4+info.WildcardMin+info.CharClassMin {
				t.Fatalf("incorrect UTF-8 literals or bounds: %+v", info)
			}
			checkAnchoredLiteralSplits(t, regexp.MustCompile(tt.pattern), info)
		})
	}
}

// Enumerate short middles with the newline on either side of each possible
// split. Empty pieces include all inputs shorter than three runes.
func checkAnchoredLiteralSplits(t *testing.T, std *regexp.Regexp, info *AnchoredLiteralInfo) {
	t.Helper()
	pieces := []string{"", "x", "0", " ", "\n", "界", "\x80", "\xff"}
	for _, first := range pieces {
		for _, second := range pieces {
			for _, third := range pieces {
				input := []byte("é" + first + second + third + "ÿ")
				if got, want := MatchAnchoredLiteral(input, info), std.Match(input); got != want {
					t.Fatalf("MatchAnchoredLiteral(%q) = %t, stdlib = %t", input, got, want)
				}
			}
		}
	}
}

func TestMatchAnchoredLiteralAllocs(t *testing.T) {
	re, err := syntax.Parse(`^a.+[\s]+b$`, syntax.Perl)
	if err != nil {
		t.Fatal(err)
	}
	info := DetectAnchoredLiteral(re)
	input := []byte("a" + strings.Repeat("界", 1024) + "\n\tb")
	if info == nil || !MatchAnchoredLiteral(input, info) {
		t.Fatal("expected an anchored match")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		MatchAnchoredLiteral(input, info)
	}); allocs != 0 {
		t.Errorf("MatchAnchoredLiteral allocated %g times per call", allocs)
	}
}

func TestAnchoredLiteralOffsets(t *testing.T) {
	tests := []struct {
		pattern  string
		input    string
		strategy Strategy
	}{
		{`^é.+[\s]+ÿ$`, "é\x80\n\nÿ", UseAnchoredLiteral},
		{`^é.+[\s]+ÿ$`, "é\n\nÿ", UseAnchoredLiteral},
		{`(?s)^foo.*bar$`, "foo\nbar", UseAnchoredLiteral},
		{`^/.*[\w-]+\.php$`, "/\n/a.php", UseAnchoredLiteral},
		{`(?i)^a.*b$`, "a" + strings.Repeat("x", 4096) + "界B", UseBoundedBacktracker},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			engine, err := Compile(tt.pattern)
			if err != nil {
				t.Fatal(err)
			}
			if engine.Strategy() != tt.strategy {
				t.Fatalf("strategy = %s, want %s", engine.Strategy(), tt.strategy)
			}
			input := []byte(tt.input)
			match := regexp.MustCompile(tt.pattern).Match(input)
			for _, at := range []int{0, 1, len(input), len(input) + 1} {
				want := at == 0 && match
				m := engine.FindAt(input, at)
				if (m != nil) != want || m != nil && (m.Start() != 0 || m.End() != len(input)) {
					t.Errorf("FindAt(%d) = %v, want full match=%t", at, m, want)
				}
				start, end, found := engine.FindIndicesAt(input, at)
				if found != want || found && (start != 0 || end != len(input)) {
					t.Errorf("FindIndicesAt(%d) = (%d,%d,%t), want full match=%t", at, start, end, found, want)
				}
				if got := engine.FindSubmatchAt(input, at); (got != nil) != want {
					t.Errorf("FindSubmatchAt(%d) = %v, want match=%t", at, got, want)
				}
			}
		})
	}
}

func TestMatchAnchoredLiteral_PrefixTooShort(t *testing.T) {
	// Create an AnchoredLiteralInfo with a long prefix
	info := &AnchoredLiteralInfo{
		Prefix:    []byte("longprefix"),
		Suffix:    []byte("end"),
		MinLength: 13,
	}

	// Input shorter than prefix
	got := MatchAnchoredLiteral([]byte("lp"), info)
	if got {
		t.Error("expected false: input shorter than prefix")
	}

	// Input shorter than MinLength
	got2 := MatchAnchoredLiteral([]byte("short"), info)
	if got2 {
		t.Error("expected false: input shorter than MinLength")
	}
}

func TestAnchoredLiteralFallbackWindow(t *testing.T) {
	// Keep the visited table small so the input exceeds the backtracker's
	// capacity. The end of a search window must never satisfy the $ anchor.
	const pattern = `^a.*[^x]+b$`
	e, err := Compile(pattern)
	if err != nil {
		t.Fatal(err)
	}
	e.boundedBacktracker = nfa.NewBoundedBacktrackerSmall(e.pikevmNFA())
	window := e.boundedBacktracker.MaxInputSize()
	input := []byte("a界" + strings.Repeat("y", window-len("a界b")) + "bx")
	if got, want := e.Count(input, -1), len(regexp.MustCompile(pattern).FindAllIndex(input, -1)); got != want {
		t.Fatalf("Count = %d, stdlib = %d", got, want)
	}
}
