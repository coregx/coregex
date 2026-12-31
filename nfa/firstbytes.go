package nfa

import (
	"regexp/syntax"
	"unicode"
	"unicode/utf8"
)

// FirstByteSet represents the set of bytes that can start a match.
// Used for O(1) early rejection of non-matching inputs.
type FirstByteSet struct {
	// bytes is a 256-bit lookup table for O(1) membership test
	bytes [256]bool
	// count is the number of valid first bytes (0-256)
	count int
	// complete is true if this set is exhaustive (pattern cannot start with other bytes)
	complete bool
}

// Contains returns true if b can be the first byte of a match.
func (f *FirstByteSet) Contains(b byte) bool {
	return f.bytes[b]
}

// Count returns the number of possible first bytes.
func (f *FirstByteSet) Count() int {
	return f.count
}

// IsComplete returns true if this set is exhaustive.
func (f *FirstByteSet) IsComplete() bool {
	return f.complete
}

// IsUseful returns true if this prefilter can reject inputs.
// Returns false if:
//   - All 256 bytes are valid (e.g., for .* patterns)
//   - No bytes are valid (e.g., for ^ patterns that match empty at position 0)
//   - Set is incomplete (pattern may match starting with unknown bytes)
func (f *FirstByteSet) IsUseful() bool {
	return f.complete && f.count > 0 && f.count < 256
}

// ExtractFirstBytes extracts the set of possible first bytes from a pattern.
// Returns nil if the pattern is too complex or can match empty string.
//
// This is used for O(1) early rejection of non-matching inputs in anchored patterns.
// For example, for ^(\d+|UUID|hex32):
//   - Valid first bytes: 0-9, 'U', 'h'
//   - Any other first byte → immediate rejection
func ExtractFirstBytes(re *syntax.Regexp) *FirstByteSet {
	if re == nil {
		return nil
	}

	result := &FirstByteSet{complete: true}
	ok, nullable := extractFirstBytesRecursive(re, result, 0)
	if !ok || nullable {
		return nil
	}

	return result
}

const maxFirstBytesDepth = 20

func addRuneFirstByte(r rune, result *FirstByteSet) {
	if r < 0x80 {
		if !result.bytes[byte(r)] {
			result.bytes[byte(r)] = true
			result.count++
		}
	} else {
		var buf [utf8.UTFMax]byte
		utf8.EncodeRune(buf[:], r)
		if !result.bytes[buf[0]] {
			result.bytes[buf[0]] = true
			result.count++
		}
		result.complete = false
	}
}

func extractFirstBytesLiteral(re *syntax.Regexp, result *FirstByteSet) bool {
	if len(re.Rune) == 0 {
		return false
	}
	r := re.Rune[0]
	addRuneFirstByte(r, result)
	if re.Flags&syntax.FoldCase != 0 {
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			addRuneFirstByte(f, result)
		}
	}
	return true
}

func extractFirstBytesCharClass(re *syntax.Regexp, result *FirstByteSet) bool {
	if len(re.Rune) == 0 {
		return false
	}
	for i := 0; i < len(re.Rune); i += 2 {
		lo, hi := re.Rune[i], re.Rune[i+1]
		if lo >= 0x80 {
			var buf [utf8.UTFMax]byte
			utf8.EncodeRune(buf[:], lo)
			leadLo := buf[0]
			utf8.EncodeRune(buf[:], hi)
			leadHi := buf[0]
			for b := leadLo; b <= leadHi; b++ {
				if !result.bytes[b] {
					result.bytes[b] = true
					result.count++
				}
			}
			result.complete = false
			continue
		}
		asciiHi := hi
		if asciiHi >= 0x80 {
			asciiHi = 0x7F
			result.complete = false
			for b := byte(0xC2); b <= 0xF4; b++ {
				if !result.bytes[b] {
					result.bytes[b] = true
					result.count++
				}
			}
		}
		for r := lo; r <= asciiHi; r++ {
			if !result.bytes[byte(r)] {
				result.bytes[byte(r)] = true
				result.count++
			}
		}
	}
	return result.count > 0
}

// extractFirstBytesRecursive populates result with possible first bytes of re.
// ok is false when first bytes cannot be reliably determined.
// nullable is true when re can match the empty string (zero bytes consumed),
// in which case a parent OpConcat must also inspect subsequent sub-expressions
// and top-level ExtractFirstBytes must reject the pattern.
func extractFirstBytesRecursive(re *syntax.Regexp, result *FirstByteSet, depth int) (ok, nullable bool) {
	if depth > maxFirstBytesDepth {
		return false, false
	}

	switch re.Op {
	case syntax.OpLiteral:
		if len(re.Rune) == 0 {
			return true, true
		}
		return extractFirstBytesLiteral(re, result), false

	case syntax.OpCharClass:
		return extractFirstBytesCharClass(re, result), false

	case syntax.OpAnyCharNotNL:
		addAllBytesExcept(result, '\n')
		return true, false

	case syntax.OpAnyChar:
		addAllBytes(result)
		return true, false

	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpBeginText,
		syntax.OpEndLine, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		// Zero-width ops consume no bytes: valid, but nullable.
		return true, true

	case syntax.OpCapture, syntax.OpPlus:
		if len(re.Sub) != 1 {
			return false, false
		}
		return extractFirstBytesRecursive(re.Sub[0], result, depth+1)

	case syntax.OpConcat:
		return extractFirstBytesConcat(re.Sub, result, depth+1)

	case syntax.OpAlternate:
		return extractFirstBytesAlternate(re.Sub, result, depth+1)

	case syntax.OpStar, syntax.OpQuest:
		// *, ? can match empty, not suitable for first-byte prefilter
		result.complete = false
		return false, false

	case syntax.OpRepeat:
		// {n,m}: if n > 0, first bytes are from sub
		if re.Min == 0 || len(re.Sub) != 1 {
			result.complete = false
			return false, false
		}
		return extractFirstBytesRecursive(re.Sub[0], result, depth+1)

	default:
		// Unknown op, bail out
		return false, false
	}
}

func addAllBytesExcept(result *FirstByteSet, excluded byte) {
	for i := 0; i < 256; i++ {
		if byte(i) != excluded && !result.bytes[byte(i)] {
			result.bytes[byte(i)] = true
			result.count++
		}
	}
}

func addAllBytes(result *FirstByteSet) {
	for i := 0; i < 256; i++ {
		if !result.bytes[byte(i)] {
			result.bytes[byte(i)] = true
			result.count++
		}
	}
}

func extractFirstBytesConcat(subs []*syntax.Regexp, result *FirstByteSet, depth int) (ok, nullable bool) {
	for _, sub := range subs {
		subOK, subNullable := extractFirstBytesRecursive(sub, result, depth)
		if !subOK {
			return false, false
		}
		if !subNullable {
			return true, false
		}
	}
	return true, true
}

func extractFirstBytesAlternate(subs []*syntax.Regexp, result *FirstByteSet, depth int) (ok, nullable bool) {
	if len(subs) == 0 {
		return false, false
	}
	anyNullable := false
	for _, sub := range subs {
		subOK, subNullable := extractFirstBytesRecursive(sub, result, depth)
		if !subOK {
			return false, false
		}
		if subNullable {
			anyNullable = true
		}
	}
	return true, anyNullable
}
