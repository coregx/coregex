package meta

import (
	"errors"
	"regexp/syntax"
	"unicode"

	"github.com/coregx/coregex/literal"
	"github.com/coregx/coregex/nfa"
	"github.com/coregx/coregex/prefilter"
)

// ErrUnsafeReverseLook is returned when a pattern's NFA contains a look
// assertion that reverse NFA construction erases (word boundaries or the
// invalid-UTF-8 guard) and the strategy cannot preserve its semantics.
var ErrUnsafeReverseLook = errors.New("reverse strategy cannot preserve look assertion")

// lookSafetyInfo summarizes a regexp subtree for the LookInvalidUTF8 reverse
// analysis. A "token" is an unbounded repetition whose erased invalid-UTF-8
// branch does not change the matched byte language: .* / .+ (and, for the
// relaxed variant, * / + of a class covering every non-ASCII rune).
type lookSafetyInfo struct {
	unsafe      bool // a construct the reverse NFA cannot reproduce
	hasToken    bool // contains at least one allowed FFFD-capable token
	canBeEmpty  bool
	startsToken bool // some match path begins with an exposed token
	endsToken   bool // some match path ends with an exposed token
	foldWide    bool // a FoldCase literal/class can match a non-ASCII rune
}

// hasUnsafeLookInvalidUTF8 reports whether re contains a construct whose
// LookInvalidUTF8 fallback changes the language when reverse NFA construction
// erases the assertion. Used by strategies that keep the reverse NFA strict
// (ReverseAnchored, ReverseInner).
func hasUnsafeLookInvalidUTF8(re *syntax.Regexp) bool {
	info := analyzeLookInvalidUTF8(re, false)
	return info.unsafe || (info.hasToken && info.foldWide)
}

// hasUnsafeLookInvalidUTF8AllowCoveringClass is the relaxed variant for
// buildReverseDFA and ReverseSuffix. In addition to .* / .+, an unbounded
// * / + of a character class that covers every rune in [0x80, 0x10FFFF]
// (excludes only ASCII runes) is allowed: its forward and byte-level
// languages are identical. Every such token must be separated from other
// FFFD-capable tokens by a rune-boundary delimiter on every AST path.
func hasUnsafeLookInvalidUTF8AllowCoveringClass(re *syntax.Regexp) bool {
	info := analyzeLookInvalidUTF8(re, true)
	return info.unsafe || (info.hasToken && info.foldWide)
}

func analyzeLookInvalidUTF8(re *syntax.Regexp, allowCoveringClass bool) lookSafetyInfo {
	if re == nil {
		return lookSafetyInfo{canBeEmpty: true}
	}

	if canBeEmpty, ok := allowedLookToken(re, allowCoveringClass); ok {
		return lookSafetyInfo{
			hasToken:    true,
			canBeEmpty:  canBeEmpty,
			startsToken: true,
			endsToken:   true,
		}
	}

	switch re.Op {
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return lookSafetyInfo{unsafe: true}

	case syntax.OpLiteral, syntax.OpCharClass:
		return analyzeLiteralClassLook(re)

	case syntax.OpCapture:
		if len(re.Sub) == 0 {
			return lookSafetyInfo{canBeEmpty: true}
		}
		return analyzeLookInvalidUTF8(re.Sub[0], allowCoveringClass)

	case syntax.OpConcat:
		return analyzeConcatLook(re.Sub, allowCoveringClass)

	case syntax.OpAlternate:
		return analyzeAlternateLook(re.Sub, allowCoveringClass)

	case syntax.OpStar, syntax.OpPlus:
		return analyzeRepeatLook(re, allowCoveringClass, re.Op == syntax.OpStar)

	case syntax.OpQuest:
		info := analyzeLookInvalidUTF8(firstSub(re), allowCoveringClass)
		info.canBeEmpty = true
		return info

	case syntax.OpRepeat:
		info := analyzeLookInvalidUTF8(firstSub(re), allowCoveringClass)
		if re.Min == 0 {
			info.canBeEmpty = true
		}
		if info.hasToken && (re.Max == -1 || re.Max > 1) && info.endsToken && info.startsToken {
			info.unsafe = true
		}
		return info

	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine,
		syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary,
		syntax.OpNoWordBoundary:
		return lookSafetyInfo{canBeEmpty: true}
	}

	// Unknown ops: inspect children conservatively.
	if len(re.Sub) == 0 {
		return lookSafetyInfo{}
	}
	return analyzeConcatLook(re.Sub, allowCoveringClass)
}

func analyzeLiteralClassLook(re *syntax.Regexp) lookSafetyInfo {
	if re.Op == syntax.OpLiteral {
		info := lookSafetyInfo{canBeEmpty: len(re.Rune) == 0}
		for _, r := range re.Rune {
			if r == 0xFFFD {
				info.unsafe = true
			}
		}
		if re.Flags&syntax.FoldCase != 0 && foldRunesOutsideASCII(re.Rune) {
			info.foldWide = true
		}
		return info
	}
	info := lookSafetyInfo{}
	if classContainsRune(re.Rune, 0xFFFD) {
		info.unsafe = true
	}
	if re.Flags&syntax.FoldCase != 0 && !classRangesASCIIOnly(re.Rune) {
		info.foldWide = true
	}
	return info
}

// allowedLookToken recognizes an unbounded repetition whose LookInvalidUTF8
// erasure preserves the byte language.
func allowedLookToken(re *syntax.Regexp, allowCoveringClass bool) (canBeEmpty, ok bool) {
	if re == nil || (re.Op != syntax.OpStar && re.Op != syntax.OpPlus) || len(re.Sub) != 1 {
		return false, false
	}
	sub := unwrapCaptures(re.Sub[0])
	if sub == nil {
		return false, false
	}
	switch sub.Op {
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return re.Op == syntax.OpStar, true
	case syntax.OpCharClass:
		if allowCoveringClass && classCoversAllNonASCII(sub.Rune) {
			return re.Op == syntax.OpStar, true
		}
	}
	return false, false
}

func analyzeConcatLook(subs []*syntax.Regexp, allowCoveringClass bool) lookSafetyInfo {
	var result lookSafetyInfo
	result.canBeEmpty = true
	infos := make([]lookSafetyInfo, len(subs))
	for i, sub := range subs {
		infos[i] = analyzeLookInvalidUTF8(sub, allowCoveringClass)
		info := infos[i]
		if info.unsafe {
			result.unsafe = true
		}
		if info.hasToken {
			result.hasToken = true
		}
		if info.foldWide {
			result.foldWide = true
		}
		if !info.canBeEmpty {
			result.canBeEmpty = false
		}
	}

	// Adjacency: a token exposed at the end of the prefix and another exposed
	// at the start of the next consuming child meet on some match path.
	pending := false
	for i := range infos {
		info := infos[i]
		if pending && info.startsToken {
			result.unsafe = true
		}
		if info.canBeEmpty {
			pending = pending || info.endsToken
		} else {
			pending = info.endsToken
		}
	}

	// Exposed tokens at the concat boundaries, skipping nullable children.
	prefixEmpty := true
	for i := range infos {
		if prefixEmpty && infos[i].startsToken {
			result.startsToken = true
		}
		prefixEmpty = prefixEmpty && infos[i].canBeEmpty
	}
	suffixEmpty := true
	for i := len(infos) - 1; i >= 0; i-- {
		if suffixEmpty && infos[i].endsToken {
			result.endsToken = true
		}
		suffixEmpty = suffixEmpty && infos[i].canBeEmpty
	}
	return result
}

func analyzeAlternateLook(subs []*syntax.Regexp, allowCoveringClass bool) lookSafetyInfo {
	var result lookSafetyInfo
	for _, sub := range subs {
		info := analyzeLookInvalidUTF8(sub, allowCoveringClass)
		result.unsafe = result.unsafe || info.unsafe
		result.hasToken = result.hasToken || info.hasToken
		result.canBeEmpty = result.canBeEmpty || info.canBeEmpty
		result.startsToken = result.startsToken || info.startsToken
		result.endsToken = result.endsToken || info.endsToken
		result.foldWide = result.foldWide || info.foldWide
	}
	if len(subs) == 0 {
		result.canBeEmpty = true
	}
	return result
}

func analyzeRepeatLook(re *syntax.Regexp, allowCoveringClass, star bool) lookSafetyInfo {
	info := analyzeLookInvalidUTF8(firstSub(re), allowCoveringClass)
	if star {
		info.canBeEmpty = true
	}
	// Repeating a sub-expression that exposes tokens at both ends can place
	// two tokens adjacent across the iteration boundary.
	if info.hasToken && info.endsToken && info.startsToken {
		info.unsafe = true
	}
	return info
}

func firstSub(re *syntax.Regexp) *syntax.Regexp {
	if re == nil || len(re.Sub) == 0 {
		return nil
	}
	return re.Sub[0]
}

func unwrapCaptures(re *syntax.Regexp) *syntax.Regexp {
	for re != nil && re.Op == syntax.OpCapture && len(re.Sub) == 1 {
		re = re.Sub[0]
	}
	return re
}

func classContainsRune(ranges []rune, target rune) bool {
	for i := 0; i+1 < len(ranges); i += 2 {
		if ranges[i] <= target && ranges[i+1] >= target {
			return true
		}
	}
	return false
}

// classCoversAllNonASCII reports whether the class contains every rune in
// [0x80, 0x10FFFF], i.e. it excludes only ASCII runes.
func classCoversAllNonASCII(ranges []rune) bool {
	next := rune(0x80)
	for i := 0; i+1 < len(ranges); i += 2 {
		lo, hi := ranges[i], ranges[i+1]
		if hi < next {
			continue
		}
		if lo > next {
			return false
		}
		if hi >= 0x10FFFF {
			return true
		}
		next = hi + 1
	}
	return false
}

func classRangesASCIIOnly(ranges []rune) bool {
	for i := 0; i+1 < len(ranges); i += 2 {
		if ranges[i+1] >= 0x80 {
			return false
		}
	}
	return true
}

