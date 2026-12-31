// Package literal provides types and operations for extracting literal sequences
// from regex patterns for prefilter optimization.
package literal

import (
	"regexp/syntax"
	"unicode"
	"unicode/utf8"
)

// ExtractorConfig configures literal extraction limits.
//
// These limits prevent excessive extraction from complex patterns:
//   - MaxLiterals: prevents memory bloat from alternations like (a|b|c|d|...)
//   - MaxLiteralLen: prevents extracting very long literals that hurt cache locality
//   - MaxClassSize: prevents expanding large character classes like [a-z]
//
// Example:
//
//	config := literal.ExtractorConfig{
//	    MaxLiterals:   64,
//	    MaxLiteralLen: 64,
//	    MaxClassSize:  10,
//	}
//	extractor := literal.New(config)
type ExtractorConfig struct {
	// MaxLiterals limits the maximum number of literals to extract.
	// For patterns with many alternations like (a|b|c|...|z), this prevents
	// unbounded memory growth. Default: 64.
	MaxLiterals int

	// MaxLiteralLen limits the maximum length of each extracted literal.
	// Very long literals hurt prefilter performance due to cache misses.
	// Default: 64.
	MaxLiteralLen int

	// MaxClassSize limits the size of character classes to expand.
	// Character classes like [abc] are expanded to ["a", "b", "c"].
	// Large classes like [a-z] (26 chars) are NOT expanded if > MaxClassSize.
	// Default: 10.
	MaxClassSize int

	// CrossProductLimit is the maximum total number of intermediate literals allowed
	// during cross-product expansion in OpConcat traversal. When a concatenation
	// contains small character classes (e.g., ag[act]gtaaa), the extractor computes
	// the cross-product of accumulated literals with each class expansion.
	// This limit prevents combinatorial explosion from patterns with many classes.
	//
	// When exceeded, literals are truncated to 4 bytes (Teddy fingerprint size),
	// deduplicated, and marked as inexact. Default: 250 (matching Rust regex-syntax).
	CrossProductLimit int
}

// DefaultConfig returns the default extractor configuration.
//
// Defaults are tuned for typical regex patterns:
//   - MaxLiterals: 64 (handles most alternations without bloat)
//   - MaxLiteralLen: 64 (good cache locality for prefilters)
//   - MaxClassSize: 10 (small classes only, avoids [a-z] explosion)
//
// Example:
//
//	extractor := literal.New(literal.DefaultConfig())
func DefaultConfig() ExtractorConfig {
	return ExtractorConfig{
		MaxLiterals:       64,
		MaxLiteralLen:     64,
		MaxClassSize:      10,
		CrossProductLimit: 250,
	}
}

// Extractor extracts literal sequences from regex patterns.
//
// It analyzes the regex AST (regexp/syntax.Regexp) and extracts:
//   - Prefix literals: literals that must appear at the start
//   - Suffix literals: literals that must appear at the end
//   - Inner literals: any literals that must appear somewhere
//
// These literals enable fast prefiltering before running the full regex engine.
//
// Algorithm overview:
//  1. Parse regex to AST (caller uses regexp/syntax.Parse)
//  2. Walk AST to extract literals based on operation type (OpLiteral, OpConcat, etc.)
//  3. Apply limits (MaxLiterals, MaxLiteralLen, MaxClassSize)
//  4. Return Seq of literals for prefilter selection
//
// Example:
//
//	re, _ := syntax.Parse("(hello|world)", syntax.Perl)
//	extractor := literal.New(literal.DefaultConfig())
//	prefixes := extractor.ExtractPrefixes(re)
//	// prefixes = ["hello", "world"]
type Extractor struct {
	config ExtractorConfig
}

// New creates a new Extractor with the given configuration.
//
// Example:
//
//	config := literal.DefaultConfig()
//	config.MaxLiterals = 128 // Allow more literals
//	extractor := literal.New(config)
func New(config ExtractorConfig) *Extractor {
	return &Extractor{config: config}
}

// ExtractPrefixes extracts prefix literals from the regex.
// Returns literals that must appear at the start of any match.
//
// Handles these syntax.Op types:
//   - OpLiteral: direct literal string → returns it
//   - OpConcat: take first sub-expression
//   - OpAlternate: union of all alternatives (e.g., (foo|bar) → ["foo", "bar"])
//   - OpCharClass: expand small classes (e.g., [abc] → ["a", "b", "c"])
//   - OpCapture: ignore capture group, extract from sub-expression
//   - OpStar/OpQuest/OpPlus: repetition makes prefix optional → return empty
//
// Examples:
//
//	"hello"         → ["hello"]
//	"(foo|bar)"     → ["foo", "bar"]
//	"[abc]test"     → ["atest", "btest", "ctest"]
//	"hello.*world"  → ["hello"]
//	".*foo"         → [] (no prefix requirement)
//
// Returns empty Seq if no prefix literals can be extracted.
func (e *Extractor) ExtractPrefixes(re *syntax.Regexp) *Seq {
	seq := e.extractPrefixes(re, 0)
	if seq == nil || seq.Len() <= 64 {
		return seq
	}
	return e.optimizePrefixesForPrefilter(seq)
}

// optimizePrefixesForPrefilter tries cascading prefix trimming + dedup to fit
// FatTeddy's 64-pattern capacity while keeping literals conservative when truncated.
func (e *Extractor) optimizePrefixesForPrefilter(seq *Seq) *Seq {
	original := seq.Clone()
	attempts := [][2]int{{4, 64}, {3, 64}, {2, 64}}
	for _, a := range attempts {
		keep, limit := a[0], a[1]
		if seq.Len() <= limit {
			break
		}
		truncated := hasLiteralLongerThan(seq, keep)
		seq.KeepFirstBytes(keep)
		if truncated {
			e.markAllInexact(seq)
		}
		seq.Dedup()
	}
	if seq.Len() > 64 {
		return original
	}
	return seq
}

func hasLiteralLongerThan(seq *Seq, maxLen int) bool {
	for i := 0; i < seq.Len(); i++ {
		if len(seq.Get(i).Bytes) > maxLen {
			return true
		}
	}
	return false
}

