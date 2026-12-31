package coregex

import (
	"bytes"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestFindSubmatch_DifferentialMatrix(t *testing.T) {
	ginAnchored := `^\[GIN\] (?P<ts>\d{4}/\d{2}/\d{2} - \d{2}:\d{2}:\d{2}) \|\s*(?P<status>\d{3})\s*\|\s*(?P<latency>[^|]+?)\s*\|\s*(?P<ip>[^|]+?)\s*\|\s*(?P<method>\S+)\s+"(?P<path>[^"]+)"$`
	ginUnanchored := `\[GIN\] (?P<ts>\d{4}/\d{2}/\d{2} - \d{2}:\d{2}:\d{2}) \|\s*(?P<status>\d{3})\s*\|\s*(?P<latency>[^|]+?)\s*\|\s*(?P<ip>[^|]+?)\s*\|\s*(?P<method>\S+)\s+"(?P<path>[^"]+)"`
	ginSample := `[GIN] 2026/12/31 - 10:15:30 | 200 |     1.2345ms |       127.0.0.1 | GET      "/api/v1/health"`
	ginPrefixed := `level=info msg=` + ginSample + ` extra=1`
	kvPattern := `(?P<key>[a-zA-Z_][a-zA-Z0-9_]*)=(?P<val>"[^"]*"|\S+)`
	kvSample := `ts=2026-12-31T10:15:30Z level=info service="edge-gateway" status=200 latency=1.2ms`
	manyGroups := `(a)(b)(c)(d)(e)(f)(g)(h)(i)(j)(k)(l)(m)(n)(o)(p)(q)(r)`

	cases := []struct {
		name    string
		pattern string
		inputs  []string
		repl    string
	}{
		{
			name:    "literal_no_captures",
			pattern: `hello`,
			inputs:  []string{"hello", "say hello world hello", "nope", ""},
			repl:    "[$0]",
		},
		{
			name:    "long_literal_over_64_bytes",
			pattern: strings.Repeat("a", 65),
			inputs:  []string{strings.Repeat("a", 64), strings.Repeat("a", 65), strings.Repeat("a", 70)},
			repl:    "[$0]",
		},
		{
			name:    "long_literal_alt_teddy_over_64_bytes",
			pattern: strings.Repeat("a", 65) + "|bbb",
			inputs:  []string{strings.Repeat("a", 64), strings.Repeat("a", 65), "bbb", "bb"},
			repl:    "[$0]",
		},
		{
			name:    "cross_product_overflow_skip_safety",
			pattern: `(\d\d[0-2])`,
			inputs:  []string{"990", "000", "992", "999"},
			repl:    "[$1]",
		},
		{
			name:    "anchored_alt_empty_end_anchor",
			pattern: `^(a|$)`,
			inputs:  []string{"", "a", "b"},
			repl:    "[$1]",
		},
		{
			name:    "anchored_alt_empty_begin_anchor",
			pattern: `^(\A|a)b`,
			inputs:  []string{"b", "ab", "c"},
			repl:    "[$1]",
		},
		{
			name:    "multiline_alt_unanchored_branch",
			pattern: `(?m)(^foo|bar)`,
			inputs:  []string{"xbar", "xfoo", "foo", "\nfoo", "xbaz"},
			repl:    "[$1]",
		},
		{
			name:    "non_word_boundary_multibyte_utf8",
			pattern: `(\B)`,
			inputs:  []string{"aéa", "aa", "éé"},
			repl:    "<$0>",
		},
		{
			name:    "email_captures",
			pattern: `(\w+)@(\w+)\.(\w+)`,
			inputs: []string{
				"user@example.com",
				"contact user@example.com and admin@test.org",
				strings.Repeat("a", 80) + "@" + strings.Repeat("b", 80) + ".com",
				"no email here",
			},
			repl: "$1_at_$2_dot_$3",
		},
		{
			name:    "issue177_anchored_alt",
			pattern: `^(\d+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{32})`,
			inputs: []string{
				"1234567890 rest",
				"550e8400-e29b-41d4-a716-446655440000 rest",
				"0123456789abcdef0123456789abcdef",
				"zzzzz no match",
				"",
			},
			repl: "<$1>",
		},
		{
			name:    "issue177_anchored_short_alt",
			pattern: `^(a|bc)`,
			inputs:  []string{"a", "bc", "axyz", "bcz", "xyz", ""},
			repl:    "($1)",
		},
		{
			name:    "issue176_priority_non_regression",
			pattern: `c?[[:alpha:]]{2}`,
			inputs:  []string{" abccBy ", "cxy", "ab", "a"},
			repl:    "[$0]",
		},
		{
			name:    "lazy_quantifier_boundary",
			pattern: `[[:alpha:]]+?ab`,
			inputs:  []string{"xxabxxab", "aab", "ab", "zzz"},
			repl:    "[$0]",
		},
		{
			name:    "leftmost_first_vs_longest",
			pattern: `(a|ab)`,
			inputs:  []string{"ab", "a", "xab", "b"},
			repl:    "[$1]",
		},
		{
			name:    "lazy_plus",
			pattern: `(a+?)`,
			inputs:  []string{"aaaa", "baaa", "bbb"},
			repl:    "[$1]",
		},
		{
			name:    "anchored_lazy_plus",
			pattern: `^(a+?)`,
			inputs:  []string{"aaaa", "baaa"},
			repl:    "[$1]",
		},
		{
			name:    "onepass_empty_first_alt",
			pattern: `^(x(?:|y))`,
			inputs:  []string{"xy", "x", "xz", "y"},
			repl:    "[$1]",
		},
		{
			name:    "onepass_partial_optional_fallback",
			pattern: `^(a)(bc)?`,
			inputs:  []string{"abc", "abX", "aX", "a", "X"},
			repl:    "[$1|$2]",
		},
		{
			name:    "onepass_conflicting_slot_paths",
			pattern: `^(?:a|()a)`,
			inputs:  []string{"a", "ab", "b"},
			repl:    "[$1]",
		},
		{
			name:    "onepass_loop_retained_inner_capture",
			pattern: `^((a)|b)*`,
			inputs:  []string{"ab", "abb", "ba", ""},
			repl:    "[$1:$2]",
		},
		{
			name:    "optional_groups",
			pattern: `(a)?(b)`,
			inputs:  []string{"b", "ab", "bab", "c"},
			repl:    "[$1,$2]",
		},
		{
			name:    "nested_repeated_optional_group",
			pattern: `((a)?b)+`,
			inputs:  []string{"b", "ab", "abb", "bab", "x"},
			repl:    "[$1,$2]",
		},
		{
			name:    "empty_groups",
			pattern: `()()`,
			inputs:  []string{"", "ab"},
			repl:    "[$1$2]",
		},
		{
			name:    "zero_repeat_group",
			pattern: `(a){0}`,
			inputs:  []string{"", "aaa"},
			repl:    "[$1]",
		},
		{
			name:    "end_anchor_group",
			pattern: `(foo)$`,
			inputs:  []string{"foo", "foo bar foo", "foobar"},
			repl:    "[$1]",
		},
		{
			name:    "multiline_empty_line_group",
			pattern: `(?m)^(a*)$`,
			inputs:  []string{"", "aa\n\nbb\na", "a\nb\n"},
			repl:    "[$1]",
		},
		{
			name:    "dot_invalid_utf8",
			pattern: `(.)`,
			inputs:  []string{"a\xffb", "\x80\xc0", "é\xff"},
			repl:    "[$1]",
		},
		{
			name:    "fffd_capture",
			pattern: "(\uFFFD)",
			inputs:  []string{"a\xffb", "a\xef\xbf\xbdb", "abc"},
			repl:    "[R]",
		},
		{
			name:    "fffd_literal_no_capture",
			pattern: "\uFFFD",
			inputs:  []string{"a\xffb", "a\xef\xbf\xbdb", "\xff", "abc"},
			repl:    "[R]",
		},
		{
			name:    "fffd_prefix_literal_capture",
			pattern: "\uFFFD(foo)",
			inputs:  []string{"x\xfffoo", "x\xef\xbf\xbdfoo", "xfoo"},
			repl:    "[$1]",
		},
		{
			name:    "lazy_dot_end",
			pattern: `(.*?)END`,
			inputs:  []string{"firstENDsecondEND", "END", "no end"},
			repl:    "<$1>",
		},
		{
			name:    "named_optional_groups",
			pattern: `(?P<x>a)?(?P<y>b)`,
			inputs:  []string{"b", "ab", "xby"},
			repl:    "${x}:${y}",
		},
		{
			name:    "more_than_16_groups_heap_fallback",
			pattern: manyGroups,
			inputs:  []string{"abcdefghijklmnopqr", "xxabcdefghijklmnopqrzz", "abc"},
			repl:    "$1-$18",
		},
		{
			name:    "word_boundary_prefix_skip",
			pattern: `(\bfoo)(\d+)?`,
			inputs:  []string{"xfoo123 foo456 bar foo", "foo", "xfoo"},
			repl:    "[$1:$2]",
		},
		{
			name:    "non_word_boundary_capture",
			pattern: `(a)\B`,
			inputs:  []string{"aa", "a", "ab a"},
			repl:    "[$1]",
		},
		{
			name:    "gin_anchored",
			pattern: ginAnchored,
			inputs:  []string{ginSample, ginPrefixed, "not a gin log"},
			repl:    "${method}:${path}:${status}",
		},
		{
			name:    "gin_unanchored",
			pattern: ginUnanchored,
			inputs:  []string{ginSample, ginPrefixed, "not a gin log"},
			repl:    "${method}:${path}:${status}",
		},
		{
			name:    "log_kv",
			pattern: kvPattern,
			inputs:  []string{kvSample, "no kv here", ""},
			repl:    "${key}->${val}",
		},
	}

	for _, longest := range []bool{false, true} {
		mode := "leftmost-first"
		if longest {
			mode = "longest"
		}
		t.Run(mode, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					stdRe := regexp.MustCompile(tc.pattern)
					cgRe := MustCompile(tc.pattern)
					if longest {
						stdRe.Longest()
						cgRe.Longest()
					}

					for _, input := range tc.inputs {
						b := []byte(input)

						// FindSubmatchIndex & FindStringSubmatchIndex
						wantIdx := stdRe.FindSubmatchIndex(b)
						gotIdx := cgRe.FindSubmatchIndex(b)
						if !reflect.DeepEqual(gotIdx, wantIdx) {
							t.Errorf("FindSubmatchIndex(%q, %q) = %v, stdlib = %v", tc.pattern, input, gotIdx, wantIdx)
						}
						gotStrIdx := cgRe.FindStringSubmatchIndex(input)
						if !reflect.DeepEqual(gotStrIdx, wantIdx) {
							t.Errorf("FindStringSubmatchIndex(%q, %q) = %v, stdlib = %v", tc.pattern, input, gotStrIdx, wantIdx)
						}

						// FindSubmatch & FindStringSubmatch
						wantSub := stdRe.FindSubmatch(b)
						gotSub := cgRe.FindSubmatch(b)
						if !equalByteSlices(gotSub, wantSub) {
							t.Errorf("FindSubmatch(%q, %q) = %v, stdlib = %v", tc.pattern, input, toStringSlice(gotSub), toStringSlice(wantSub))
						}
						wantStrSub := stdRe.FindStringSubmatch(input)
						gotStrSub := cgRe.FindStringSubmatch(input)
						if !reflect.DeepEqual(gotStrSub, wantStrSub) {
							t.Errorf("FindStringSubmatch(%q, %q) = %v, stdlib = %v", tc.pattern, input, gotStrSub, wantStrSub)
						}

						// FindAll*Submatch*
						wantAllIdx := stdRe.FindAllSubmatchIndex(b, -1)
						gotAllIdx := cgRe.FindAllSubmatchIndex(b, -1)
						if !reflect.DeepEqual(gotAllIdx, wantAllIdx) {
							t.Errorf("FindAllSubmatchIndex(%q, %q) = %v, stdlib = %v", tc.pattern, input, gotAllIdx, wantAllIdx)
						}

						wantAllStr := stdRe.FindAllStringSubmatch(input, -1)
						gotAllStr := cgRe.FindAllStringSubmatch(input, -1)
						if !reflect.DeepEqual(gotAllStr, wantAllStr) {
							t.Errorf("FindAllStringSubmatch(%q, %q) = %v, stdlib = %v", tc.pattern, input, gotAllStr, wantAllStr)
						}

						wantAllBytes := stdRe.FindAllSubmatch(b, -1)
						gotAllBytes := cgRe.FindAllSubmatch(b, -1)
						if !equalNestedByteSlices(gotAllBytes, wantAllBytes) {
							t.Errorf("FindAllSubmatch(%q, %q) mismatch", tc.pattern, input)
						}

						// Limited FindAll (n=0, n=1, n=2) across all four FindAll*Submatch* APIs
						for _, lim := range []int{0, 1, 2} {
							if got, want := cgRe.FindAllStringSubmatchIndex(input, lim), stdRe.FindAllStringSubmatchIndex(input, lim); !reflect.DeepEqual(got, want) {
								t.Errorf("FindAllStringSubmatchIndex(%q, %q, %d) = %v, stdlib = %v", tc.pattern, input, lim, got, want)
							}
							if got, want := cgRe.FindAllSubmatchIndex(b, lim), stdRe.FindAllSubmatchIndex(b, lim); !reflect.DeepEqual(got, want) {
								t.Errorf("FindAllSubmatchIndex(%q, %q, %d) = %v, stdlib = %v", tc.pattern, input, lim, got, want)
							}
							if got, want := cgRe.FindAllStringSubmatch(input, lim), stdRe.FindAllStringSubmatch(input, lim); !reflect.DeepEqual(got, want) {
								t.Errorf("FindAllStringSubmatch(%q, %q, %d) = %v, stdlib = %v", tc.pattern, input, lim, got, want)
							}
							if got, want := cgRe.FindAllSubmatch(b, lim), stdRe.FindAllSubmatch(b, lim); !equalNestedByteSlices(got, want) {
								t.Errorf("FindAllSubmatch(%q, %q, %d) mismatch", tc.pattern, input, lim)
							}
						}

						// ReplaceAll & ReplaceAllString
						wantRepl := stdRe.ReplaceAll(b, []byte(tc.repl))
						gotRepl := cgRe.ReplaceAll(b, []byte(tc.repl))
						if !bytes.Equal(gotRepl, wantRepl) || (gotRepl == nil) != (wantRepl == nil) {
							t.Errorf("ReplaceAll(%q, %q, %q) = %#v, stdlib = %#v", tc.pattern, input, tc.repl, gotRepl, wantRepl)
						}
						wantReplStr := stdRe.ReplaceAllString(input, tc.repl)
						gotReplStr := cgRe.ReplaceAllString(input, tc.repl)
						if gotReplStr != wantReplStr {
							t.Errorf("ReplaceAllString(%q, %q, %q) = %q, stdlib = %q", tc.pattern, input, tc.repl, gotReplStr, wantReplStr)
						}
					}
				})
			}
		})
	}

	// Nil vs empty byte slice parity with Go stdlib ReplaceAll (both $ and literal paths).
	t.Run("replace_nil_empty_parity", func(t *testing.T) {
		r1 := MustCompile("a")
		s1 := regexp.MustCompile("a")
		for _, tc := range []struct {
			src  []byte
			repl []byte
		}{
			{nil, []byte("$0")},
			{[]byte{}, []byte("$0")},
			{[]byte("a"), []byte("$2")},
			{[]byte("b"), []byte("$0")},
			{nil, []byte("x")},
			{[]byte{}, []byte("x")},
			{[]byte("a"), nil},
			{[]byte("a"), []byte{}},
		} {
			got := r1.ReplaceAll(tc.src, tc.repl)
			want := s1.ReplaceAll(tc.src, tc.repl)
			if !bytes.Equal(got, want) || (got == nil) != (want == nil) {
				t.Errorf("ReplaceAll(%#v, %q) = %#v, stdlib = %#v", tc.src, tc.repl, got, want)
			}
		}
	})

	// Regression for P0-A: MatchString must also respect mixed multiline alternations.
	t.Run("multiline_alt_match_string_parity", func(t *testing.T) {
		r := MustCompile(`(?m)(^foo|bar)`)
		s := regexp.MustCompile(`(?m)(^foo|bar)`)
		for _, in := range []string{"xbar", "xfoo", "foo", "\nfoo", "xbaz"} {
			if got, want := r.MatchString(in), s.MatchString(in); got != want {
				t.Errorf("MatchString(%q) = %v, stdlib = %v", in, got, want)
			}
		}
	})

	// Regression for P0-C: MaxLiterals=2 with ([abc]de) must not drop "cde".
	t.Run("max_literals_partial_coverage_submatch", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxLiterals = 2
		r, err := CompileWithConfig(`([abc]de)`, cfg)
		if err != nil {
			t.Fatalf("CompileWithConfig: %v", err)
		}
		got := r.FindStringSubmatchIndex("cde")
		want := regexp.MustCompile(`([abc]de)`).FindStringSubmatchIndex("cde")
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("FindStringSubmatchIndex(\"cde\") = %v, want %v", got, want)
		}
	})
}