// foldRunesOutsideASCII reports whether any rune in runes has a SimpleFold
// equivalent outside ASCII, so a FoldCase literal could consume a non-ASCII
// rune (e.g. (?i)k matches Kelvin U+212A).
func foldRunesOutsideASCII(runes []rune) bool {
	for _, r := range runes {
		if r >= 0x80 {
			return true
		}
		f := unicode.SimpleFold(r)
		for f != r {
			if f >= 0x80 {
				return true
			}
			f = unicode.SimpleFold(f)
		}
	}
	return false
}

// Strategy represents the execution strategy for regex matching.
//
// The meta-engine chooses between:
//   - UseNFA: use PikeVM exclusively (simple patterns, no cache needed)
//   - UseDFA: use Lazy DFA with NFA fallback (complex patterns, good literals)
//   - UseBoth: adaptive strategy (try DFA first, fallback to NFA on cache full)
//
// Strategy selection is automatic based on pattern analysis.
type Strategy int

const (
	// UseNFA uses only the NFA (PikeVM) engine.
	// Selected for:
	//   - Very small NFAs (< 20 states) where DFA overhead isn't worth it
	//   - Patterns without literals where DFA has no advantage
	//   - When EnableDFA is false in config
	UseNFA Strategy = iota

	// UseDFA uses Lazy DFA with NFA fallback on cache overflow.
	// Selected for:
	//   - Large NFAs (> 100 states) where DFA is essential
	//   - Patterns with good literals (prefilter + DFA is fastest)
	//   - Simple patterns (no alternations) where DFA doesn't blow up
	UseDFA

	// UseBoth uses adaptive strategy: try DFA, fallback to NFA if cache fills.
	// Selected for:
	//   - Medium-sized NFAs (20-100 states)
	//   - Patterns with some literals but complex structure
	//   - Default when pattern characteristics are unclear
	UseBoth

	// UseReverseAnchored uses reverse DFA search for patterns anchored at end.
	// Selected for:
	//   - Patterns with $ or \z anchor (end of text)
	//   - NOT also anchored at start (^)
	//   - Searches backward from end of haystack
	//   - Converts O(n*m) to O(m) for end-anchored patterns
	UseReverseAnchored

	// UseReverseSuffix uses suffix literal prefilter + reverse DFA search.
	// Selected for:
	//   - Patterns with literal suffix (e.g., `.*\.txt`)
	//   - NOT start-anchored (^)
	//   - Has good suffix literal for prefiltering
	//   - Speedup: 10-100x for patterns like `.*\.txt`
	UseReverseSuffix

	// UseOnePass uses one-pass DFA for anchored patterns with capture groups.
	// Selected for:
	//   - Pattern is always anchored (^ or implicit anchor)
	//   - Pattern is "one-pass" (no ambiguity in matching paths)
	//   - Pattern has capture groups (otherwise lazy DFA is faster)
	//   - Speedup: 10-20x over PikeVM for capture group extraction
	//   - Only used for FindSubmatch, not Find
	UseOnePass

	// UseReverseInner uses inner literal prefilter + bidirectional DFA search.
	// Selected for:
	//   - Patterns with inner literal (e.g., `prefix.*inner.*suffix`)
	//   - NOT start-anchored (^) or end-anchored ($)
	//   - Has good inner literal for prefiltering
	//   - NO good prefix or suffix literals (otherwise prefer UseDFA/UseReverseSuffix)
	//   - Has wildcards both before AND after inner literal
	//   - Speedup: 10-100x for patterns like `ERROR.*connection.*timeout`
	UseReverseInner

	// UseBoundedBacktracker uses bounded backtracking with bit-vector visited tracking.
	// Selected for:
	//   - Simple character class patterns (\d+, \w+, [a-z]+) without literals
	//   - Small enough input (states * inputLen <= threshold)
	//   - No prefilter benefit (no extractable literals)
	//   - Speedup: 2-4x over PikeVM for character class patterns
	UseBoundedBacktracker

	// UseTeddy uses Teddy multi-pattern prefilter directly without DFA.
	// Selected for:
	//   - Exact literal alternations like (foo|bar|baz)
	//   - All literals are complete (no regex engine verification needed)
	//   - 2-32 patterns, each >= 3 bytes
	//   - Speedup: 50-250x over PikeVM by skipping all DFA/NFA overhead
	//
	// This implements the "literal engine bypass" optimization from Rust regex:
	// when patterns are exact literals, the prefilter IS the engine.
	UseTeddy

	// UseReverseSuffixSet uses Teddy multi-pattern prefilter for suffix alternations.
	// Selected for:
	//   - Patterns like `.*\.(txt|log|md)` where suffix is an alternation
	//   - No common suffix (LCS is empty), but multiple suffix literals available
	//   - 2-32 suffix literals, each >= 3 bytes
	//   - Speedup: 5-10x over UseBoth by using Teddy for suffix candidates
	//
	// Algorithm:
	//   1. Teddy finds any of the suffix literals (e.g., ".txt", ".log", ".md")
	//   2. Reverse DFA scan from suffix position to find match start
	//   3. For `.*` prefix patterns, match starts at position 0 (skip reverse scan)
	//
	// This is an optimization NOT present in rust-regex (they fallback to Core).
	UseReverseSuffixSet

	// UseCharClassSearcher uses specialized lookup-table searcher for simple char_class+ patterns.
	// Selected for:
	//   - Patterns like `[\w]+`, `[a-z]+`, `\d+` (simple repeated character class)
	//   - NOT concatenations (those use BoundedBacktracker)
	//   - NOT patterns with capture groups
	//   - Speedup: 14-22x over stdlib, 14-17x over BoundedBacktracker
	//
	// Uses 256-byte membership table for O(1) byte classification instead of
	// NFA state tracking. Optimal for "find all words" type patterns.
	UseCharClassSearcher

	// UseCompositeSearcher uses sequential lookup tables for concatenated char class patterns.
	// Selected for:
	//   - Patterns like [a-zA-Z]+[0-9]+, \d+\s+\w+, [a-z]+[A-Z]+
	//   - Concatenation of 2+ quantified character classes
	//   - No anchors, captures, or alternations within
	//   - Speedup: 5-6x over BoundedBacktracker by using O(1) lookup tables
	//
	// Algorithm:
	//   1. Each char class part has [256]bool membership table
	//   2. Greedy matching: consume max chars for each part
	//   3. Backtrack if min requirement not met
	//
	// Reference: https://github.com/coregx/coregex/issues/72
	UseCompositeSearcher

	// UseDigitPrefilter uses SIMD digit scanning for patterns that must start with digits.
	// Selected for:
	//   - Patterns where ALL alternation branches must start with a digit [0-9]
	//   - Examples: IP address patterns, numeric validators
	//   - Pattern has no extractable prefix literals (due to alternation structure)
	//   - Speedup: 5-10x by skipping non-digit regions with SIMD
	//
	// Algorithm:
	//   1. SIMD scan haystack for digit sequences
	//   2. At each digit position, run lazy DFA to verify match
	//   3. Skip non-digit regions entirely (major speedup for sparse matches)
	//
	// This addresses Issue #50 (IP regex optimization) where alternations like
	// `25[0-5]|2[0-4][0-9]|...` produce no extractable prefix literals.
	UseDigitPrefilter

	// UseAhoCorasick uses Aho-Corasick automaton for large literal alternations.
	// Selected for:
	//   - Exact literal alternations with >32 patterns (beyond Teddy's limit)
	//   - All literals are complete (no regex engine verification needed)
	//   - Each pattern >= 1 byte
	//   - Speedup: 50-500x over PikeVM by using O(n) multi-pattern matching
	//
	// Uses github.com/coregx/ahocorasick library with:
	//   - Dense array transitions for O(1) state lookup
	//   - Byte class compression for memory efficiency
	//   - ~1.6 GB/s throughput
	//
	// This extends the "literal engine bypass" optimization for large pattern sets
	// where Teddy's SIMD approach becomes impractical.
	UseAhoCorasick

	// UseAnchoredLiteral uses specialized O(1) matching for anchored prefix.*suffix patterns.
	// Selected for:
	//   - Patterns matching: ^prefix.*[charclass+]suffix$
	//   - Both start (^) and end ($) anchored
	//   - Contains .* or .+ wildcard
	//   - Has literal suffix (e.g., ".php", ".txt")
	//   - Optional prefix literal and charclass bridge
	//   - Speedup: 50-90x over stdlib by avoiding NFA/DFA entirely
	//
	// Algorithm (all O(1) or O(k) operations):
	//   1. O(1) length check (MinLength)
	//   2. O(k) prefix check (bytes.HasPrefix equivalent)
	//   3. O(k) suffix check (bytes.HasSuffix equivalent)
	//   4. O(m) charclass bridge verification (if required)
	//
	// Examples:
	//   - ^/.*[\w-]+\.php$ → prefix="/", suffix=".php", charclass=[\w-]
	//   - ^.*\.txt$        → no prefix, suffix=".txt", no charclass
	//   - ^api/v1/.*\.json$ → prefix="api/v1/", suffix=".json"
	//
	// This is a specialized "literal engine bypass" for URL/path matching patterns
	// that are extremely common in web applications and routing tables.
	// Reference: https://github.com/coregx/coregex/issues/79
	UseAnchoredLiteral

	// UseMultilineReverseSuffix uses line-aware suffix search for multiline patterns.
	// Selected for:
	//   - Patterns with (?m) multiline flag AND line-start anchor (^)
	//   - Pattern has good suffix literal (e.g., `(?m)^/.*\.php`)
	//   - The ^ anchor matches at LINE start, not just input start
	//   - Speedup: 5-20x over stdlib by avoiding per-position forward NFA
	//
	// Algorithm (from Rust regex rebar benchmarks):
	//   1. Find suffix literal candidates using prefilter
	//   2. For each candidate, scan backward to find LINE start (\n or pos 0)
	//   3. Verify prefix pattern from line start to suffix
	//   4. Return first valid match
	//
	// Key difference from UseReverseSuffix:
	//   - ReverseSuffix: unanchored (.*suffix), match starts at pos 0
	//   - MultilineReverseSuffix: line-anchored ((?m)^.*suffix), match starts at line start
	//
	// This fixes Issue #97 where `(?m)^/.*[\w-]+\.php` was 24% SLOWER than stdlib
	// because UseReverseSuffix assumed match always starts at position 0.
	// Reference: https://github.com/coregx/coregex/issues/97
	UseMultilineReverseSuffix
)