// extractPrefixes is the internal recursive implementation.
// The depth parameter prevents infinite recursion on malformed patterns.
func (e *Extractor) extractPrefixes(re *syntax.Regexp, depth int) *Seq {
	// Guard against excessive recursion (malformed or deeply nested patterns)
	if depth > 100 {
		return NewSeq()
	}

	switch re.Op {
	case syntax.OpLiteral:
		// U+FFFD matches either its valid 3-byte encoding or one invalid byte
		// (via LookInvalidUTF8), so it has no single byte literal to prefilter on.
		if containsRuneError(re.Rune) {
			return NewSeq()
		}
		// Case-insensitive literal: expand all case-folding variants.
		// "eval" with FoldCase → ["EVAL", "EVAl", "EVaL", ..., "eval"] (2^4 = 16 variants)
		// The prefilter does case-sensitive byte matching, so we must provide ALL variants.
		// This is exactly what Rust regex does (see regex-syntax/src/hir/literal.rs).
		if re.Flags&syntax.FoldCase != 0 {
			return e.expandCaseFoldLiteral(re.Rune)
		}
		// Direct literal: "hello" → ["hello"]
		bytes := runeSliceToBytes(re.Rune)
		complete := true
		if len(bytes) > e.config.MaxLiteralLen {
			bytes = bytes[:e.config.MaxLiteralLen]
			complete = false
		}
		return NewSeq(NewLiteral(bytes, complete))

	case syntax.OpConcat:
		// Cross-product expansion through the entire concatenation.
		// For each sub-expression, we extend accumulated literals:
		//   - OpLiteral: append literal bytes to all exact accumulated literals
		//   - OpCharClass (small): cross-product with expanded class
		//   - OpAlternate (all-literal): cross-product with alternation branches
		//   - OpCapture: unwrap and handle inner
		//   - Other (wildcard, repeat, etc.): mark inexact, stop extending
		//
		// Example: ag[act]gtaaa
		//   Step 0: acc = [""] (one empty complete literal)
		//   Step 1: sub="ag" → acc = ["ag"]
		//   Step 2: sub=[act] → acc = ["aga", "agc", "agt"]
		//   Step 3: sub="gtaaa" → acc = ["agagtaaa", "agcgtaaa", "agtgtaaa"]
		return e.extractPrefixesConcat(re, depth)

	case syntax.OpAlternate:
		// Alternation: union of all alternatives
		// (foo|bar) → ["foo", "bar"]
		// (a|b|c) → ["a", "b", "c"]
		// IMPORTANT: If ANY alternative has no prefix requirement (empty Seq),
		// the whole alternation has no prefix requirement.
		// Example: abc|.*? → [] (.*? can match anything, so "abc" isn't required)
		return e.extractPrefixesAlternate(re, depth)

	case syntax.OpCharClass:
		// Character class: expand if small enough
		// [abc] → ["a", "b", "c"]
		// [a-z] → [] (too large, skip)
		return e.expandCharClass(re)

	case syntax.OpCapture:
		// Capture group: ignore the capture, extract from content
		// (foo) → extract from "foo"
		if len(re.Sub) == 0 {
			return NewSeq()
		}
		return e.extractPrefixes(re.Sub[0], depth+1)

	case syntax.OpStar, syntax.OpQuest, syntax.OpPlus:
		// Repetition: treat conservatively as no reliable prefix
		// a*bc → prefix could be "", "a", "aa", ... → no reliable prefix
		// a?bc → prefix could be "" or "a" → no reliable prefix
		// a+bc → prefix is "a"+ → conservatively no prefix
		return NewSeq()

	case syntax.OpBeginLine, syntax.OpBeginText, syntax.OpEndLine, syntax.OpEndText:
		// Anchors: don't contribute literals
		// Handled by parent OpConcat for begin anchors
		return NewSeq()

	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		// Wildcards: can't extract literal
		return NewSeq()

	default:
		// OpEmptyMatch, OpRepeat, OpWordBoundary, etc.: no extractable prefix
		return NewSeq()
	}
}

// extractPrefixesAlternate extracts prefix literals from an alternation.
// Delegates to expandAlternateContribution and normalizes nil to an empty Seq.
func (e *Extractor) extractPrefixesAlternate(re *syntax.Regexp, depth int) *Seq {
	res := e.expandAlternateContribution(re, depth)
	if res == nil {
		return NewSeq()
	}
	return res
}

// extractPrefixesConcat handles cross-product literal expansion for OpConcat.
// It walks through all sub-expressions in the concatenation, extending accumulated
// literals with each literal or small character class encountered.
//
// This enables extracting full literals from patterns like ag[act]gtaaa where a
// char class appears in the middle, producing ["agagtaaa", "agcgtaaa", "agtgtaaa"]
// instead of just ["ag"].
func (e *Extractor) extractPrefixesConcat(re *syntax.Regexp, depth int) *Seq {
	if len(re.Sub) == 0 {
		return NewSeq()
	}

	// Skip leading anchors (OpBeginLine, OpBeginText)
	startIdx := 0
	for startIdx < len(re.Sub) {
		op := re.Sub[startIdx].Op
		if op == syntax.OpBeginLine || op == syntax.OpBeginText {
			startIdx++
		} else {
			break
		}
	}
	if startIdx >= len(re.Sub) {
		return NewSeq()
	}

	// Resolve CrossProductLimit: use default if not set
	crossLimit := e.config.CrossProductLimit
	if crossLimit <= 0 {
		crossLimit = 250
	}

	// Start with one empty complete literal as the accumulator seed.
	acc := NewSeq(NewLiteral([]byte{}, true))

	for i := startIdx; i < len(re.Sub); i++ {
		// If all accumulated literals are inexact, we cannot extend further.
		if !e.hasAnyExact(acc) {
			break
		}

		sub := re.Sub[i]
		contribution := e.concatSubContribution(sub, depth)

		if contribution == nil {
			// Non-expandable sub-expression (wildcard, repetition, etc.)
			// Mark all accumulated literals as inexact and stop.
			e.markAllInexact(acc)
			break
		}

		// Compute cross-product of accumulator with contribution
		acc.CrossForward(contribution)

		// Enforce overflow limits
		if acc.Len() > crossLimit || acc.Len() > e.config.MaxLiterals {
			acc = e.handleCrossProductOverflow(acc)
			break
		}

		// Enforce per-literal length limit
		e.enforceMaxLiteralLen(acc)
	}

	// Remove the seed empty literal if nothing was extracted
	if acc.Len() == 1 && len(acc.Get(0).Bytes) == 0 {
		return NewSeq()
	}

	return acc
}

