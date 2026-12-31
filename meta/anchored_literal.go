// Package meta implements the meta-engine orchestrator.
//
// anchored_literal.go implements the UseAnchoredLiteral strategy for patterns
// matching the form: ^[prefix].*[charclass+]suffix$
//
// The matcher compares the literal ends, verifies an optional ASCII class,
// and scans for a newline only when the wildcard excludes it.
//
// Example patterns:
//   - ^/.*[\w-]+\.php$  → prefix="/", charclass=[\w-], suffix=".php"
//   - ^.*\.txt$         → no prefix, no charclass, suffix=".txt"
//   - ^https?://.*$     → NOT eligible (no suffix literal)

package meta

import (
	"bytes"
	"regexp/syntax"
	"unicode/utf8"
)

// AnchoredLiteralInfo contains extracted components for fast matching.
// This is used by the UseAnchoredLiteral strategy.
type AnchoredLiteralInfo struct {
	// Prefix is the required prefix literal (may be empty).
	// For ^/.*\.php$, this is "/".
	Prefix []byte

	// Suffix is the required suffix literal (always non-empty).
	// For ^/.*\.php$, this is ".php".
	Suffix []byte

	// CharClassTable is a 256-byte lookup table for the charclass bridge.
	// For [\w-], table[c] is true for [A-Za-z0-9_-].
	// nil if no charclass bridge required.
	CharClassTable *[256]bool

	// CharClassMin is the minimum count of charclass matches required.
	// Usually 1 for charclass+.
	CharClassMin int

	// WildcardMin is 0 for .* or 1 for .+
	WildcardMin int

	// WildcardDotall is true when the wildcard can consume a newline.
	WildcardDotall bool

	// MinLength is the minimum input length for a possible match.
	// Calculated as: len(Prefix) + WildcardMin + CharClassMin + len(Suffix)
	MinLength int
}

// DetectAnchoredLiteral analyzes a regex AST to detect patterns suitable
// for the UseAnchoredLiteral strategy.
//
// Pattern structure (all variations):
//
//	^prefix.*charclass+suffix$   (full form)
//	^prefix.*suffix$             (no charclass bridge)
//	^.*suffix$                   (no prefix)
//	^prefix.+suffix$             (.+ instead of .*)
//
// Requirements:
//   - Requires text anchors (\A and \z, or ^ and $ outside multiline mode)
//   - Requires one .* or .+ wildcard
//   - Requires a case-sensitive literal suffix and permits an ASCII class before it
//
// Returns nil if pattern doesn't match the required structure.
func DetectAnchoredLiteral(re *syntax.Regexp) *AnchoredLiteralInfo {
	if re == nil || re.Op != syntax.OpConcat || len(re.Sub) < 4 {
		return nil
	}
	subs := re.Sub
	if !isStartAnchor(subs[0]) || !isEndAnchor(subs[len(subs)-1]) {
		return nil
	}

	// Work backwards from the required suffix and optional ASCII class.
	suffix := extractLiteral(subs[len(subs)-2])
	if len(suffix) == 0 {
		return nil
	}
	info := &AnchoredLiteralInfo{Suffix: suffix}
	wildcardIdx := len(subs) - 3
	if bridge := subs[wildcardIdx]; isCharClassPlus(bridge) {
		info.CharClassTable = buildCharClassTable(bridge.Sub[0])
		if info.CharClassTable == nil {
			return nil
		}
		info.CharClassMin = 1
		wildcardIdx--
	}

	wildcard := subs[wildcardIdx]
	if !isGreedyWildcard(wildcard) {
		return nil
	}
	info.WildcardMin = getWildcardMin(wildcard)
	info.WildcardDotall = wildcard.Sub[0].Op == syntax.OpAnyChar

	for _, sub := range subs[1:wildcardIdx] {
		lit := extractLiteral(sub)
		if lit == nil {
			return nil
		}
		info.Prefix = append(info.Prefix, lit...)
	}
	info.MinLength = len(info.Prefix) + info.WildcardMin + info.CharClassMin + len(info.Suffix)
	return info
}