// String returns a human-readable representation of the Strategy.
func (s Strategy) String() string {
	switch s {
	case UseNFA:
		return "UseNFA"
	case UseDFA:
		return "UseDFA"
	case UseBoth:
		return "UseBoth"
	case UseReverseAnchored:
		return "UseReverseAnchored"
	case UseReverseSuffix:
		return "UseReverseSuffix"
	case UseOnePass:
		return "UseOnePass"
	case UseReverseInner:
		return "UseReverseInner"
	case UseBoundedBacktracker:
		return "UseBoundedBacktracker"
	case UseTeddy:
		return "UseTeddy"
	case UseReverseSuffixSet:
		return "UseReverseSuffixSet"
	case UseCharClassSearcher:
		return "UseCharClassSearcher"
	case UseCompositeSearcher:
		return "UseCompositeSearcher"
	case UseDigitPrefilter:
		return "UseDigitPrefilter"
	case UseAhoCorasick:
		return "UseAhoCorasick"
	case UseAnchoredLiteral:
		return "UseAnchoredLiteral"
	case UseMultilineReverseSuffix:
		return "UseMultilineReverseSuffix"
	default:
		return "Unknown"
	}
}

// hasWordBoundary recursively checks if a syntax.Regexp contains word boundary assertions.
// Returns true if the pattern contains \b or \B.
//
// Word boundary assertions don't work correctly with reverse DFA search because
// the boundary depends on both adjacent characters, which changes meaning in reverse.
func hasWordBoundary(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}

	switch re.Op {
	case syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return true
	case syntax.OpConcat, syntax.OpAlternate:
		for _, sub := range re.Sub {
			if hasWordBoundary(sub) {
				return true
			}
		}
	case syntax.OpCapture, syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		for _, sub := range re.Sub {
			if hasWordBoundary(sub) {
				return true
			}
		}
	}
	return false
}

// isDigitOnlyClass returns true if the character class contains ONLY digits [0-9].
// The runes slice contains pairs: [lo1, hi1, lo2, hi2, ...] representing ranges.
//
// Examples:
//   - [0-9] → runes = [48, 57] → true
//   - [0-5] → runes = [48, 53] → true
//   - [0-9a-z] → runes = [48, 57, 97, 122] → false (includes letters)
//   - [a-z] → runes = [97, 122] → false (no digits)
func isDigitOnlyClass(runes []rune) bool {
	if len(runes) == 0 || len(runes)%2 != 0 {
		return false
	}

	for i := 0; i < len(runes); i += 2 {
		lo, hi := runes[i], runes[i+1]
		// Range must be within '0' (48) to '9' (57)
		if lo < '0' || hi > '9' {
			return false
		}
	}
	return true
}

// isDigitLeadConcat checks if a concatenation pattern is digit-lead.
// For concatenation, we iterate through elements:
// - If an element is optional AND digit-only, we continue (it's fine either way)
// - If an element is optional but NOT digit-only, the pattern is NOT digit-lead
// - If an element is required, we check if it's digit-lead
func isDigitLeadConcat(subs []*syntax.Regexp) bool {
	for _, sub := range subs {
		if isOptionalElement(sub) {
			// Optional element - if it matches, must be digit-only
			if !isOptionalDigitOnly(sub) {
				// Could match non-digit character, so not digit-lead
				return false
			}
			// Optional and digit-only, continue to next element
			continue
		}
		// Required element - must be digit-lead
		return isDigitLeadPattern(sub)
	}
	// All elements were optional - pattern can match empty, not digit-lead
	return false
}

// isOptionalElement returns true if the syntax element can match zero characters.
// This includes Quest (?), Star (*), and Repeat with min=0.
func isOptionalElement(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	switch re.Op {
	case syntax.OpQuest, syntax.OpStar:
		return true
	case syntax.OpRepeat:
		return re.Min == 0
	default:
		return false
	}
}

// isOptionalDigitOnly returns true if the optional element, when it matches,
// only matches digits. This is used for [1-9]? type patterns where we need
// to verify the element is safe to skip over in digit-lead detection.
func isOptionalDigitOnly(re *syntax.Regexp) bool {
	if re == nil || len(re.Sub) == 0 {
		return false
	}
	// Check if the sub-pattern (the thing being made optional) is digit-only
	sub := re.Sub[0]
	switch sub.Op {
	case syntax.OpCharClass:
		return isDigitOnlyClass(sub.Rune)
	case syntax.OpLiteral:
		// All runes must be digits
		for _, r := range sub.Rune {
			if r < '0' || r > '9' {
				return false
			}
		}
		return len(sub.Rune) > 0
	default:
		// For other cases, recursively check if digit-lead
		// (If it's digit-lead, any match starts with digit)
		return isDigitLeadPattern(sub)
	}
}

// isDigitLeadPattern returns true if ALL branches of the pattern must start with a digit [0-9].
// This is used to enable digit prefilter optimization for patterns like IP addresses.
//
// The function recursively analyzes the AST to determine if every possible match
// must begin with a digit character. This enables SIMD prefiltering to skip
// non-digit regions entirely.
//
// Examples that return true:
//   - \d+ (digit class with plus)
//   - [0-9]+ (explicit digit range)
//   - [0-9] (single digit required)
//   - 25[0-5]|2[0-4][0-9] (all branches start with digit literal)
//   - (?:25[0-5]|...) (non-capturing group)
//   - (\d+) (capture group wrapping digit pattern)
//   - [0-5][0-9] (concatenation starting with digit)
//
// Examples that return false:
//   - [a-z0-9]+ (may start with letter)
//   - a\d+ (starts with literal 'a')
//   - \d*foo (star can match zero - may start with 'f')
//   - \d?foo (quest can match zero - may start with 'f')
//   - [0-9]* (star can match zero)
//   - .*\d+ (dot-star matches anything)
//   - \w+ (word class includes letters)
func isDigitLeadPattern(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}

	switch re.Op {
	case syntax.OpCharClass:
		// Character class must contain ONLY digits
		return isDigitOnlyClass(re.Rune)

	case syntax.OpLiteral:
		// First rune must be a digit
		return len(re.Rune) > 0 && re.Rune[0] >= '0' && re.Rune[0] <= '9'

	case syntax.OpAlternate:
		// ALL branches must start with digit
		if len(re.Sub) == 0 {
			return false
		}
		for _, sub := range re.Sub {
			if !isDigitLeadPattern(sub) {
				return false
			}
		}
		return true

	case syntax.OpConcat:
		// Delegate to helper to reduce cyclomatic complexity
		if len(re.Sub) == 0 {
			return false
		}
		return isDigitLeadConcat(re.Sub)

	case syntax.OpCapture:
		// Look through capture group
		if len(re.Sub) == 0 {
			return false
		}
		return isDigitLeadPattern(re.Sub[0])

	case syntax.OpPlus:
		// Plus requires at least one match, check the sub-pattern
		if len(re.Sub) == 0 {
			return false
		}
		return isDigitLeadPattern(re.Sub[0])

	case syntax.OpRepeat:
		// OpRepeat with min >= 1 guarantees at least one match
		if len(re.Sub) == 0 {
			return false
		}
		if re.Min >= 1 {
			return isDigitLeadPattern(re.Sub[0])
		}
		// min == 0 means could match zero times
		return false

	case syntax.OpStar, syntax.OpQuest:
		// Star (*) and Quest (?) can match zero times, so pattern might not start with digit
		return false

	case syntax.OpEmptyMatch:
		// Empty match doesn't require any character
		return false

	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		// Dot (.) matches any character, not specifically digits
		return false

	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText:
		// Anchors don't consume characters
		return false

	case syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		// Word boundaries don't consume characters
		return false

	default:
		return false
	}
}

// digitPrefilterMaxNFAStates is the maximum NFA state count for using digit prefilter.
// Set to 100 to include IP patterns (74 states) - digit prefilter + sliced haystack
// optimization provides good speedup by skipping non-digit positions.
const digitPrefilterMaxNFAStates = 100

// shouldUseDigitPrefilter checks if the pattern should use digit prefilter optimization.
// Returns true if:
//   - Pattern must start with a digit [0-9]
//   - DFA and prefilter are enabled
//   - Pattern is not too complex (NFA states <= digitPrefilterMaxNFAStates)
//   - Pattern is suitable for SIMD digit scanning
//
// This is used for simple digit-lead patterns where SIMD scanning is beneficial.
// Complex patterns like IP addresses (74 NFA states) should use plain DFA because
// the per-position verification overhead exceeds the SIMD scanning benefit.
func shouldUseDigitPrefilter(re *syntax.Regexp, nfaSize int, config Config) bool {
	if re == nil || !config.EnableDFA || !config.EnablePrefilter {
		return false
	}
	// Complex patterns have too much DFA overhead per digit position
	if nfaSize > digitPrefilterMaxNFAStates {
		return false
	}
	return isDigitLeadPattern(re)
}

// isDigitRunSkipSafe returns true if the pattern's leading digit class has a
// greedy unbounded quantifier (\d+, \d*, \d{N,}). When true, on DFA failure
// within a digit run, all other starting positions in the same run will also
// fail — the greedy quantifier consumes to the same end-of-run regardless of
// starting position, so the DFA reaches the same state at the same byte.
func isDigitRunSkipSafe(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	switch re.Op {
	case syntax.OpConcat:
		if len(re.Sub) == 0 {
			return false
		}
		return isDigitRunSkipSafe(re.Sub[0])
	case syntax.OpCapture:
		if len(re.Sub) == 0 {
			return false
		}
		return isDigitRunSkipSafe(re.Sub[0])
	case syntax.OpPlus, syntax.OpStar:
		// + or * on a digit class: greedy unbounded → safe to skip
		if len(re.Sub) == 1 && re.Sub[0].Op == syntax.OpCharClass {
			return isDigitOnlyClass(re.Sub[0].Rune)
		}
		return false
	case syntax.OpRepeat:
		// {N,} with no upper bound (Max == -1): greedy unbounded → safe
		if re.Max == -1 && len(re.Sub) == 1 && re.Sub[0].Op == syntax.OpCharClass {
			return isDigitOnlyClass(re.Sub[0].Rune)
		}
		return false
	default:
		return false
	}
}