// concatSubContribution returns a Seq representing a sub-expression's contribution
// to cross-product expansion, or nil if the sub-expression is not expandable.
//
// Expandable types:
//   - OpLiteral: returns the literal (with case-fold expansion if FoldCase)
//   - OpCharClass (small): returns expanded individual character literals
//   - OpAlternate (all-literal branches): returns union of branch literals
//   - OpCapture: unwraps and recurses
//   - OpWordBoundary/OpNoWordBoundary: skipped (zero-width assertion)
func (e *Extractor) concatSubContribution(sub *syntax.Regexp, depth int) *Seq {
	switch sub.Op {
	case syntax.OpLiteral:
		// U+FFFD has no single byte literal; treat like a wildcard and stop.
		if containsRuneError(sub.Rune) {
			return nil
		}
		// Case-insensitive literal: expand all case-folding variants for cross-product.
		if sub.Flags&syntax.FoldCase != 0 {
			expanded := e.expandCaseFoldLiteral(sub.Rune)
			if expanded.IsEmpty() {
				return nil
			}
			return expanded
		}
		b := runeSliceToBytes(sub.Rune)
		return NewSeq(NewLiteral(b, true))

	case syntax.OpCharClass:
		expanded := e.expandCharClass(sub)
		if expanded.IsEmpty() {
			return nil // Class too large
		}
		return expanded

	case syntax.OpAlternate:
		// Try to expand all-literal alternation (e.g., factored prefix patterns)
		return e.expandAlternateContribution(sub, depth)

	case syntax.OpCapture:
		if len(sub.Sub) == 0 {
			return nil
		}
		return e.concatSubContribution(sub.Sub[0], depth)

	case syntax.OpRepeat:
		// Repetition with min >= 1 (e.g., {2,5}) has at least one occurrence.
		// Extract prefix from the inner expression for cross-product.
		// The result is always inexact since repetition means more content follows.
		if sub.Min >= 1 && len(sub.Sub) > 0 {
			inner := e.concatSubContribution(sub.Sub[0], depth)
			if inner == nil {
				return nil
			}
			// Mark all as inexact since repetition continues beyond
			for i := range inner.literals {
				inner.literals[i].Complete = false
			}
			return inner
		}
		return nil

	case syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		// Word boundaries are zero-width assertions — they don't consume input.
		// Return empty literal so cross-product skips over them.
		return NewSeq(NewLiteral([]byte{}, true))

	default:
		return nil
	}
}

// expandAlternateContribution tries to expand an alternation inside a concat
// into a set of literals for cross-product. Returns nil if any branch has no
// extractable literals. When the total exceeds MaxLiterals, literals are trimmed
// to 3-byte prefixes and deduplicated (like extractPrefixesAlternate).
//
// IMPORTANT: All branches must be processed even on overflow, because each branch
// represents a distinct match alternative. Skipping branches causes false negatives
// in the prefilter (Issue #137 correctness fix).
func (e *Extractor) expandAlternateContribution(alt *syntax.Regexp, depth int) *Seq {
	if alt.Op != syntax.OpAlternate {
		return nil
	}

	crossLimit := e.config.CrossProductLimit
	if crossLimit <= 0 {
		crossLimit = 250
	}

	var allLits []Literal
	overflowed := false
	partial := false
	capped := false
	for _, sub := range alt.Sub {
		seq := e.extractPrefixes(sub, depth+1)
		if seq.IsEmpty() {
			return nil // One branch has no literals, cannot expand
		}
		if seq.IsPartialCoverage() {
			partial = true
		}
		if capped {
			// Already exceeded MaxLiterals even after 3-byte trim + dedup;
			// continue checking remaining branches for empty-prefix branches in O(N).
			continue
		}

		if overflowed {
			allLits = e.appendTrimmedPrefixes(allLits, seq, crossLimit)
			if len(allLits) > e.config.MaxLiterals {
				allLits, capped = e.dedupAndCap(allLits)
				if capped {
					partial = true
				}
			}
			continue
		}

		// Still under limit: collect full literals
		for i := 0; i < seq.Len(); i++ {
			allLits = append(allLits, seq.Get(i))
		}
		if len(allLits) > crossLimit {
			// Just overflowed: trim everything collected so far to 3 bytes
			overflowed = true
			allLits = e.trimAndDedup(allLits)
			if len(allLits) > e.config.MaxLiterals {
				allLits = allLits[:e.config.MaxLiterals]
				partial = true
				capped = true
			}
		}
	}

	result := NewSeq(allLits...)
	result.partialCoverage = partial

	// Final trimming and dedup
	if overflowed || result.Len() > e.config.MaxLiterals {
		result.KeepFirstBytes(3)
		e.markAllInexact(result)
		result.Dedup()
		if result.Len() > e.config.MaxLiterals {
			result.literals = result.literals[:e.config.MaxLiterals]
			result.partialCoverage = true
		}
	}

	return result
}

// dedupAndCap deduplicates allLits and caps it at MaxLiterals, reporting whether
// any unique entries were dropped.
func (e *Extractor) dedupAndCap(allLits []Literal) ([]Literal, bool) {
	trimmed := NewSeq(allLits...)
	trimmed.Dedup()
	maxLits := e.config.MaxLiterals
	if maxLits < 0 {
		maxLits = 0
	}
	if trimmed.Len() > maxLits {
		return trimmed.literals[:maxLits], true
	}
	return trimmed.literals, false
}

// appendTrimmedPrefixes adds 3-byte trimmed prefixes from seq to allLits,
// deduplicating periodically when the list exceeds crossLimit.
func (e *Extractor) appendTrimmedPrefixes(allLits []Literal, seq *Seq, crossLimit int) []Literal {
	for i := 0; i < seq.Len(); i++ {
		b := seq.Get(i).Bytes
		if len(b) > 3 {
			b = b[:3]
		}
		allLits = append(allLits, NewLiteral(b, false))
	}
	// Dedup periodically to keep memory bounded
	if len(allLits) > crossLimit {
		trimmed := NewSeq(allLits...)
		trimmed.Dedup()
		allLits = trimmed.literals
	}
	return allLits
}