// Only text anchors guarantee that a match spans the entire input.
func isStartAnchor(re *syntax.Regexp) bool {
	return re.Op == syntax.OpBeginText
}

func isEndAnchor(re *syntax.Regexp) bool {
	return re.Op == syntax.OpEndText
}

// isGreedyWildcard recognizes .* and .+. Lazy variants are also safe because
// the match spans the whole input and there are no captures to disambiguate.
func isGreedyWildcard(re *syntax.Regexp) bool {
	if re.Op != syntax.OpStar && re.Op != syntax.OpPlus {
		return false
	}
	if len(re.Sub) != 1 {
		return false
	}
	sub := re.Sub[0]
	return sub.Op == syntax.OpAnyChar || sub.Op == syntax.OpAnyCharNotNL
}

// getWildcardMin returns 0 for * or 1 for +.
func getWildcardMin(re *syntax.Regexp) int {
	if re.Op == syntax.OpPlus {
		return 1
	}
	return 0
}

// isCharClassPlus returns true if re is charclass+.
func isCharClassPlus(re *syntax.Regexp) bool {
	if re.Op != syntax.OpPlus {
		return false
	}
	if len(re.Sub) != 1 {
		return false
	}
	return re.Sub[0].Op == syntax.OpCharClass
}

// extractLiteral returns the unique UTF-8 encoding of a case-sensitive literal.
// U+FFFD also matches any invalid UTF-8 byte, so it has no unique encoding.
func extractLiteral(re *syntax.Regexp) []byte {
	if re.Op != syntax.OpLiteral || re.Flags&syntax.FoldCase != 0 {
		return nil
	}
	result := make([]byte, 0, len(re.Rune))
	for _, r := range re.Rune {
		if r == utf8.RuneError || !utf8.ValidRune(r) {
			return nil
		}
		result = utf8.AppendRune(result, r)
	}
	return result
}

// buildCharClassTable accepts only ASCII classes. Every matching rune must
// occupy exactly one byte, and UTF-8 continuation bytes must never match.
func buildCharClassTable(re *syntax.Regexp) *[256]bool {
	if re.Op != syntax.OpCharClass || !classRangesASCIIOnly(re.Rune) {
		return nil
	}

	var table [256]bool
	for i := 0; i < len(re.Rune); i += 2 {
		for c := re.Rune[i]; c <= re.Rune[i+1]; c++ {
			table[c] = true
		}
	}
	return &table
}

// MatchAnchoredLiteral reports whether input matches the fully anchored pattern.
// It checks fixed bytes at both ends and uses a byte search for non-dotall wildcards.
func MatchAnchoredLiteral(input []byte, info *AnchoredLiteralInfo) bool {
	if len(input) < info.MinLength || !bytes.HasPrefix(input, info.Prefix) || !bytes.HasSuffix(input, info.Suffix) {
		return false
	}

	// The literal ends and ASCII class guarantee rune boundaries. A nonempty
	// wildcard thus contains at least one rune, even for invalid UTF-8.
	end := len(input) - len(info.Suffix)
	split := end - info.CharClassMin
	minSplit := len(info.Prefix) + info.WildcardMin
	if split < minSplit {
		return false
	}

	if table := info.CharClassTable; table != nil {
		for _, b := range input[split:end] {
			if !table[b] {
				return false
			}
		}
		// Only a class that accepts LF can absorb a newline from the wildcard.
		// Extend the class to the earliest legal split. Any LF left before
		// that split would also be present at every later split.
		if !info.WildcardDotall && table['\n'] {
			for split > minSplit && table[input[split-1]] {
				split--
			}
		}
	}
	return info.WildcardDotall || bytes.IndexByte(input[len(info.Prefix):split], '\n') < 0
}