// isSafeForReverseSuffix checks if a pattern is safe for UseReverseSuffix strategy.
// Returns true only for patterns where reverse search is proven to work correctly.
//
// Safe patterns (whitelist approach):
//   - `.*suffix` - AnyChar Star followed by literal
//   - `.+suffix` - AnyChar Plus followed by literal
//   - `[charclass]+suffix` - CharClass Plus followed by literal (e.g., `[^\s]+\.txt`)
//   - `prefix.*suffix` - literal, AnyChar Star, literal
//   - `(pattern){n,m}suffix` - bounded repetition with min>=1 (Issue #115)
//
// Unsafe patterns (blacklist - excluded):
//   - Quest (?) before suffix: `0?0`, `a?b` - reverse NFA bug with optional
//   - Internal anchors: `0?^0`, `a$b` - position constraints don't reverse
//   - Star of CharClass: `[^\s]*suffix` - zero-width match edge cases

// hasDotStarPrefix checks if a pattern starts with a non-dotall `.*`
// (OpStar of AnyCharNotNL). Such a prefix matches anything up to the start of
// the suffix's line, so the reverse suffix searchers can bound the match by
// lines instead of running the reverse DFA.
//
// A dotall `(?s).*` (OpStar of AnyChar) is excluded: it crosses \n, so the
// line bound would clip the match (#191). It takes the reverse DFA path.
//
// Returns true for: `.*\.txt`, `(.*)\.txt`
// Returns false for: `(?s).*\.txt`, `.+\.txt`, `[^\s]+\.txt`, `\w{2,8}\.txt`, `foo|bar`
func hasDotStarPrefix(re *syntax.Regexp) bool {
	// Unwrap captures
	for re.Op == syntax.OpCapture && len(re.Sub) > 0 {
		re = re.Sub[0]
	}
	if re.Op != syntax.OpConcat || len(re.Sub) < 2 {
		return false
	}
	first := re.Sub[0]
	// Unwrap captures on first sub
	for first.Op == syntax.OpCapture && len(first.Sub) > 0 {
		first = first.Sub[0]
	}
	return first.Op == syntax.OpStar && len(first.Sub) > 0 &&
		first.Sub[0].Op == syntax.OpAnyCharNotNL
}

// canSkipReverseVerifyForDotStar reports whether ReverseSuffix/ReverseSuffixSet
// may skip reverse DFA verification and infer match start as line start.
//
// This fast path is sound ONLY when the entire pattern has the exact form
// `.*<suffix>` where:
//   - The pattern has a non-dotall `.*` prefix (hasDotStarPrefix)
//   - No anchor assertions are present
//   - Everything after the leading `.*` is captured COMPLETELY and without
//     truncation or branch omission by the suffix prefilter
//   - For single-literal ReverseSuffix (singleLiteral == true), the remaining
//     AST represents exactly one complete literal (otherwise LCS is only a
//     common tail, e.g. `.*(foo|bar)txt`, and skipping verification would
//     falsely match `"zztxt"`)
//   - None of the suffix literals contain '\n' (line-boundary fast path assumes
//     the suffix lies within a single line)
func canSkipReverseVerifyForDotStar(
	re *syntax.Regexp,
	extractor *literal.Extractor,
	suffixLiterals *literal.Seq,
	singleLiteral bool,
) bool {
	if !isUsableLiteralSeq(suffixLiterals) || re == nil {
		return false
	}
	if !hasDotStarPrefix(re) || hasAnchorAssertions(re) {
		return false
	}

	// Unwrap outer captures to inspect the OpConcat after leading .*
	cur := re
	for cur.Op == syntax.OpCapture && len(cur.Sub) > 0 {
		cur = cur.Sub[0]
	}
	if cur.Op != syntax.OpConcat || len(cur.Sub) < 2 {
		return false
	}
	// Reject non-greedy .*?: matchStartZero scans to the LAST suffix on the line.
	first := cur.Sub[0]
	for first.Op == syntax.OpCapture && len(first.Sub) > 0 {
		first = first.Sub[0]
	}
	if first.Flags&syntax.NonGreedy != 0 {
		return false
	}

	var rest *syntax.Regexp
	if len(cur.Sub) == 2 {
		rest = cur.Sub[1]
	} else {
		rest = &syntax.Regexp{
			Op:    syntax.OpConcat,
			Flags: cur.Flags,
			Sub:   cur.Sub[1:],
		}
	}

	restSuffix := extractor.ExtractSuffixes(rest)
	if !isUsableLiteralSeq(restSuffix) || !restSuffix.AllComplete() {
		return false
	}
	if singleLiteral && restSuffix.Len() != 1 {
		return false
	}
	for i := 0; i < restSuffix.Len(); i++ {
		for _, b := range restSuffix.Get(i).Bytes {
			if b == '\n' {
				return false
			}
		}
	}
	return true
}

// isAlwaysLineStartAnchored reports whether every match of re must begin with
// a multiline line-start anchor ((?m)^ / OpBeginLine).
// Unlike hasMultilineLineAnchor, this rejects mixed alternations like `(?m)^foo|bar`
// where an unanchored branch does not require a line start.
func isAlwaysLineStartAnchored(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	switch re.Op {
	case syntax.OpBeginLine:
		return true
	case syntax.OpCapture:
		return len(re.Sub) > 0 && isAlwaysLineStartAnchored(re.Sub[0])
	case syntax.OpConcat:
		return len(re.Sub) > 0 && isAlwaysLineStartAnchored(re.Sub[0])
	case syntax.OpAlternate:
		if len(re.Sub) == 0 {
			return false
		}
		for _, sub := range re.Sub {
			if !isAlwaysLineStartAnchored(sub) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// isExactMultilinePrefixDotStarSuffix reports whether re has the exact form
// `(?m)^<exactLiteralPrefix>.*<exactLiteralSuffix>` with greedy non-dotall `.*`,
// no extra anchors, and no unverified middle expressions. Only in this exact case
// is MultilineReverseSuffixSearcher's prefix-only shortcut sound without DFA verification.
func isExactMultilinePrefixDotStarSuffix(re *syntax.Regexp, extractor *literal.Extractor) bool {
	if re == nil || hasNonLineAnchors(re) {
		return false
	}
	cur := unwrapCaptures(re)
	if cur.Op != syntax.OpConcat || len(cur.Sub) < 3 || cur.Sub[0].Op != syntax.OpBeginLine {
		return false
	}
	starIdx := findSingleGreedyDotStarNotNL(cur.Sub[1:])
	if starIdx < 1 || starIdx >= len(cur.Sub)-2 {
		return false
	}
	starIdx++ // offset for cur.Sub[1:]
	prefAST := concatSliceAST(cur.Sub[1:starIdx], cur.Flags)
	sufAST := concatSliceAST(cur.Sub[starIdx+1:], cur.Flags)
	return isSingleCompleteLineLiteral(extractor.ExtractPrefixes(prefAST)) &&
		isSingleCompleteLineLiteral(extractor.ExtractSuffixes(sufAST))
}

// findSingleGreedyDotStarNotNL finds the index of the sole greedy non-dotall .*
// in subs, returning -1 if there are none, more than one, or any anchor assertion.
func findSingleGreedyDotStarNotNL(subs []*syntax.Regexp) int {
	starIdx := -1
	for i, elem := range subs {
		if hasAnchorAssertions(elem) {
			return -1
		}
		sub := unwrapCaptures(elem)
		if sub.Op == syntax.OpStar && sub.Flags&syntax.NonGreedy == 0 &&
			len(sub.Sub) == 1 && sub.Sub[0].Op == syntax.OpAnyCharNotNL {
			if starIdx != -1 {
				return -1
			}
			starIdx = i
		}
	}
	return starIdx
}

func isSingleCompleteLineLiteral(seq *literal.Seq) bool {
	return isUsableLiteralSeq(seq) && seq.AllComplete() && seq.Len() == 1 &&
		!containsNewlineByte(seq.Get(0).Bytes)
}

func concatSliceAST(subs []*syntax.Regexp, flags syntax.Flags) *syntax.Regexp {
	if len(subs) == 1 {
		return subs[0]
	}
	return &syntax.Regexp{Op: syntax.OpConcat, Flags: flags, Sub: subs}
}

func containsNewlineByte(b []byte) bool {
	for _, c := range b {
		if c == '\n' {
			return true
		}
	}
	return false
}

// isUsableLiteralSeq reports whether seq is non-empty and covers all pattern branches.
func isUsableLiteralSeq(seq *literal.Seq) bool {
	return seq != nil && !seq.IsEmpty() && !seq.IsPartialCoverage()
}

// isWildcardSubexpression checks if a subexpression acts as a "wildcard" that can
// consume variable-length input. Used by isSafeForReverseSuffix to identify patterns
// suitable for reverse suffix search.
func isWildcardSubexpression(re *syntax.Regexp) bool {
	// Unwrap capture groups: (pattern) → pattern
	for re.Op == syntax.OpCapture && len(re.Sub) > 0 {
		re = re.Sub[0]
	}
	// .* or .+
	if (re.Op == syntax.OpStar || re.Op == syntax.OpPlus) &&
		len(re.Sub) > 0 &&
		(re.Sub[0].Op == syntax.OpAnyChar || re.Sub[0].Op == syntax.OpAnyCharNotNL) {
		return true
	}
	// [charclass]+
	if re.Op == syntax.OpPlus && len(re.Sub) > 0 && re.Sub[0].Op == syntax.OpCharClass {
		return true
	}
	// {n,m} with n >= 1: bounded repetitions like {1,50}, {2,8} (Issue #115)
	// These consume at least min characters, safe for reverse DFA search.
	if re.Op == syntax.OpRepeat && re.Min >= 1 {
		return true
	}
	return false
}

// reverseSuffixSafe reports whether a suffix reverse strategy may be used:
// the pattern shape must be whitelisted and must not carry a LookInvalidUTF8
// that reverse NFA construction would erase.
func reverseSuffixSafe(re *syntax.Regexp, unsafeInvalid bool) bool {
	return isSafeForReverseSuffix(re) && !unsafeInvalid
}

// reverseInnerSafe reports whether a reverse inner strategy may be used: the
// whitelist must pass and the prefix AST must not carry a LookInvalidUTF8 that
// the reverse NFA would erase.
func reverseInnerSafe(re, prefixAST *syntax.Regexp) bool {
	return isSafeForReverseInner(re) && !hasUnsafeLookInvalidUTF8(prefixAST)
}

func isSafeForReverseSuffix(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpConcat:
		if len(re.Sub) < 2 {
			return false
		}
		// Check for wildcard patterns anywhere in concat (excluding last element = suffix)
		wildcardCount := 0
		for i := 0; i < len(re.Sub)-1; i++ {
			if isWildcardSubexpression(re.Sub[i]) {
				wildcardCount++
			}
		}
		if wildcardCount == 0 {
			return false // No wildcard pattern - not safe
		}
		// Note: wildcardCount >= 2 guard removed. The underlying issues were:
		// 1. Reverse NFA mixed-edge bug — fixed in v0.12.9 (fillMixedState)
		// 2. Find() rightmost semantics — fixed: non-matchStartZero uses
		//    bytes.Index (leftmost) instead of LastIndex (rightmost)
		// Reject line/text anchors anywhere in the pattern (including inside the
		// final capture/suffix): reverse NFA construction erases StateLook assertions.
		// Word boundaries are rejected separately by selectReverseStrategy.
		if containsAnchor(re) {
			return false
		}
		return true

	case syntax.OpCapture:
		if len(re.Sub) > 0 {
			return isSafeForReverseSuffix(re.Sub[0])
		}
		return false

	default:
		return false
	}
}

// containsAnchor checks if AST contains any anchor (^, $, \A, \z)
func containsAnchor(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText:
		return true
	case syntax.OpConcat, syntax.OpAlternate:
		for _, sub := range re.Sub {
			if containsAnchor(sub) {
				return true
			}
		}
	case syntax.OpCapture, syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		if len(re.Sub) > 0 {
			return containsAnchor(re.Sub[0])
		}
	}
	return false
}

// isMultilineLineAnchored checks if a pattern has multiline line-start anchor (^).
// Returns true for patterns like `(?m)^.*suffix` where ^ matches at line starts.
//
// hasNonGreedyQuantifier checks if AST contains any non-greedy quantifier (*?, +?, ??, {n,m}?).
// Forward DFA always finds leftmost-longest match, which is incompatible with non-greedy semantics.
// Bidirectional DFA cannot be used for patterns with non-greedy quantifiers.
func hasNonGreedyQuantifier(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		if re.Flags&syntax.NonGreedy != 0 {
			return true
		}
		for _, sub := range re.Sub {
			if hasNonGreedyQuantifier(sub) {
				return true
			}
		}
	case syntax.OpConcat, syntax.OpAlternate:
		for _, sub := range re.Sub {
			if hasNonGreedyQuantifier(sub) {
				return true
			}
		}
	case syntax.OpCapture:
		for _, sub := range re.Sub {
			if hasNonGreedyQuantifier(sub) {
				return true
			}
		}
	}
	return false
}