// trimAndDedup trims all literals to 3 bytes, marks them inexact, and deduplicates.
func (e *Extractor) trimAndDedup(allLits []Literal) []Literal {
	trimmed := NewSeq(allLits...)
	trimmed.KeepFirstBytes(3)
	e.markAllInexact(trimmed)
	trimmed.Dedup()
	return trimmed.literals
}

// hasAnyExact returns true if at least one literal in the Seq is Complete (exact).
func (e *Extractor) hasAnyExact(s *Seq) bool {
	for i := 0; i < s.Len(); i++ {
		if s.Get(i).Complete {
			return true
		}
	}
	return false
}

// markAllInexact sets Complete=false on all literals in the Seq.
func (e *Extractor) markAllInexact(s *Seq) {
	for i := range s.literals {
		s.literals[i].Complete = false
	}
}

// enforceMaxLiteralLen truncates any literal exceeding MaxLiteralLen.
func (e *Extractor) enforceMaxLiteralLen(s *Seq) {
	for i := range s.literals {
		if len(s.literals[i].Bytes) > e.config.MaxLiteralLen {
			s.literals[i].Bytes = s.literals[i].Bytes[:e.config.MaxLiteralLen]
			s.literals[i].Complete = false
		}
	}
}

// handleCrossProductOverflow handles the case where cross-product expansion exceeds
// limits. It truncates all literals to 4 bytes (Teddy fingerprint size), deduplicates,
// and marks all as inexact.
func (e *Extractor) handleCrossProductOverflow(s *Seq) *Seq {
	s.KeepFirstBytes(4)
	e.markAllInexact(s)
	s.Dedup()

	// If still over MaxLiterals after dedup, truncate the list
	if s.Len() > e.config.MaxLiterals {
		s.literals = s.literals[:e.config.MaxLiterals]
		s.partialCoverage = true
	}
	return s
}

// ExtractSuffixes extracts suffix literals from the regex.
// Returns literals that must appear at the end of any match.
//
// Algorithm is similar to ExtractPrefixes but analyzes from the end.
//
// Examples:
//
//	"world"         → ["world"]
//	"(foo|bar)"     → ["foo", "bar"]
//	"test[xyz]"     → ["testx", "testy", "testz"]
//	"hello.*world"  → ["world"]
//	"foo.*"         → [] (no suffix requirement)
//
// Returns empty Seq if no suffix literals can be extracted.
func (e *Extractor) ExtractSuffixes(re *syntax.Regexp) *Seq {
	return e.extractSuffixes(re, 0)
}

// extractSuffixes is the internal recursive implementation for suffix extraction.
func (e *Extractor) extractSuffixes(re *syntax.Regexp, depth int) *Seq {
	// Guard against excessive recursion
	if depth > 100 {
		return NewSeq()
	}

	switch re.Op {
	case syntax.OpLiteral:
		// U+FFFD has no single byte literal (valid encoding or invalid byte).
		if containsRuneError(re.Rune) {
			return NewSeq()
		}
		// Case-insensitive literal: expand case-folding variants from the suffix end
		if re.Flags&syntax.FoldCase != 0 {
			return e.expandCaseFoldSuffix(re.Rune)
		}
		// Direct literal
		bytes := runeSliceToBytes(re.Rune)
		complete := true
		if len(bytes) > e.config.MaxLiteralLen {
			// For suffix, take the LAST MaxLiteralLen bytes
			bytes = bytes[len(bytes)-e.config.MaxLiteralLen:]
			complete = false
		}
		return NewSeq(NewLiteral(bytes, complete))

	case syntax.OpConcat:
		return e.extractSuffixesConcat(re, depth)

	case syntax.OpAlternate:
		return e.extractSuffixesAlternate(re, depth)

	case syntax.OpCharClass:
		// Character class expansion (truncate from suffix end if needed)
		return e.expandCharClassDir(re, true)

	case syntax.OpCapture:
		// Ignore capture, extract from content
		if len(re.Sub) == 0 {
			return NewSeq()
		}
		return e.extractSuffixes(re.Sub[0], depth+1)

	case syntax.OpStar, syntax.OpQuest, syntax.OpPlus:
		// Repetition makes suffix optional/variable
		return NewSeq()

	case syntax.OpBeginLine, syntax.OpBeginText, syntax.OpEndLine, syntax.OpEndText:
		// Anchors don't contribute literals
		return NewSeq()

	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		// Wildcard
		return NewSeq()

	default:
		// OpEmptyMatch, OpWordBoundary, etc.: no extractable suffix
		return NewSeq()
	}
}