func TestFindSubmatch_Allocations(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		match   string
		noMatch string
	}{
		{
			name:    "literal",
			pattern: `hello`,
			match:   "say hello world",
			noMatch: "nothing here",
		},
		{
			name:    "email",
			pattern: `(\w+)@(\w+)\.(\w+)`,
			match:   "contact user@example.com now",
			noMatch: "no email address here",
		},
		{
			name:    "anchored_alt",
			pattern: `^(\d+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{32})`,
			match:   "1234567890 trailing",
			noMatch: "zzzzz no match",
		},
		{
			name:    "anchored_short_alt",
			pattern: `^(a|bc)`,
			match:   "bc trailing",
			noMatch: "xyz",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			re := MustCompile(tc.pattern)
			matchBytes := []byte(tc.match)
			noMatchBytes := []byte(tc.noMatch)

			// Warm up lazy SearchState pool.
			_ = re.FindSubmatchIndex(matchBytes)
			_ = re.FindStringSubmatch(tc.match)

			if a := testing.AllocsPerRun(100, func() {
				if re.FindSubmatchIndex(matchBytes) == nil {
					t.Fatal("expected match")
				}
			}); a > 1 {
				t.Errorf("FindSubmatchIndex match allocs = %v, want <= 1", a)
			}

			if a := testing.AllocsPerRun(100, func() {
				if re.FindSubmatchIndex(noMatchBytes) != nil {
					t.Fatal("expected no match")
				}
			}); a != 0 {
				t.Errorf("FindSubmatchIndex no-match allocs = %v, want 0", a)
			}

			if a := testing.AllocsPerRun(100, func() {
				if re.FindStringSubmatch(tc.match) == nil {
					t.Fatal("expected match")
				}
			}); a > 1 {
				t.Errorf("FindStringSubmatch match allocs = %v, want <= 1", a)
			}

			if a := testing.AllocsPerRun(100, func() {
				if re.FindStringSubmatch(tc.noMatch) != nil {
					t.Fatal("expected no match")
				}
			}); a != 0 {
				t.Errorf("FindStringSubmatch no-match allocs = %v, want 0", a)
			}

			if a := testing.AllocsPerRun(100, func() {
				if re.FindSubmatch(matchBytes) == nil {
					t.Fatal("expected match")
				}
			}); a > 1 {
				t.Errorf("FindSubmatch match allocs = %v, want <= 1", a)
			}

			if a := testing.AllocsPerRun(100, func() {
				if got := re.ReplaceAllString(tc.noMatch, "[$0]"); got != tc.noMatch {
					t.Fatalf("unexpected replace: %q", got)
				}
			}); a != 0 {
				t.Errorf("ReplaceAllString no-match allocs = %v, want 0", a)
			}
		})
	}
}