// Detection criteria:
//   - Pattern contains OpBeginLine (^) - multiline start anchor
//   - Pattern is NOT truly start-anchored (IsAlwaysAnchored returns false)
//   - Pattern has .* or .+ wildcard
//   - Pattern has suffix literal
//
// This distinguishes:
//   - `(?m)^.*\.php` → true (multiline, line-anchored)
//   - `.*\.php` → false (unanchored, use UseReverseSuffix)
//   - `\A.*\.php` → false (text-anchored, not multiline)
func isMultilineLineAnchored(re *syntax.Regexp) bool {
	return containsLineStartAnchor(re) && containsWildcard(re)
}

// containsLineStartAnchor checks if AST contains OpBeginLine (^) but NOT OpBeginText (\A).
// Returns true only for multiline line-start anchors, not text-start anchors.
func containsLineStartAnchor(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpBeginLine:
		return true
	case syntax.OpBeginText:
		return false // Text anchor, not line anchor
	case syntax.OpConcat:
		// Check first element for start anchor
		if len(re.Sub) > 0 && re.Sub[0].Op == syntax.OpBeginLine {
			return true
		}
		// Also check nested structures
		for _, sub := range re.Sub {
			if containsLineStartAnchor(sub) {
				return true
			}
		}
	case syntax.OpAlternate:
		// All branches must have line-start anchor for pattern to be line-anchored
		if len(re.Sub) == 0 {
			return false
		}
		for _, sub := range re.Sub {
			if !containsLineStartAnchor(sub) {
				return false
			}
		}
		return true
	case syntax.OpCapture:
		if len(re.Sub) > 0 {
			return containsLineStartAnchor(re.Sub[0])
		}
	}
	return false
}

// containsWildcard checks if AST contains .* or .+ wildcard pattern.
func containsWildcard(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpStar, syntax.OpPlus:
		if len(re.Sub) > 0 {
			sub := re.Sub[0]
			if sub.Op == syntax.OpAnyChar || sub.Op == syntax.OpAnyCharNotNL {
				return true
			}
		}
	case syntax.OpConcat, syntax.OpAlternate:
		for _, sub := range re.Sub {
			if containsWildcard(sub) {
				return true
			}
		}
	case syntax.OpCapture, syntax.OpQuest, syntax.OpRepeat:
		if len(re.Sub) > 0 {
			return containsWildcard(re.Sub[0])
		}
	}
	return false
}

// isSafeForMultilineReverseSuffix checks if a pattern is safe for UseMultilineReverseSuffix.
// Returns true for patterns where line-aware reverse search is proven to work correctly.
//
// Safe patterns:
//   - `(?m)^.*suffix` - Line-anchored with any-char wildcard
//   - `(?m)^.+suffix` - Line-anchored with required any-char
//   - `(?m)^[charclass]+suffix` - Line-anchored with charclass
//
// Unsafe patterns:
//   - Patterns with internal line anchors
//   - Patterns where reverse search semantics differ
func isSafeForMultilineReverseSuffix(re *syntax.Regexp) bool {
	if !isMultilineLineAnchored(re) || containsDotallAnyChar(re) {
		return false
	}

	switch re.Op {
	case syntax.OpConcat:
		if len(re.Sub) < 2 {
			return false
		}
		// First element should be ^ (line start anchor)
		// Then .* or .+ or [charclass]+
		// Then suffix literal
		hasLineAnchor := false
		hasWildcard := false

		for i, sub := range re.Sub {
			if i == 0 && sub.Op == syntax.OpBeginLine {
				hasLineAnchor = true
				continue
			}
			if isWildcardOp(sub) {
				hasWildcard = true
				continue
			}
		}

		return hasLineAnchor && hasWildcard

	case syntax.OpCapture:
		if len(re.Sub) > 0 {
			return isSafeForMultilineReverseSuffix(re.Sub[0])
		}
		return false

	default:
		return false
	}
}

// containsDotallAnyChar reports whether re contains (?s). (OpAnyChar), which
// can cross newlines and is incompatible with line-scoped MultilineReverseSuffix.
func containsDotallAnyChar(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	if re.Op == syntax.OpAnyChar {
		return true
	}
	for _, sub := range re.Sub {
		if containsDotallAnyChar(sub) {
			return true
		}
	}
	return false
}

// isWildcardOp checks if the op is a wildcard pattern (.*, .+, or [charclass]+)
func isWildcardOp(re *syntax.Regexp) bool {
	if re.Op == syntax.OpStar || re.Op == syntax.OpPlus {
		if len(re.Sub) > 0 {
			sub := re.Sub[0]
			// .* or .+
			if sub.Op == syntax.OpAnyChar || sub.Op == syntax.OpAnyCharNotNL {
				return true
			}
			// [charclass]+
			if re.Op == syntax.OpPlus && sub.Op == syntax.OpCharClass {
				return true
			}
		}
	}
	return false
}

// isSafeForReverseInner checks if a pattern is safe for UseReverseInner strategy.
// Returns true for patterns where reverse search is proven to work correctly.
//
// Safe patterns:
//   - `.*keyword.*` - AnyChar Star on both sides
//   - `[\w]+@[\w]+` - CharClass Plus (email patterns)
//   - `.+keyword` - AnyChar Plus before
//
// Unsafe patterns:
//   - `A*20*` - Star of Literal (not AnyChar or CharClass)
//   - Patterns with Star that could match zero (zero-width issues)
func isSafeForReverseInner(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpConcat:
		if len(re.Sub) < 2 {
			return false
		}
		// Check for safe wildcard prefix at the beginning
		first := re.Sub[0]

		// AnyChar Star/Plus (.* or .+) - always safe
		if (first.Op == syntax.OpStar || first.Op == syntax.OpPlus) &&
			len(first.Sub) > 0 &&
			(first.Sub[0].Op == syntax.OpAnyChar || first.Sub[0].Op == syntax.OpAnyCharNotNL) {
			return true
		}

		// CharClass Plus ([\w]+ etc) - safe because Plus requires at least 1 char
		// Star of CharClass could be zero-width, so we only allow Plus
		if first.Op == syntax.OpPlus && len(first.Sub) > 0 && first.Sub[0].Op == syntax.OpCharClass {
			return true
		}

		return false // Literal Star like "A*" - not safe

	case syntax.OpCapture:
		if len(re.Sub) > 0 {
			return isSafeForReverseInner(re.Sub[0])
		}
		return false

	default:
		return false
	}
}

// shouldUseReverseSuffixSet checks if multiple suffix literals are available for Teddy prefilter.
// This handles patterns like `.*\.(txt|log|md)` where LCS is empty but individual suffixes are useful.
// Returns true if ReverseSuffixSet strategy should be used.
func shouldUseReverseSuffixSet(prefixLiterals, suffixLiterals *literal.Seq) bool {
	if suffixLiterals == nil || suffixLiterals.IsEmpty() || suffixLiterals.IsPartialCoverage() {
		return false
	}

	// Skip if this is an exact literal alternation (would be better served by UseTeddy)
	// For exact alternations like `foo|bar|baz`:
	// - PREFIX literals = ["foo", "bar", "baz"]
	// - SUFFIX literals = ["foo", "bar", "baz"] (same!)
	// - All literals are complete
	// For suffix patterns like `.*\.(txt|log|md)`:
	// - PREFIX literals = [] or [""] (due to .*)
	// - SUFFIX literals = [".txt", ".log", ".md"]
	if prefixLiterals != nil && !prefixLiterals.IsEmpty() &&
		!prefixLiterals.IsPartialCoverage() && prefixLiterals.AllComplete() {
		if prefixLiterals.Len() == suffixLiterals.Len() {
			return false // Exact alternation - use UseTeddy instead
		}
	}

	litCount := suffixLiterals.Len()
	if litCount < 2 || litCount > 32 {
		return false // Teddy requires 2-32 patterns
	}

	// Check if all suffix literals are long enough for efficient Teddy
	for i := 0; i < litCount; i++ {
		if len(suffixLiterals.Get(i).Bytes) < 2 { // Allow 2-byte suffixes for extensions
			return false
		}
	}

	return true
}