// extractSuffixesConcat extracts suffix literals from a concatenation by
// starting from the last non-anchor sub-expression and prepending preceding
// case-sensitive literals onto exact suffixes.
func (e *Extractor) extractSuffixesConcat(re *syntax.Regexp, depth int) *Seq {
	if len(re.Sub) == 0 {
		return NewSeq()
	}

	// Skip trailing anchors and word boundaries ($, \z, \b, \B).
	// For patterns like `\.php$` or `eval\b`, the last AST element is
	// an anchor/assertion, but we want to extract from the literal before it.
	lastIdx := len(re.Sub) - 1
	for lastIdx >= 0 {
		op := re.Sub[lastIdx].Op
		if op != syntax.OpEndLine && op != syntax.OpEndText &&
			op != syntax.OpWordBoundary && op != syntax.OpNoWordBoundary {
			break
		}
		lastIdx--
	}
	if lastIdx < 0 {
		return NewSeq()
	}

	// Get suffixes from last non-anchor part
	suffixes := e.extractSuffixes(re.Sub[lastIdx], depth+1)
	if suffixes.IsEmpty() {
		return NewSeq()
	}

	// Walk backwards through concatenation, extending exact suffixes with preceding literals
	for i := lastIdx - 1; i >= 0; i-- {
		if !e.hasAnyExact(suffixes) {
			break
		}

		sub := re.Sub[i]

		// Skip word boundaries (zero-width assertions)
		if sub.Op == syntax.OpWordBoundary || sub.Op == syntax.OpNoWordBoundary {
			continue
		}

		// Can only extend with case-sensitive literal sub-expressions
		// (U+FFFD excluded: it has no single byte encoding; FoldCase excluded:
		// prepending raw runes would miss other case variants).
		if sub.Op != syntax.OpLiteral || sub.Flags&syntax.FoldCase != 0 || containsRuneError(sub.Rune) {
			e.markAllInexact(suffixes)
			break
		}

		// Prepend this literal to exact suffixes (cross_reverse)
		prefix := runeSliceToBytes(sub.Rune)
		lits := make([]Literal, suffixes.Len())
		for j := 0; j < suffixes.Len(); j++ {
			lit := suffixes.Get(j)
			if !lit.Complete {
				// Incomplete suffix already has non-literal content or truncation before it
				lits[j] = lit
				continue
			}
			newBytes := make([]byte, len(prefix)+len(lit.Bytes))
			copy(newBytes, prefix)
			copy(newBytes[len(prefix):], lit.Bytes)
			complete := true
			if len(newBytes) > e.config.MaxLiteralLen {
				// For suffix, keep the last MaxLiteralLen bytes
				newBytes = newBytes[len(newBytes)-e.config.MaxLiteralLen:]
				complete = false
			}
			lits[j] = NewLiteral(newBytes, complete)
		}
		next := NewSeq(lits...)
		next.partialCoverage = suffixes.partialCoverage
		suffixes = next

		// Check size limit
		if suffixes.Len() > e.config.MaxLiterals {
			return suffixes
		}
	}

	return suffixes
}

// extractSuffixesAlternate extracts suffix literals from an alternation.
// If any branch has no suffix requirement, returns an empty Seq.
func (e *Extractor) extractSuffixesAlternate(re *syntax.Regexp, depth int) *Seq {
	var allLits []Literal
	partial := false
	for _, sub := range re.Sub {
		seq := e.extractSuffixes(sub, depth+1)
		if seq.IsEmpty() {
			// This branch has no suffix requirement
			return NewSeq()
		}
		if seq.IsPartialCoverage() {
			partial = true
		}
		for i := 0; i < seq.Len(); i++ {
			if len(allLits) >= e.config.MaxLiterals {
				res := NewSeq(allLits...)
				res.partialCoverage = true
				return res
			}
			allLits = append(allLits, seq.Get(i))
		}
	}
	res := NewSeq(allLits...)
	res.partialCoverage = partial
	return res
}

// ExtractInner extracts inner literals (not necessarily prefix/suffix).
// Useful for patterns like ".*foo.*" where foo must appear somewhere.
//
// This is a simpler extraction that just looks for any required literals
// in the pattern, regardless of position.
//
// Examples:
//
//	".*foo.*"           → ["foo"]
//	".*(hello|world).*" → ["hello", "world"]
//	"prefix.*middle.*suffix" → ["prefix", "middle", "suffix"] (first found)
//
// Returns empty Seq if no inner literals can be extracted.
func (e *Extractor) ExtractInner(re *syntax.Regexp) *Seq {
	return e.extractInner(re, 0)
}

// extractInner is the internal recursive implementation for inner literal extraction.
func (e *Extractor) extractInner(re *syntax.Regexp, depth int) *Seq {
	// Guard against excessive recursion
	if depth > 100 {
		return NewSeq()
	}

	switch re.Op {
	case syntax.OpLiteral:
		// U+FFFD has no single byte literal (valid encoding or invalid byte).
		if containsRuneError(re.Rune) {
			return NewSeq()
		}
		// Case-insensitive literal: expand case-folding variants
		if re.Flags&syntax.FoldCase != 0 {
			seq := e.expandCaseFoldLiteral(re.Rune)
			// Inner literals are never "complete"
			for i := range seq.literals {
				seq.literals[i].Complete = false
			}
			return seq
		}
		bytes := runeSliceToBytes(re.Rune)
		if len(bytes) > e.config.MaxLiteralLen {
			bytes = bytes[:e.config.MaxLiteralLen]
		}
		return NewSeq(NewLiteral(bytes, false)) // Inner literals are never "complete"

	case syntax.OpConcat:
		// For inner, try to find any literal in the concatenation
		// Take the first one we find
		for _, sub := range re.Sub {
			seq := e.extractInner(sub, depth+1)
			if !seq.IsEmpty() {
				return seq
			}
		}
		return NewSeq()

	case syntax.OpAlternate:
		// Union of all alternatives
		// If ANY alternative has no inner literal requirement, the whole alternation has none
		var allLits []Literal
		partial := false
		for _, sub := range re.Sub {
			seq := e.extractInner(sub, depth+1)
			if seq.IsEmpty() {
				// This branch has no inner literal requirement
				return NewSeq()
			}
			partial = partial || seq.IsPartialCoverage()
			for i := 0; i < seq.Len(); i++ {
				if len(allLits) >= e.config.MaxLiterals {
					result := NewSeq(allLits...)
					result.partialCoverage = true
					return result
				}
				allLits = append(allLits, seq.Get(i))
			}
		}
		result := NewSeq(allLits...)
		result.partialCoverage = partial
		return result

	case syntax.OpCharClass:
		return e.expandCharClass(re)

	case syntax.OpCapture:
		if len(re.Sub) == 0 {
			return NewSeq()
		}
		return e.extractInner(re.Sub[0], depth+1)

	case syntax.OpStar, syntax.OpQuest, syntax.OpPlus:
		// Even for inner, optional repetition means we can't rely on it
		return NewSeq()

	case syntax.OpBeginLine, syntax.OpBeginText, syntax.OpEndLine, syntax.OpEndText:
		return NewSeq()

	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return NewSeq()

	default:
		return NewSeq()
	}
}