func BenchmarkSubmatch_Issue177(b *testing.B) {
	ginSample := `[GIN] 2026/12/31 - 10:15:30 | 200 |     1.2345ms |       127.0.0.1 | GET      "/api/v1/health"`
	ginPrefixed := `2026-12-31T10:15:30Z INFO server ` + ginSample
	kvSample := `ts=2026-12-31T10:15:30Z level=info service="edge-gateway" status=200 latency=1.2ms`

	cases := []struct {
		name    string
		pattern string
		input   string
	}{
		{
			name:    "literal_hello",
			pattern: `hello`,
			input:   "say hello world",
		},
		{
			name:    "email_match_start",
			pattern: `(\w+)@(\w+)\.(\w+)`,
			input:   "user@example.com",
		},
		{
			name:    "email_match_mid",
			pattern: `(\w+)@(\w+)\.(\w+)`,
			input:   "Please contact user@example.com for support",
		},
		{
			name:    "anchored_alt_id",
			pattern: `^(\d+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{32})`,
			input:   "1234567890 rest of line",
		},
		{
			name:    "anchored_alt_nomatch",
			pattern: `^(\d+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{32})`,
			input:   "zzzzz rest of line",
		},
		{
			name:    "anchored_short_alt",
			pattern: `^(a|bc)`,
			input:   "bc trailing",
		},
		{
			name:    "gin_anchored",
			pattern: `^\[GIN\] (?P<ts>\d{4}/\d{2}/\d{2} - \d{2}:\d{2}:\d{2}) \|\s*(?P<status>\d{3})\s*\|\s*(?P<latency>[^|]+?)\s*\|\s*(?P<ip>[^|]+?)\s*\|\s*(?P<method>\S+)\s+"(?P<path>[^"]+)"$`,
			input:   ginSample,
		},
		{
			name:    "gin_unanchored",
			pattern: `\[GIN\] (?P<ts>\d{4}/\d{2}/\d{2} - \d{2}:\d{2}:\d{2}) \|\s*(?P<status>\d{3})\s*\|\s*(?P<latency>[^|]+?)\s*\|\s*(?P<ip>[^|]+?)\s*\|\s*(?P<method>\S+)\s+"(?P<path>[^"]+)"`,
			input:   ginPrefixed,
		},
		{
			name:    "log_kv_first",
			pattern: `(?P<key>[a-zA-Z_][a-zA-Z0-9_]*)=(?P<val>"[^"]*"|\S+)`,
			input:   kvSample,
		},
	}

	for _, tc := range cases {
		cgRe := MustCompile(tc.pattern)
		stdRe := regexp.MustCompile(tc.pattern)
		inputBytes := []byte(tc.input)

		b.Run(tc.name+"/FindStringSubmatch/coregex", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = cgRe.FindStringSubmatch(tc.input)
			}
		})
		b.Run(tc.name+"/FindStringSubmatch/stdlib", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = stdRe.FindStringSubmatch(tc.input)
			}
		})
		b.Run(tc.name+"/FindSubmatchIndex/coregex", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = cgRe.FindSubmatchIndex(inputBytes)
			}
		})
		b.Run(tc.name+"/FindSubmatchIndex/stdlib", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = stdRe.FindSubmatchIndex(inputBytes)
			}
		})
	}

	// Also benchmark FindAllStringSubmatch and ReplaceAllString on structured log_kv.
	kvCG := MustCompile(`(?P<key>[a-zA-Z_][a-zA-Z0-9_]*)=(?P<val>"[^"]*"|\S+)`)
	kvStd := regexp.MustCompile(`(?P<key>[a-zA-Z_][a-zA-Z0-9_]*)=(?P<val>"[^"]*"|\S+)`)
	b.Run("log_kv_FindAllStringSubmatch/coregex", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = kvCG.FindAllStringSubmatch(kvSample, -1)
		}
	})
	b.Run("log_kv_FindAllStringSubmatch/stdlib", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = kvStd.FindAllStringSubmatch(kvSample, -1)
		}
	})
	b.Run("log_kv_ReplaceAllString/coregex", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = kvCG.ReplaceAllString(kvSample, "${key}:${val}")
		}
	})
	b.Run("log_kv_ReplaceAllString/stdlib", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = kvStd.ReplaceAllString(kvSample, "${key}:${val}")
		}
	})
}