// hasFastPrefixPrefilter checks if the prefix literals would produce a "fast"
// SIMD-backed prefilter. Used to gate reverse optimizations.
//
// Returns true when:
//   - Prefix literals have a good LCP (Longest Common Prefix) that produces Memchr/Memmem
//   - Prefix literals would produce a fast Teddy prefilter (multiple patterns, minLen >= 3)
//
// Returns false when:
//   - No prefix literals exist
//   - Prefix literals are too short for effective prefiltering
//   - Only Aho-Corasick would be built (not considered fast enough to gate reverse)
func hasFastPrefixPrefilter(literals *literal.Seq, config Config) bool {
	if literals == nil || literals.IsEmpty() || literals.IsPartialCoverage() {
		return false
	}
	// Good LCP means a single-literal prefilter (Memchr or Memmem) which is always fast
	lcp := literals.LongestCommonPrefix()
	if len(lcp) >= config.MinLiteralLen {
		return true
	}
	// Check if a Teddy prefilter with good discrimination would be built
	return prefilter.WouldBeFast(literals)
}

// selectReverseStrategy selects reverse-based strategies (ReverseSuffix, ReverseInner).
// Returns 0 if no reverse strategy is suitable.
//
// This is a helper function to reduce cyclomatic complexity in SelectStrategy.
func selectReverseStrategy(n *nfa.NFA, re *syntax.Regexp, literals *literal.Seq, config Config) Strategy {
	// Only applicable if DFA and prefilter enabled, not anchored
	if re == nil || !config.EnableDFA || !config.EnablePrefilter {
		return 0
	}

	// Patterns with end anchor ($, \z) NOT at end position are impossible to match.
	// E.g., `$00` has $ followed by "00" - nothing can follow end-of-string.
	// These patterns should fall through to NFA which will correctly return no match.
	if nfa.HasImpossibleEndAnchor(re) {
		return 0
	}

	// Word boundary assertions (\b, \B) don't work correctly with reverse DFA search.
	if hasWordBoundary(re) {
		return 0
	}
	// LookInvalidUTF8 is also erased by reverse NFA construction; ReverseSuffix
	// may use byte-complete class repetitions bounded by rune-boundary
	// delimiters, while ReverseInner keeps the strict prefix check below.
	unsafeInvalid := hasUnsafeLookInvalidUTF8AllowCoveringClass(re)

	if n.IsAlwaysAnchored() || nfa.IsPatternEndAnchored(re) {
		return 0 // Anchored patterns use other strategies
	}

	// Create extractor early - needed for multiline check and suffix extraction
	extractor := literal.New(literal.ExtractorConfig{
		MaxLiterals:   config.MaxLiterals,
		MaxLiteralLen: 64,
		MaxClassSize:  10,
	})

	// MULTILINE CHECK FIRST (Issue #97): For patterns like `(?m)^/.*\.php`,
	// the ^ anchor matches at LINE start, not just position 0.
	// Prefix literals are NOT useful because match can occur on ANY line.
	// UseMultilineReverseSuffix handles line-aware matching correctly.
	// This check MUST come BEFORE the prefix literal check!
	if isSafeForMultilineReverseSuffix(re) {
		suffixLiterals := extractor.ExtractSuffixes(re)
		if isUsableLiteralSeq(suffixLiterals) {
			lcs := suffixLiterals.LongestCommonSuffix()
			if len(lcs) >= config.MinLiteralLen {
				return UseMultilineReverseSuffix
			}
		}
	}

	// Check if prefix literals would produce a fast forward prefilter.
	// If so, skip reverse optimizations (the overhead is not worth it).
	//
	// Two conditions are checked:
	//   1. Good LCP (common prefix) -> Memchr/Memmem prefilter (always fast)
	//   2. WouldBeFast() -> Teddy prefilter with minLen >= 3 (fast SIMD)
	//
	// This comes AFTER multiline check because multiline patterns cannot
	// benefit from prefix literals (match can be at any line start).
	//
	// Reference: Rust regex-automata strategy.rs:1162 and strategy.rs:1555
	//   if core.pre.as_ref().map_or(false, |p| p.is_fast()) {
	//       debug!("skipping reverse optimization because we already have a fast prefilter");
	//       return Err(core);
	//   }
	if hasFastPrefixPrefilter(literals, config) {
		return 0 // Fast prefix prefilter available - skip reverse optimizations
	}

	// No good/fast prefix - check suffix and inner literals
	// Check suffix literals (for patterns like `.*\.txt`)
	suffixLiterals := extractor.ExtractSuffixes(re)
	if isUsableLiteralSeq(suffixLiterals) {
		lcs := suffixLiterals.LongestCommonSuffix()
		if len(lcs) >= config.MinLiteralLen {
			// Use whitelist approach: only enable ReverseSuffix for patterns
			// where reverse search is proven to work correctly.
			// Patterns like "0?0", "0?^0" have bugs in reverse NFA.
			if !reverseSuffixSafe(re, unsafeInvalid) {
				return 0 // Fall through to other strategies
			}
			return UseReverseSuffix // Good suffix literal available
		}
	}

	// No common suffix (LCS empty), but check if multiple suffix literals available
	// for Teddy multi-suffix prefilter. This handles patterns like `.*\.(txt|log|md)`.
	// Must also pass isSafeForReverseSuffix to reject patterns without wildcard prefix
	// (e.g., `[cgt]gggtaaa|tttaccc[acg]` — Issue #116).
	if reverseSuffixSafe(re, unsafeInvalid) &&
		shouldUseReverseSuffixSet(literals, suffixLiterals) {
		return UseReverseSuffixSet
	}

	// No prefix or suffix - try inner literal (for patterns like `.*keyword.*`)
	innerInfo := extractor.ExtractInnerForReverseSearch(re)
	if innerInfo != nil {
		if innerInfo.Literals.IsPartialCoverage() {
			return 0
		}
		lcp := innerInfo.Literals.LongestCommonPrefix()
		// Single-character inner literals like "@" can be effective for email patterns
		// because: (1) Match() is fast with memchr prefilter, (2) Find() uses
		// early return optimization. ReverseInner detects quadratic behavior
		// and falls back to Core when needed.
		//
		// EXCEPTION: For digit-lead patterns like `\d+\.\d+\.\d+`, single-byte
		// inner literals (like ".") have high frequency in typical text.
		// DigitPrefilter is 3.8x faster for these patterns (Issue #75).
		if len(lcp) == 1 && isDigitLeadPattern(re) {
			return 0 // Let DigitPrefilter handle digit-lead patterns
		}
		if len(lcp) >= 1 {
			// Use whitelist approach: only enable ReverseInner for patterns
			// where reverse search is proven to work correctly.
			// Patterns like "A*20*" have Star of Literal, not AnyChar wildcard.
			if !reverseInnerSafe(re, innerInfo.PrefixAST) {
				return 0 // Fall through to other strategies
			}
			return UseReverseInner // Inner literal available - use ReverseInner
		}
	}

	return 0 // No suitable reverse strategy
}

// isSimpleCharClass checks if a regexp is a simple character class pattern
// like [0-9], \d, \w, etc. that doesn't benefit from DFA overhead.
// Returns true for patterns that are just repeats of character classes.
//
// This also handles patterns with capture groups wrapping character classes,
// like (a|b|c)+ which Go's parser optimizes to Plus(Capture(CharClass)).
// BoundedBacktracker can handle capture groups efficiently (they're epsilon
// transitions in the NFA), and is 3-7x faster than PikeVM for these patterns.
func isSimpleCharClass(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}

	switch re.Op {
	case syntax.OpCharClass:
		// Direct character class like [0-9] or \d
		return true
	case syntax.OpPlus, syntax.OpStar, syntax.OpQuest, syntax.OpRepeat:
		// Repeat of character class like [0-9]+ or \d*
		if len(re.Sub) == 1 {
			return isSimpleCharClass(re.Sub[0])
		}
	case syntax.OpConcat:
		// Allow concatenations of character classes like [0-9]+[a-z]+
		// but only if all are simple
		for _, sub := range re.Sub {
			if !isSimpleCharClass(sub) {
				return false
			}
		}
		return true
	case syntax.OpCapture:
		// Look through capture groups - (a|b|c)+ parses as Plus(Capture(CharClass))
		// BoundedBacktracker handles captures correctly (epsilon transitions)
		if len(re.Sub) == 1 {
			return isSimpleCharClass(re.Sub[0])
		}
	}
	return false
}

// literalAnalysis contains the results of analyzing literals for strategy selection.
type literalAnalysis struct {
	hasGoodLiterals        bool // Good prefix literal (LCP >= MinLiteralLen)
	hasTeddyLiterals       bool // Suitable for Teddy (2-32 patterns, each >= 3 bytes)
	hasAhoCorasickLiterals bool // Suitable for Aho-Corasick (>32 patterns, each >= 1 byte)
	hasAnchors             bool // Pattern has any anchors (^, $, \b)
	hasNonLineAnchors      bool // Pattern has anchors other than (?m)^ (\b, $, \A, \z)
}