// expandCharClass expands character class to literals.
//
// expandCaseFoldLiteral expands a case-insensitive literal into all case-folding variants.
//
// For each rune in the literal, it computes all case-folding equivalents using
// unicode.SimpleFold. The cross-product of all positions gives the full variant set.
//
// Examples:
//
//	"eval" → ["EVAL", "EVAl", "EVaL", "EVal", "EvAL", ..., "eval"] (16 variants)
//	"s"    → ["S", "s", "ſ"] (3 variants including long-s)
//
// If the total cross-product exceeds MaxLiterals, literals are trimmed to shorter
// prefixes and deduplicated (like Rust's optimize_for_prefix_by_preference).
//
// All returned literals are marked as Complete=true because the expanded set covers
// all possible case foldings — case-sensitive prefilter matching is correct.
func (e *Extractor) expandCaseFoldLiteral(runes []rune) *Seq {
	if len(runes) == 0 || containsRuneError(runes) || e.config.MaxLiterals <= 0 {
		return NewSeq()
	}

	// Cap runes to MaxLiteralLen before cross-product expansion: each rune is at
	// least 1 UTF-8 byte, so runes beyond MaxLiteralLen would be truncated anyway.
	truncatedLen := false
	if e.config.MaxLiteralLen > 0 && len(runes) > e.config.MaxLiteralLen {
		runes = runes[:e.config.MaxLiteralLen]
		truncatedLen = true
	}

	// Resolve CrossProductLimit: use default if not set
	crossLimit := e.config.CrossProductLimit
	if crossLimit <= 0 {
		crossLimit = 250
	}

	// Build per-position fold sets (division guard prevents 32-bit int overflow).
	foldSets := make([][]rune, len(runes))
	totalProduct := 1
	filledCount := 0
	overflowed := false
	for i, r := range runes {
		folds := caseFolds(r)
		foldSets[i] = folds
		filledCount = i + 1
		if len(folds) > 1 && totalProduct > crossLimit/len(folds) {
			overflowed = true
			break
		}
		totalProduct *= len(folds)
	}

	// If cross-product fits within limits, generate all variants.
	// Use filledCount (not len(runes)) — early exit may leave trailing nil entries.
	if !overflowed && totalProduct <= e.config.MaxLiterals && filledCount == len(runes) {
		result := e.generateCaseFoldVariants(foldSets, filledCount, false)
		if truncatedLen {
			e.markAllInexact(result)
		}
		return result
	}

	// Cross-product too large: trim to shorter prefix and deduplicate.
	// Like Rust's optimize_for_prefix_by_preference: find max prefix length
	// where cross-product fits within MaxLiterals.
	trimLen := e.findMaxCaseFoldPrefix(foldSets[:filledCount])
	if trimLen == 0 {
		return NewSeq()
	}

	result := e.generateCaseFoldVariants(foldSets[:trimLen], trimLen, false)
	// Trimmed variants are incomplete (don't cover the full literal)
	e.markAllInexact(result)
	result.Dedup()
	if result.Len() > e.config.MaxLiterals {
		result.literals = result.literals[:e.config.MaxLiterals]
		result.partialCoverage = true
	}
	return result
}

// expandCaseFoldSuffix expands a case-insensitive literal for suffix extraction.
// Unlike expandCaseFoldLiteral (which trims from the start for prefixes), this
// trims from the end so extracted variants are true suffixes of the literal.
func (e *Extractor) expandCaseFoldSuffix(runes []rune) *Seq {
	if len(runes) == 0 || containsRuneError(runes) || e.config.MaxLiterals <= 0 {
		return NewSeq()
	}

	// Cap runes to the last MaxLiteralLen runes before expanding cross-products
	// to avoid O(N^2) allocations on long case-insensitive literals with trailing non-letters.
	truncatedLen := false
	if e.config.MaxLiteralLen > 0 && len(runes) > e.config.MaxLiteralLen {
		runes = runes[len(runes)-e.config.MaxLiteralLen:]
		truncatedLen = true
	}

	crossLimit := e.config.CrossProductLimit
	if crossLimit <= 0 {
		crossLimit = 250
	}

	// Build per-position fold sets from right to left (suffix end first).
	foldSets := make([][]rune, len(runes))
	totalProduct := 1
	startIdx := len(runes)
	overflowed := false
	for i := len(runes) - 1; i >= 0; i-- {
		folds := caseFolds(runes[i])
		foldSets[i] = folds
		startIdx = i
		if len(folds) > 1 && totalProduct > crossLimit/len(folds) {
			overflowed = true
			break
		}
		totalProduct *= len(folds)
	}

	if !overflowed && totalProduct <= e.config.MaxLiterals && startIdx == 0 {
		result := e.generateCaseFoldVariants(foldSets, len(runes), true)
		if truncatedLen {
			e.markAllInexact(result)
		}
		return result
	}

	// Find longest suffix of populated foldSets whose cross-product fits in MaxLiterals.
	product := 1
	suffixStart := len(runes)
	for i := len(runes) - 1; i >= startIdx; i-- {
		n := len(foldSets[i])
		if n > 1 && product > e.config.MaxLiterals/n {
			break
		}
		product *= n
		if product > e.config.MaxLiterals {
			break
		}
		suffixStart = i
	}
	suffixLen := len(runes) - suffixStart
	if suffixLen == 0 {
		return NewSeq()
	}

	result := e.generateCaseFoldVariants(foldSets[suffixStart:], suffixLen, true)
	e.markAllInexact(result)
	result.Dedup()
	if result.Len() > e.config.MaxLiterals {
		result.literals = result.literals[:e.config.MaxLiterals]
		result.partialCoverage = true
	}
	return result
}

// generateCaseFoldVariants generates cross-product of fold sets up to count runes.
func (e *Extractor) generateCaseFoldVariants(foldSets [][]rune, count int, isSuffix bool) *Seq {
	// Start with one empty literal
	variants := [][]rune{{}}

	for i := 0; i < count; i++ {
		var next [][]rune
		for _, prefix := range variants {
			for _, r := range foldSets[i] {
				extended := make([]rune, len(prefix)+1)
				copy(extended, prefix)
				extended[len(prefix)] = r
				next = append(next, extended)
			}
		}
		variants = next
	}

	lits := make([]Literal, 0, len(variants))
	for _, v := range variants {
		b := runeSliceToBytes(v)
		complete := true
		if len(b) > e.config.MaxLiteralLen {
			if isSuffix {
				b = b[len(b)-e.config.MaxLiteralLen:]
			} else {
				b = b[:e.config.MaxLiteralLen]
			}
			complete = false
		}
		lits = append(lits, NewLiteral(b, complete))
	}
	return NewSeq(lits...)
}

// findMaxCaseFoldPrefix finds the maximum prefix length where the cross-product
// of case fold variants fits within MaxLiterals.
func (e *Extractor) findMaxCaseFoldPrefix(foldSets [][]rune) int {
	product := 1
	for i, folds := range foldSets {
		n := len(folds)
		if n > 1 && product > e.config.MaxLiterals/n {
			return i
		}
		product *= n
		if product > e.config.MaxLiterals {
			return i // Trim to i runes (not including this position)
		}
	}
	return len(foldSets)
}

// caseFolds returns all case-folding equivalents for a rune.
// Uses unicode.SimpleFold to walk the fold chain.
func caseFolds(r rune) []rune {
	result := []rune{r}
	f := unicode.SimpleFold(r)
	for f != r {
		result = append(result, f)
		f = unicode.SimpleFold(f)
	}
	return result
}

// Small character classes like [abc] are expanded to ["a", "b", "c"].
// Large classes like [a-z] (26 characters) are NOT expanded if they exceed
// MaxClassSize, returning an empty Seq instead.
//
// Algorithm:
//  1. Count total runes in the character class
//  2. If count > MaxClassSize, return empty (too large)
//  3. Otherwise, iterate through rune ranges and create a literal for each
//
// Examples:
//
//	[abc]   → ["a", "b", "c"] (3 chars, under limit)
//	[a-c]   → ["a", "b", "c"] (3 chars, under limit)
//	[a-z]   → [] (26 chars, over default limit of 10)
//	[0-9]   → ["0", "1", ..., "9"] if MaxClassSize >= 10
//
// Returns empty Seq if:
//   - Not a character class
//   - Class size exceeds MaxClassSize
func (e *Extractor) expandCharClass(re *syntax.Regexp) *Seq {
	return e.expandCharClassDir(re, false)
}

func (e *Extractor) expandCharClassDir(re *syntax.Regexp, isSuffix bool) *Seq {
	if re.Op != syntax.OpCharClass {
		return NewSeq()
	}

	// A class containing U+FFFD also matches invalid bytes that have no
	// single byte literal representation; do not expand it for prefilters.
	for i := 0; i < len(re.Rune); i += 2 {
		if re.Rune[i] <= utf8.RuneError && re.Rune[i+1] >= utf8.RuneError {
			return NewSeq()
		}
	}

	// Count how many runes are in the class
	// re.Rune contains pairs: [lo1, hi1, lo2, hi2, ...]
	count := 0
	for i := 0; i < len(re.Rune); i += 2 {
		lo, hi := re.Rune[i], re.Rune[i+1]
		count += int(hi - lo + 1)
		if count > e.config.MaxClassSize {
			// Too large, don't expand
			return NewSeq()
		}
	}

	// Expand the class
	var lits []Literal
	for i := 0; i < len(re.Rune); i += 2 {
		lo, hi := re.Rune[i], re.Rune[i+1]
		for r := lo; r <= hi; r++ {
			// Respect MaxLiterals limit before appending so an exact fit
			// does not falsely mark partialCoverage.
			if len(lits) >= e.config.MaxLiterals {
				result := NewSeq(lits...)
				result.partialCoverage = true
				return result
			}
			bytes := []byte(string(r))
			complete := true
			// Truncate if exceeds MaxLiteralLen
			if len(bytes) > e.config.MaxLiteralLen {
				if isSuffix {
					bytes = bytes[len(bytes)-e.config.MaxLiteralLen:]
				} else {
					bytes = bytes[:e.config.MaxLiteralLen]
				}
				complete = false
			}
			lits = append(lits, NewLiteral(bytes, complete))
		}
	}

	return NewSeq(lits...)
}

// InnerLiteralInfo contains information about an inner literal and its position.
// Used for ReverseInner strategy to identify literals suitable for bidirectional search.
//
// The key insight from rust-regex: we need to split the AST into three parts:
//   - PrefixAST: the portion BEFORE the inner literal (for reverse NFA)
//   - Inner literal: for SIMD prefiltering
//   - SuffixAST: the portion FROM the inner literal onward (for forward NFA)
type InnerLiteralInfo struct {
	// Literals contains the inner literals for prefiltering
	Literals *Seq

	// InnerIdx is the index in concatenation where inner literal was found
	InnerIdx int

	// PrefixAST is the regex AST for the portion BEFORE the inner literal.
	// This is used to build a reverse NFA for finding match start.
	// For pattern `ERROR.*connection.*timeout`, PrefixAST represents `ERROR.*`
	PrefixAST *syntax.Regexp

	// SuffixAST is the regex AST for the portion FROM the inner literal onward.
	// This is used to build a forward NFA for finding match end.
	// For pattern `ERROR.*connection.*timeout`, SuffixAST represents `connection.*timeout`
	SuffixAST *syntax.Regexp
}