// selectLiteralStrategy selects strategy based on literal analysis.
// Returns 0 if no literal-based strategy is suitable.
// This is a helper function to reduce cyclomatic complexity in SelectStrategy.
func selectLiteralStrategy(literals *literal.Seq, litAnalysis literalAnalysis) Strategy {
	if literals == nil || literals.IsPartialCoverage() {
		return 0
	}

	// Exact literal alternations → use Teddy directly (literal engine bypass)
	// Patterns like "(foo|bar|baz)" where all literals are complete don't need
	// DFA verification - Teddy.Find() returns exact matches.
	// Speedup: 50-250x by skipping all DFA/NFA construction overhead.
	//
	// For (?m)^ multiline anchors: adjustForAnchors() wraps the prefilter with
	// WrapLineAnchor which adds O(1) line-start verification. This makes Teddy
	// safe for (?m)^ patterns — no DFA needed.
	// Only block Teddy for non-line anchors (\b, $, \A, \z) that need DFA verify.
	if litAnalysis.hasTeddyLiterals && literals.AllComplete() && !litAnalysis.hasNonLineAnchors {
		return UseTeddy
	}

	// Large literal alternations → use Aho-Corasick (extends literal engine bypass)
	// Patterns with >32 literals exceed Teddy's capacity but Aho-Corasick handles
	// thousands of patterns with O(n) matching time.
	// Speedup: 50-500x by using dense array transitions (~1.6 GB/s throughput).
	// Aho-Corasick runs directly on the raw automaton without anchor wrappers,
	// so it cannot be used when the pattern contains any anchor assertions.
	if litAnalysis.hasAhoCorasickLiterals && literals.AllComplete() && !litAnalysis.hasAnchors {
		return UseAhoCorasick
	}

	return 0
}

// hasAnchorAssertions checks if the regex AST contains position assertions
// (^, $, \b, \B) that require verification beyond literal matching.
// When anchors are present, UseTeddy (literal-only engine) cannot be used
// because it doesn't verify anchor constraints.
func hasAnchorAssertions(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	switch re.Op {
	case syntax.OpBeginLine, syntax.OpEndLine,
		syntax.OpBeginText, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return true
	}
	for _, sub := range re.Sub {
		if hasAnchorAssertions(sub) {
			return true
		}
	}
	return false
}

// hasMultilineLineAnchor returns true if the pattern has (?m)^ or (?m)$ —
// multiline line anchors that DFA can't verify (needs NFA).
// Single-line ^ (BeginText) and $ (EndText) are handled by DFA.
func hasMultilineLineAnchor(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	if re.Op == syntax.OpBeginLine || re.Op == syntax.OpEndLine {
		return true // BeginLine/EndLine = multiline anchors
	}
	for _, sub := range re.Sub {
		if hasMultilineLineAnchor(sub) {
			return true
		}
	}
	return false
}

// canMatchEmpty returns true if the regex can match the empty string.
// Patterns like `.*`, `a*`, `(a|)`, `\d*` can match empty.
// Used to prevent DFA-based strategies for these patterns in FindAll,
// where DFA cache clear causes incorrect positions for empty matches.
func canMatchEmpty(re *syntax.Regexp) bool {
	if re == nil {
		return true
	}
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpNoMatch:
		return true
	case syntax.OpLiteral, syntax.OpCharClass, syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return false
	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return true // assertions match without consuming
	case syntax.OpCapture:
		return canMatchEmpty(re.Sub[0])
	case syntax.OpStar, syntax.OpQuest:
		return true // zero repetitions match empty
	case syntax.OpPlus:
		return canMatchEmpty(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min == 0 || canMatchEmpty(re.Sub[0])
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			if !canMatchEmpty(sub) {
				return false
			}
		}
		return true
	case syntax.OpAlternate:
		for _, sub := range re.Sub {
			if canMatchEmpty(sub) {
				return true
			}
		}
		return false
	}
	return false
}

// analyzeLiterals checks if literals are suitable for prefiltering.
// This is a helper function to reduce cyclomatic complexity in SelectStrategy.
func analyzeLiterals(literals *literal.Seq, config Config) literalAnalysis {
	result := literalAnalysis{}

	if literals == nil || literals.IsEmpty() || literals.IsPartialCoverage() {
		return result
	}

	// Check longest common prefix (for single-literal prefilter like Memmem)
	lcp := literals.LongestCommonPrefix()
	if len(lcp) >= config.MinLiteralLen {
		result.hasGoodLiterals = true
	}

	// Check for Teddy prefilter suitability (2-64 literals, each >= 3 bytes)
	// Teddy doesn't need common prefix - it can search for multiple distinct literals.
	// This enables fast alternation pattern matching: (foo|bar|baz|qux)
	//
	// Slim Teddy (SSSE3, 8 buckets): 2-32 patterns - optimal, uses SIMD
	// Fat Teddy (AVX2, 16 buckets): 33-64 patterns - uses SIMD or scalar fallback
	//
	// For >64 patterns, use Aho-Corasick.
	litCount := literals.Len()
	if litCount >= 2 && litCount <= 64 {
		allLongEnough := true
		for i := 0; i < litCount; i++ {
			if len(literals.Get(i).Bytes) < 3 {
				allLongEnough = false
				break
			}
		}
		if allLongEnough {
			result.hasTeddyLiterals = true
		}
	}

	// Check for Aho-Corasick suitability (>64 literals, each >= 1 byte)
	// Aho-Corasick handles large pattern sets efficiently with O(n) matching.
	// This extends the "literal engine bypass" optimization beyond Teddy's 64 pattern limit.
	if litCount > 64 {
		allNonEmpty := true
		for i := 0; i < litCount; i++ {
			if len(literals.Get(i).Bytes) < 1 {
				allNonEmpty = false
				break
			}
		}
		if allNonEmpty {
			result.hasAhoCorasickLiterals = true
		}
	}

	return result
}

// hasWordBoundaryAnchorCombo returns true if the pattern combines word boundary
// assertions (\b, \B) with anchors (^, $) in a way that causes DFA correctness issues.
// Example: `\b^` matches in stdlib but DFA fails to handle the assertion combo.
func hasWordBoundaryAnchorCombo(re *syntax.Regexp) bool {
	return hasWordBoundary(re) && hasAnchorAssertions(re)
}

// hasCaseInsensitiveUnicode returns true if the pattern uses case-insensitive (?i)
// flag with non-ASCII characters. DFA may produce incorrect results for case-folded
// Unicode (e.g., `(?i)привет` matching "ПРИВЕТ" returns partial match).
func hasCaseInsensitiveUnicode(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	// Check if this node has FoldCase flag AND contains non-ASCII literals
	if re.Flags&syntax.FoldCase != 0 {
		for _, r := range re.Rune {
			if r > 127 {
				return true
			}
		}
	}
	for _, sub := range re.Sub {
		if hasCaseInsensitiveUnicode(sub) {
			return true
		}
	}
	return false
}