// ExtractInnerForReverseSearch extracts inner literals suitable for ReverseInner strategy.
// Returns nil if no suitable inner literal found (only prefix/suffix available).
//
// "Inner" means:
//   - NOT at the very start (otherwise use prefix strategy)
//   - NOT at the very end (otherwise use suffix strategy)
//   - Has wildcards/repetitions both before AND after
//
// This is specifically for patterns like:
//   - `ERROR.*connection.*timeout` → inner literal: "connection"
//   - `func.*Error.*return` → inner literal: "Error"
//   - `prefix.*middle.*suffix` → inner literal: "middle"
//
// Algorithm:
//  1. Pattern must be OpConcat (concatenation of parts)
//  2. Find the first literal that is:
//     a. NOT at position 0 (has content before)
//     b. NOT at last position (has content after)
//     c. Both before and after have wildcards (.*|.+|.?)
//  3. Prefer longer literals
//
// Returns nil if:
//   - Not a concat pattern
//   - Only prefix or suffix literals available
//   - No wildcards before/after literals
//
// Example:
//
//	// Pattern: `ERROR.*connection.*timeout`
//	re, _ := syntax.Parse(`ERROR.*connection.*timeout`, syntax.Perl)
//	extractor := literal.New(literal.DefaultConfig())
//	innerInfo := extractor.ExtractInnerForReverseSearch(re)
//	// innerInfo.Literals = ["connection"]
//	// innerInfo.InnerIdx = 2 (position in concat)
func (e *Extractor) ExtractInnerForReverseSearch(re *syntax.Regexp) *InnerLiteralInfo {
	// Only works on concatenation patterns
	if re.Op != syntax.OpConcat || len(re.Sub) < 3 {
		// Need at least 3 parts: prefix + inner + suffix
		return nil
	}

	// Find the first good inner literal
	// Criteria:
	//  1. Index > 0 (not first position - has prefix)
	//  2. Index < len-1 (not last position - has suffix)
	//  3. Has wildcards before it
	//  4. Has wildcards after it
	for i := 1; i < len(re.Sub)-1; i++ {
		// Check if this sub-expression has extractable literals
		literals := e.extractInner(re.Sub[i], 0)
		if literals.IsEmpty() {
			continue
		}

		// Check if there are wildcards/repetitions before this position
		hasWildcardBefore := false
		for j := 0; j < i; j++ {
			if isWildcardOrRepetition(re.Sub[j]) {
				hasWildcardBefore = true
				break
			}
		}

		// Check if there are wildcards/repetitions after this position
		hasWildcardAfter := false
		for j := i + 1; j < len(re.Sub); j++ {
			if isWildcardOrRepetition(re.Sub[j]) {
				hasWildcardAfter = true
				break
			}
		}

		// If both before and after have wildcards, this is a good inner literal
		if hasWildcardBefore && hasWildcardAfter {
			return &InnerLiteralInfo{
				Literals:  literals,
				InnerIdx:  i,
				PrefixAST: buildPrefixAST(re, i),
				SuffixAST: buildSuffixAST(re, i),
			}
		}
	}

	// No suitable inner literal found
	return nil
}

// buildPrefixAST creates a new Regexp that matches only the prefix portion.
// This is concat[0:splitIdx] - the part BEFORE the inner literal.
// Used for building reverse NFA in ReverseInner strategy.
func buildPrefixAST(concat *syntax.Regexp, splitIdx int) *syntax.Regexp {
	if splitIdx <= 0 {
		return &syntax.Regexp{Op: syntax.OpEmptyMatch}
	}

	if splitIdx == 1 {
		return cloneRegexp(concat.Sub[0])
	}

	// Multiple elements - create new concat
	prefix := &syntax.Regexp{
		Op:    syntax.OpConcat,
		Flags: concat.Flags,
		Sub:   make([]*syntax.Regexp, splitIdx),
	}
	for i := 0; i < splitIdx; i++ {
		prefix.Sub[i] = cloneRegexp(concat.Sub[i])
	}

	return prefix
}

// buildSuffixAST creates a new Regexp that matches the suffix portion.
// This is concat[splitIdx:] - includes the inner literal and everything after.
// Used for building forward NFA in ReverseInner strategy.
func buildSuffixAST(concat *syntax.Regexp, splitIdx int) *syntax.Regexp {
	remaining := len(concat.Sub) - splitIdx
	if remaining <= 0 {
		return &syntax.Regexp{Op: syntax.OpEmptyMatch}
	}

	if remaining == 1 {
		return cloneRegexp(concat.Sub[splitIdx])
	}

	suffix := &syntax.Regexp{
		Op:    syntax.OpConcat,
		Flags: concat.Flags,
		Sub:   make([]*syntax.Regexp, remaining),
	}
	for i := 0; i < remaining; i++ {
		suffix.Sub[i] = cloneRegexp(concat.Sub[splitIdx+i])
	}

	return suffix
}

// cloneRegexp creates a deep copy of a syntax.Regexp.
// This is necessary because Go's syntax.Regexp is mutable and we don't
// want to modify the original AST.
func cloneRegexp(re *syntax.Regexp) *syntax.Regexp {
	if re == nil {
		return nil
	}

	clone := &syntax.Regexp{
		Op:    re.Op,
		Flags: re.Flags,
		Min:   re.Min,
		Max:   re.Max,
		Cap:   re.Cap,
		Name:  re.Name,
	}

	// Clone Rune slice
	if len(re.Rune) > 0 {
		clone.Rune = make([]rune, len(re.Rune))
		copy(clone.Rune, re.Rune)
	}

	// Clone Rune0 (inline storage for small literals)
	clone.Rune0 = re.Rune0

	// Clone Sub slice (recursively)
	if len(re.Sub) > 0 {
		clone.Sub = make([]*syntax.Regexp, len(re.Sub))
		for i, sub := range re.Sub {
			clone.Sub[i] = cloneRegexp(sub)
		}
	}

	return clone
}

// isWildcardOrRepetition checks if a regexp node is a wildcard or repetition.
// These indicate variable-length matching before/after inner literal.
func isWildcardOrRepetition(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		return true
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	case syntax.OpConcat:
		// Check if any sub-expression is wildcard
		for _, sub := range re.Sub {
			if isWildcardOrRepetition(sub) {
				return true
			}
		}
		return false
	case syntax.OpAlternate:
		// Check if any alternative is wildcard
		for _, sub := range re.Sub {
			if isWildcardOrRepetition(sub) {
				return true
			}
		}
		return false
	case syntax.OpCapture:
		// Check captured content
		if len(re.Sub) > 0 {
			return isWildcardOrRepetition(re.Sub[0])
		}
		return false
	default:
		return false
	}
}

// Helper functions

// runeSliceToBytes converts []rune to []byte using UTF-8 encoding.
func runeSliceToBytes(runes []rune) []byte {
	return []byte(string(runes))
}

// containsRuneError reports whether runes include U+FFFD. A literal U+FFFD
// compiles to either the valid 3-byte encoding or LookInvalidUTF8 -> one byte
// 0x80-0xFF, so its byte encoding is not unique and cannot be used as an exact
// prefilter literal.
func containsRuneError(runes []rune) bool {
	for _, r := range runes {
		if r == utf8.RuneError {
			return true
		}
	}
	return false
}