// SelectStrategy analyzes the NFA and literals to choose the best execution strategy.
//
// Algorithm:
//  1. If end-anchored ($ or \z) and not start-anchored → UseReverseAnchored
//  2. If DFA disabled in config → UseNFA
//  3. If NFA is tiny (< 20 states) → UseDFA (tagged start states enable pure DFA)
//  4. If simple character class pattern without literals → UseNFA (DFA overhead not worth it)
//  5. If good literals exist → UseDFA (prefilter + DFA is fastest)
//  6. If NFA is large (> 100 states) → UseDFA (essential for performance)
//  7. Otherwise → UseBoth (adaptive)
//
// "Good literals" means:
//   - At least one literal exists
//   - Longest common prefix (LCP) length >= MinLiteralLen
//   - This enables effective prefiltering
//
// Parameters:
//   - n: the compiled NFA to analyze
//   - re: the parsed regexp (for anchor detection, can be nil)
//   - literals: extracted prefix literals (can be nil)
//   - config: meta-engine configuration
//
// Example:
//
//	strategy := meta.SelectStrategy(nfa, re, literals, config)
//	switch strategy {
//	case meta.UseNFA:
//	    // Use PikeVM only
//	case meta.UseDFA:
//	    // Use Lazy DFA
//	case meta.UseReverseAnchored:
//	    // Use reverse search
//	case meta.UseBoth:
//	    // Adaptive
//	}
//
//nolint:cyclop // Strategy selection has many cases by design
func SelectStrategy(n *nfa.NFA, re *syntax.Regexp, literals *literal.Seq, config Config) Strategy {
	// Check for end-anchored patterns (highest priority optimization)
	// Pattern must:
	//   1. Be anchored at end ($ or \z)
	//   2. NOT be anchored at start (^ or \A)
	//   3. Have DFA enabled
	// This converts O(n*m) forward search to O(m) reverse search
	//
	// Note: We must avoid UseReverseAnchored for patterns that contain any start
	// anchor (^ or \A), even in alternations like `^a?$|^b?$`. The reverse DFA
	// cannot properly handle start anchors and would produce false positives.
	// The same goes for word boundaries (\b, \B) and the invalid-UTF-8 guard,
	// which the reverse NFA drops: `word\B$` would match "word" and `.$` would
	// match a continuation byte inside a valid rune.
	isStartAnchored := n.IsAlwaysAnchored()
	isEndAnchored := re != nil && nfa.IsPatternEndAnchored(re)
	hasStartAnchor := re != nil && nfa.IsPatternStartAnchored(re)

	if re != nil && config.EnableDFA && isEndAnchored && !isStartAnchored && !hasStartAnchor &&
		!hasWordBoundary(re) && !hasUnsafeLookInvalidUTF8(re) {
		// Perfect candidate for reverse search
		// Example: "pattern.*suffix$" on large haystack
		// Forward: O(n*m) tries, Reverse: O(m) one try
		return UseReverseAnchored
	}

	// START-ANCHORED OPTIMIZATION (Rust regex-automata approach)
	// For patterns anchored at start (^ or \A), skip Lazy DFA overhead.
	// Rationale: Only position 0 can match, so DFA construction overhead is wasteful.
	// Rust uses: OnePass → BoundedBacktracker → PikeVM for anchored patterns.
	//
	// Benefits:
	//   - Zero state construction overhead (vs Lazy DFA building states per byte)
	//   - BoundedBacktracker is optimized for single-position verification
	//   - 2-5x faster than Lazy DFA for anchored alternations like ^(a|b|c)
	//
	// Note on Issue #79: ^/.*[\w-]+\.php is slower than stdlib due to UTF-8 state
	// explosion (39 NFA states for `.`). This requires V11-002 (ASCII runtime detection)
	// or V11-003 (Daciuk's algorithm) to fix - not DFA (which is actually slower due
	// to lazy state construction overhead).
	//
	// Applies to BOTH:
	//   - Pure start-anchored: ^pattern (can match at pos 0 only)
	//   - Both-anchored: ^pattern$ (can match at pos 0, must end at end)
	// Both cases benefit from skipping DFA - match position is fully determined.
	if isStartAnchored {
		// HIGHEST PRIORITY: Check for anchored literal patterns (^prefix.*suffix$)
		// These patterns can use O(1) specialized matching (50-90x faster than stdlib).
		// Detection via DetectAnchoredLiteral analyzes AST for:
		//   - Both anchors (^ and $)
		//   - Wildcard (.* or .+)
		//   - Literal suffix (required)
		//   - Optional prefix and charclass bridge
		// Reference: https://github.com/coregx/coregex/issues/79
		if isEndAnchored && DetectAnchoredLiteral(re) != nil {
			return UseAnchoredLiteral
		}

		return UseBoundedBacktracker
	}

	// Check for inner/suffix literal optimizations (second priority)
	// Delegated to helper function to reduce cyclomatic complexity
	if strategy := selectReverseStrategy(n, re, literals, config); strategy != 0 {
		return strategy
	}

	// If DFA disabled, always use NFA
	if !config.EnableDFA {
		return UseNFA
	}

	// Analyze NFA size and literals
	nfaSize := n.States()
	litAnalysis := analyzeLiterals(literals, config)
	litAnalysis.hasAnchors = hasAnchorAssertions(re)
	litAnalysis.hasNonLineAnchors = litAnalysis.hasAnchors &&
		(hasNonLineAnchors(re) || !isAlwaysLineStartAnchored(re))

	// Check for simple char_class+ patterns (HIGHEST priority for character class patterns)
	// Patterns like [\w]+, [a-z]+, \d+ use CharClassSearcher: 14-17x faster than BoundedBacktracker
	// This must come BEFORE BoundedBacktracker check because CharClassSearcher is much faster
	// for the simple case (no concatenations, no capture groups).
	if !litAnalysis.hasGoodLiterals && !litAnalysis.hasTeddyLiterals && nfa.IsSimpleCharClassPlus(re) {
		return UseCharClassSearcher
	}

	// Check for concatenated char class patterns like [a-zA-Z]+[0-9]+
	// Uses sequential lookup tables for 5-6x speedup over BoundedBacktracker.
	// Must come AFTER CharClassSearcher (single char class) but BEFORE BoundedBacktracker.
	// Reference: https://github.com/coregx/coregex/issues/72
	if !litAnalysis.hasGoodLiterals && !litAnalysis.hasTeddyLiterals && nfa.IsCompositeCharClassPattern(re) {
		return UseCompositeSearcher
	}

	// Check for complex character class patterns (concatenations, captures) without literals
	// Patterns like [0-9]+[a-z]+ or (a|b|c)+ benefit from BoundedBacktracker:
	// 2-4x faster than PikeVM due to bit-vector visited tracking instead of SparseSet.
	if !litAnalysis.hasGoodLiterals && !litAnalysis.hasTeddyLiterals && isSimpleCharClass(re) {
		return UseBoundedBacktracker
	}

	// Check for exact literal alternations (Teddy, Aho-Corasick)
	// Delegated to helper function to reduce cyclomatic complexity.
	if strategy := selectLiteralStrategy(literals, litAnalysis); strategy != 0 {
		return strategy
	}

	// Check for simple digit-lead patterns before general DFA routing.
	// Patterns like `\d+\.\d+\.\d+` (14 NFA states) benefit more from
	// DigitPrefilter than DFA because SIMD digit scanning skips
	// non-digit regions entirely.
	if shouldUseDigitPrefilter(re, nfaSize, config) {
		return UseDigitPrefilter
	}

	// Small NFA (< 20 states): use pure DFA (no PikeVM verification).
	// With tagged start states (Rust LazyStateID approach), DFA search handles
	// prefilter correctly: start-tagged states always enter slow path for
	// prefilter skip-ahead. This eliminates the O(n^2) that previously blocked
	// UseDFA routing.
	// Benchmarked: UseDFA is 7x faster than UseBoth for 10-14 state NFA on
	// large inputs (7.2 MB), because UseBoth still uses PikeVM verification.
	// Guards: some patterns have DFA issues — keep UseNFA for those.
	if nfaSize < 20 {
		if hasCaseInsensitiveUnicode(re) || hasWordBoundaryAnchorCombo(re) || canMatchEmpty(re) || hasMultilineLineAnchor(re) {
			return UseNFA
		}
		return UseDFA
	}

	// Patterns that can match empty string (e.g., `.*`, `a*`, `(a|)`) must use
	// NFA for FindAll correctness. DFA cache clear during FindAll loop causes
	// incorrect match positions when the pattern matches empty strings at
	// arbitrary positions. PikeVM handles this correctly.
	if !litAnalysis.hasGoodLiterals && !litAnalysis.hasTeddyLiterals && canMatchEmpty(re) {
		return UseNFA
	}

	// Good literals on larger NFA → use prefilter + DFA (best performance)
	// Patterns like "ABXBYXCX" or "(foo|foobar)\d+" benefit massively from:
	//  1. Prefilter finds literal candidates quickly (5-50x speedup)
	//  2. DFA verifies with O(n) deterministic scan
	// BUT: very large NFAs cause DFA cache thrashing even with prefilter —
	// incomplete literals mean DFA must explore many states per candidate.
	// Threshold 250 accommodates (?i) case-fold expansion via SimpleFold
	// orbits (adds ~3-10% NFA states for non-ASCII fold equivalents).
	if litAnalysis.hasGoodLiterals || litAnalysis.hasTeddyLiterals {
		if nfaSize > 250 && !literals.AllComplete() {
			return UseNFA
		}
		return UseDFA
	}

	// Large NFA without literals → use NFA (PikeVM) instead of DFA.
	// Without a prefilter, DFA on large NFAs causes cache thrashing:
	// lazy state construction generates thousands of states that don't fit
	// in cache. PikeVM is O(n*states) but avoids DFA construction overhead.
	// Example: (?i)\b(eval|system|exec|...)\b has 243 NFA states — DFA
	// cache thrashing makes it 88,000x slower than stdlib. PikeVM is ~1x.
	// Issue #137: https://github.com/coregx/coregex/issues/137
	if nfaSize > 100 {
		return UseNFA
	}

	// Medium NFA without strong characteristics → adaptive
	// Try DFA first (may hit cache), fallback to NFA if cache fills.
	// This handles patterns like "a*b*c*" where DFA may or may not help.
	return UseBoth
}

// strategyReasons maps simple strategies to their reason strings.
// This reduces cyclomatic complexity by avoiding switch cases for constant-return strategies.
var strategyReasons = map[Strategy]string{
	UseBoth:                   "adaptive strategy (medium complexity pattern)",
	UseReverseAnchored:        "reverse search for end-anchored pattern (O(m) instead of O(n*m))",
	UseReverseSuffix:          "suffix literal prefilter + reverse DFA (10-100x for patterns like .*\\.txt)",
	UseOnePass:                "one-pass DFA for anchored pattern with captures (10-20x over PikeVM)",
	UseReverseInner:           "inner literal prefilter + bidirectional DFA (10-100x for patterns like ERROR.*connection.*timeout)",
	UseTeddy:                  "Teddy multi-pattern prefilter for exact literal alternation (50-250x by skipping DFA)",
	UseReverseSuffixSet:       "Teddy multi-suffix prefilter for suffix alternation (5-10x for patterns like .*\\.(txt|log|md))",
	UseCharClassSearcher:      "specialized lookup-table searcher for char_class+ patterns (14-17x faster than BoundedBacktracker)",
	UseCompositeSearcher:      "sequential lookup tables for concatenated char classes (5-6x faster than BoundedBacktracker)",
	UseDigitPrefilter:         "SIMD digit scanner for digit-lead alternation patterns (5-10x for IP address patterns)",
	UseAhoCorasick:            "Aho-Corasick automaton for large literal alternations (50-500x for >32 pattern sets)",
	UseAnchoredLiteral:        "O(1) specialized matching for ^prefix.*suffix$ patterns (50-90x faster than stdlib)",
	UseMultilineReverseSuffix: "line-aware suffix prefilter for multiline patterns (5-20x for (?m)^.*\\.php patterns)",
}

// StrategyReason provides a human-readable explanation for strategy selection.
//
// This is useful for debugging and performance tuning.
//
// Example:
//
//	strategy := meta.SelectStrategy(nfa, literals, config)
//	reason := meta.StrategyReason(strategy, nfa, literals, config)
//	log.Printf("Using %s: %s", strategy, reason)
func StrategyReason(strategy Strategy, n *nfa.NFA, literals *literal.Seq, config Config) string {
	// Check simple strategies first (constant-return)
	if reason, ok := strategyReasons[strategy]; ok {
		return reason
	}

	// Handle strategies that need context-dependent reasons
	return strategyReasonComplex(strategy, n, literals, config)
}

// strategyReasonComplex handles strategies with context-dependent reason strings.
// This is a helper function to reduce cyclomatic complexity in StrategyReason.
func strategyReasonComplex(strategy Strategy, n *nfa.NFA, literals *literal.Seq, config Config) string {
	nfaSize := n.States()

	switch strategy {
	case UseNFA:
		if !config.EnableDFA {
			return "DFA disabled in configuration"
		}
		if nfaSize < 20 {
			return "tiny NFA (< 20 states) with empty-match or special guards"
		}
		return "no good literals and small NFA"

	case UseDFA:
		if nfaSize < 20 {
			return "tiny NFA (< 20 states), pure DFA with tagged start states"
		}
		if literals != nil && !literals.IsEmpty() {
			lcp := literals.LongestCommonPrefix()
			if len(lcp) >= config.MinLiteralLen {
				return "good literals available for prefilter + DFA"
			}
		}
		if nfaSize > 100 {
			return "large NFA (> 100 states), prefilter + DFA"
		}
		return "DFA selected for performance"

	case UseBoundedBacktracker:
		if n.IsAlwaysAnchored() {
			return "bounded backtracker for start-anchored pattern (Rust approach: skip DFA for single-position check)"
		}
		return "bounded backtracker for simple character class pattern (2-4x faster than PikeVM)"

	default:
		return "unknown strategy"
	}
}
