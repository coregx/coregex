package meta

// DO NOT REGRESS: ReverseInner is 16% faster than Rust regex on email/inner-literal patterns.
// This optimization uses bidirectional DFA search from inner literal positions.
// Key: AST splitting builds separate NFAs for prefix/suffix, enabling true bidirectional search.
// See docs/OPTIMIZATIONS.md for algorithm details and benchmark data.

import (
	"errors"
	"regexp/syntax"
	"slices"
	"sync"
	"unicode/utf8"

	"github.com/coregx/coregex/dfa/lazy"
	"github.com/coregx/coregex/literal"
	"github.com/coregx/coregex/nfa"
	"github.com/coregx/coregex/prefilter"
)

// isUniversalMatch checks if the given regex AST matches everything (like .*).
// A universal match is:
//   - OpStar/OpPlus of OpAnyChar or OpAnyCharNotNL
//   - Empty pattern (matches empty string at any position)
//
// This is used to optimize Find for patterns like `.*connection.*` where
// we know match bounds without scanning.
func isUniversalMatch(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}

	switch re.Op {
	case syntax.OpStar, syntax.OpPlus:
		// .* or .+ - check if sub is any-char
		if len(re.Sub) == 1 {
			sub := re.Sub[0]
			if sub.Op == syntax.OpAnyChar || sub.Op == syntax.OpAnyCharNotNL {
				return true
			}
		}
	case syntax.OpEmptyMatch:
		// Empty matches zero-width at any position
		return true
	}
	return false
}

// prefixMatchesEmptyEverywhere reports whether re can match the empty string
// at any position without consulting zero-width assertions. Composite
// prefixes like `.*(?:x)?` are included; anchors stay out so an empty match
// is not assumed at an arbitrary position.
func prefixMatchesEmptyEverywhere(re *syntax.Regexp) bool {
	return !hasZeroWidthAssertion(re) && canMatchEmpty(re)
}

// isPrefixGreedy reports whether the leading wildcard of the prefix can
// consume a later inner-literal candidate, so leftmost-first semantics prefer
// the later candidate when the match start is unchanged. Dot wildcards always
// qualify; a character-class repeat qualifies only when its class can match
// every rune of some inner literal (e.g. [a-z0-9]+ with inner "a"; email/URI
// classes exclude "@" and ":" and stay on the first-candidate fast path).
func isPrefixGreedy(re *syntax.Regexp, lits *literal.Seq) bool {
	re = unwrapCaptures(re)
	for re != nil && re.Op == syntax.OpConcat && len(re.Sub) > 0 {
		re = unwrapCaptures(re.Sub[0])
	}
	if re == nil || (re.Op != syntax.OpStar && re.Op != syntax.OpPlus) ||
		len(re.Sub) != 1 || re.Flags&syntax.NonGreedy != 0 {
		return false
	}
	sub := unwrapCaptures(re.Sub[0])
	if sub == nil {
		return false
	}
	switch sub.Op {
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	case syntax.OpCharClass:
		return classOverlapsLiterals(sub, lits)
	}
	return false
}

// classOverlapsLiterals reports whether the class can consume every rune of
// at least one inner literal variant. Invalid literal bytes are treated as
// overlapping to stay conservative.
func classOverlapsLiterals(class *syntax.Regexp, lits *literal.Seq) bool {
	if lits == nil || lits.IsEmpty() {
		return true
	}
	for i := 0; i < lits.Len(); i++ {
		b := lits.Get(i).Bytes
		if len(b) == 0 {
			continue
		}
		allCovered := true
		for len(b) > 0 {
			r, w := utf8.DecodeRune(b)
			if r == utf8.RuneError && w == 1 {
				return true
			}
			if !classContainsRune(class.Rune, r) {
				allCovered = false
				break
			}
			b = b[w:]
		}
		if allCovered {
			return true
		}
	}
	return false
}

func hasZeroWidthAssertion(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	switch re.Op {
	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText,
		syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return true
	}
	for _, sub := range re.Sub {
		if hasZeroWidthAssertion(sub) {
			return true
		}
	}
	return false
}

// isStartAnchorOnly checks if an AST only contains start-of-text/line anchors.
// Patterns like ^, ^+, ^^^ only match at position 0, so if inner literal is
// found at position 0, the prefix trivially matches.
func isStartAnchorOnly(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}

	switch re.Op {
	case syntax.OpBeginText, syntax.OpBeginLine:
		// ^ or \A - matches at position 0
		return true
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest:
		// ^+, ^*, ^? - check if sub is start anchor
		if len(re.Sub) == 1 {
			return isStartAnchorOnly(re.Sub[0])
		}
	case syntax.OpConcat:
		// ^^ or ^+^+ - all elements must be start anchors
		for _, sub := range re.Sub {
			if !isStartAnchorOnly(sub) {
				return false
			}
		}
		return len(re.Sub) > 0
	case syntax.OpCapture:
		// (^) - check sub
		if len(re.Sub) == 1 {
			return isStartAnchorOnly(re.Sub[0])
		}
	case syntax.OpEmptyMatch:
		// Empty string at position 0 is trivially matching
		return true
	}
	return false
}

// isDotallStar reports whether re is .* with a dot that matches newlines
// ((?s)). Only the star form may take the whole-input shortcut: .+ requires
// at least one prefix/suffix rune.
func isDotallStar(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	for re.Op == syntax.OpCapture && len(re.Sub) == 1 {
		re = re.Sub[0]
	}
	return re.Op == syntax.OpStar && len(re.Sub) == 1 && re.Sub[0].Op == syntax.OpAnyChar
}

// endsWithDotallStar reports whether re ends with a greedy dotall .*.
func endsWithDotallStar(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	switch re.Op {
	case syntax.OpCapture:
		if len(re.Sub) == 1 {
			return endsWithDotallStar(re.Sub[0])
		}
	case syntax.OpConcat:
		if len(re.Sub) > 0 {
			return endsWithDotallStar(re.Sub[len(re.Sub)-1])
		}
	default:
		return isDotallStar(re) && re.Flags&syntax.NonGreedy == 0
	}
	return false
}

// canConsumeNewline checks the entire subtree, including alternatives before
// a trailing .* that could move the match to a different line.
func canConsumeNewline(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpLiteral:
		return slices.Contains(re.Rune, '\n')
	case syntax.OpCharClass:
		return classContainsRune(re.Rune, '\n')
	case syntax.OpAnyChar:
		return true
	}
	for _, sub := range re.Sub {
		if canConsumeNewline(sub) {
			return true
		}
	}
	return false
}

// endsWithUniversalMatch checks if suffix AST ends with .* (greedy any).
// For suffix like `connection.*`, this detects the trailing .*.
func endsWithUniversalMatch(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}

	switch re.Op {
	case syntax.OpStar, syntax.OpPlus:
		// Only a greedy tail extends to the end of the line or input.
		if len(re.Sub) == 1 && re.Flags&syntax.NonGreedy == 0 {
			sub := re.Sub[0]
			if sub.Op == syntax.OpAnyChar || sub.Op == syntax.OpAnyCharNotNL {
				return true
			}
		}
	case syntax.OpConcat:
		// Concatenation - check if last element is .*
		if len(re.Sub) > 0 {
			return endsWithUniversalMatch(re.Sub[len(re.Sub)-1])
		}
	case syntax.OpCapture:
		// Unwrap capture groups
		if len(re.Sub) == 1 {
			return endsWithUniversalMatch(re.Sub[0])
		}
	}
	return false
}

// ErrNoInnerLiterals indicates that no inner literals could be extracted for ReverseInner strategy.
// This is not a fatal error - it just means ReverseInner optimization cannot be used.
var ErrNoInnerLiterals = errors.New("no inner literals available for ReverseInner strategy")

// ReverseInnerSearcher performs inner literal prefilter + bidirectional DFA search.
//
// This strategy is used for patterns with inner literals like `prefix.*inner.*suffix` where:
//   - The pattern has a good inner literal for prefiltering
//   - Has wildcards/repetitions both BEFORE and AFTER the inner literal
//   - Can use bidirectional DFA to find exact match bounds
//
// Algorithm:
//  1. Extract inner literals from pattern
//  2. Build prefilter for inner literals
//  3. Search algorithm:
//     a. Prefilter finds inner literal candidates in haystack
//     b. For each candidate at position P:
//     - Reverse DFA scans backward from P to find match START
//     - Forward DFA verifies the suffix (including the literal) anchored at P
//     c. Resolve competing candidates in leftmost-first order
//
// Performance:
//   - Forward search: O(n*m) where n=haystack length, m=pattern length
//   - ReverseInner: O(k*(m1+m2)) where k=number of inner candidates, m1=prefix length, m2=suffix length
//   - Speedup: 10-100x for patterns like `ERROR.*connection.*timeout` on large haystacks
//
// Example:
//
//	// Pattern `ERROR.*connection.*timeout` on 1MB log with 5 "connection" occurrences
//	// Forward: tries pattern match at every position (~1M attempts)
//	// ReverseInner: prefilter finds 5 "connection" positions, bidirectional DFA verifies (~5 attempts)
//	// Speedup: ~200,000x
type ReverseInnerSearcher struct {
	forwardNFA       *nfa.NFA
	reverseNFA       *nfa.NFA
	reverseDFA       *lazy.DFA
	forwardDFA       *lazy.DFA
	prefilter        prefilter.Prefilter
	pikevms          *pikeVMPool // NFA fallback; a search takes its own PikeVM from the pool
	innerLen         int         // Length of the inner literal for calculating positions
	prefixCanBeEmpty bool        // True if the prefix matches empty everywhere (e.g. .*, .*x?)
	checkLater       bool        // A greedy prefix may prefer a candidate with a different end
	universalDotall  bool        // True if both universal dots are dotall .* (match spans whole input)
	innerComplete    bool        // True if the inner literal prefilter covers every possible match
	startAnchored    bool        // True if prefix only contains start anchors (^, ^+, etc.)
	fwdCachePool     sync.Pool
	revCachePool     sync.Pool
}

// NewReverseInnerSearcher creates a reverse inner searcher using AST splitting.
//
// The key optimization (from rust-regex):
//   - Build reverse NFA from PREFIX AST only (not full pattern)
//   - Build forward NFA from SUFFIX AST only (not full pattern)
//   - This enables true bidirectional search with 10-100x speedup
//
// Requirements:
//   - InnerLiteralInfo must have PrefixAST and SuffixAST populated
//   - Inner literal must have wildcards both before and after
//   - Prefilter must be available
//
// Parameters:
//   - fullNFA: the compiled NFA for the full pattern (for fallback)
//   - innerInfo: extracted inner literal info with split AST
//   - config: DFA configuration for reverse/forward DFA cache
//
// Returns error if reverse inner optimization cannot be applied:
//   - ErrNoInnerLiterals: no inner literals available
//   - ErrNoPrefilter: prefilter could not be built
//   - DFA compilation errors
func NewReverseInnerSearcher(
	fullNFA *nfa.NFA,
	innerInfo *literal.InnerLiteralInfo,
	config lazy.Config,
) (*ReverseInnerSearcher, error) {
	// Validate input: a partial literal set cannot gate candidates safely.
	if innerInfo == nil || innerInfo.Literals == nil || innerInfo.Literals.IsEmpty() ||
		innerInfo.Literals.IsPartialCoverage() {
		return nil, ErrNoInnerLiterals
	}

	// Get inner length from longest common prefix
	lcp := innerInfo.Literals.LongestCommonPrefix()
	if len(lcp) == 0 {
		return nil, ErrNoInnerLiterals
	}
	innerLen := len(lcp)

	// Build prefilter from inner literals
	builder := prefilter.NewBuilder(nil, innerInfo.Literals)
	pre := builder.Build()
	if pre == nil {
		return nil, ErrNoPrefilter
	}

	// Build reverse NFA from PREFIX AST only (the key optimization!)
	// This is what rust-regex does in reverse_inner.rs
	var prefixNFA *nfa.NFA
	var err error
	if innerInfo.PrefixAST != nil {
		compiler := nfa.NewCompiler(nfa.CompilerConfig{
			UTF8:     true,
			Anchored: false,
		})
		prefixNFA, err = compiler.CompileRegexp(innerInfo.PrefixAST)
		if err != nil {
			return nil, err
		}
	} else {
		// Fallback to full pattern if no prefix AST
		prefixNFA = fullNFA
	}

	// A dot/class/literal with LookInvalidUTF8 loses its guard in the reverse
	// NFA; a universal .* / .+ prefix is unaffected, anything else is rejected.
	prefixCanBeEmpty := prefixMatchesEmptyEverywhere(innerInfo.PrefixAST)
	prefixGreedy := isPrefixGreedy(innerInfo.PrefixAST, innerInfo.Literals)
	if hasUnsafeLookInvalidUTF8(innerInfo.PrefixAST) {
		return nil, ErrUnsafeReverseLook
	}

	// Build reverse NFA from prefix
	reverseNFA := nfa.Reverse(prefixNFA)

	// Build reverse DFA from reverse prefix NFA.
	// Disable BreakAtMatch for reverse DFA.
	revConfig := config
	revConfig.BreakAtMatch = false
	reverseDFA, err := lazy.CompileWithConfig(reverseNFA, revConfig)
	if err != nil {
		return nil, err
	}

	// The suffix includes the inner literal. Anchor its NFA as well so
	// fallback searches cannot skip a failed candidate and match a later one.
	var suffixNFA *nfa.NFA
	if innerInfo.SuffixAST != nil {
		compiler := nfa.NewCompiler(nfa.CompilerConfig{
			UTF8:     true,
			Anchored: true,
		})
		suffixNFA, err = compiler.CompileRegexp(innerInfo.SuffixAST)
		if err != nil {
			return nil, err
		}
	} else {
		// Fallback to full pattern if no suffix AST
		suffixNFA = fullNFA
	}

	// Build forward DFA from suffix NFA
	forwardDFA, err := lazy.CompileWithConfig(suffixNFA, config)
	if err != nil {
		return nil, err
	}

	// A greedy wildcard tail fixes the end at the end of the input (dotall)
	// or the end of the line if neither half can consume a newline.
	prefix, suffix := innerInfo.PrefixAST, innerInfo.SuffixAST
	dotallTail := endsWithDotallStar(suffix)
	lineBounded := isUniversalMatch(prefix) && endsWithUniversalMatch(suffix) &&
		!canConsumeNewline(prefix) && !canConsumeNewline(suffix)
	// Check if prefix is only start anchors (^, ^+, etc.) - trivially matches at position 0
	startAnchored := isStartAnchorOnly(innerInfo.PrefixAST)

	s := &ReverseInnerSearcher{
		forwardNFA:       suffixNFA,
		reverseNFA:       reverseNFA,
		reverseDFA:       reverseDFA,
		forwardDFA:       forwardDFA,
		prefilter:        pre,
		pikevms:          newPikeVMPool(fullNFA), // NFA fallback uses the full pattern
		innerLen:         innerLen,
		prefixCanBeEmpty: prefixCanBeEmpty,
		checkLater:       prefixGreedy && !dotallTail && !lineBounded,
		universalDotall:  isDotallStar(prefix) && dotallTail,
		innerComplete:    !innerInfo.Literals.IsPartialCoverage(),
		startAnchored:    startAnchored,
	}
	s.fwdCachePool = sync.Pool{
		New: func() any { return s.forwardDFA.NewCache() },
	}
	s.revCachePool = sync.Pool{
		New: func() any { return s.reverseDFA.NewCache() },
	}
	return s, nil
}

// prefixEmptyMatches reports whether the prefix can match the empty string at
// candidate position pos when the search starts at at.
func (s *ReverseInnerSearcher) prefixEmptyMatches(pos, at int) bool {
	if pos != at {
		return false
	}
	return s.prefixCanBeEmpty || (at == 0 && s.startAnchored)
}

type reverseInnerCandidateStatus uint8

const (
	candidateOK reverseInnerCandidateStatus = iota
	candidateReverseFailed
	candidateSuffixFailed
	candidateQuadratic
)

// evaluateCandidate resolves one inner-literal candidate into match bounds.
func (s *ReverseInnerSearcher) evaluateCandidate(
	revCache, fwdCache *lazy.DFACache, haystack []byte, at, pos, minMatchStart int,
) (matchStart, matchEnd int, status reverseInnerCandidateStatus) {
	matchStart = at
	if !s.prefixEmptyMatches(pos, at) {
		matchStart = s.reverseDFA.SearchReverseLimited(revCache, haystack, at, pos, minMatchStart)
		if matchStart == lazy.SearchReverseLimitedQuadratic {
			return 0, 0, candidateQuadratic
		}
		if matchStart < 0 || matchStart < at {
			return 0, 0, candidateReverseFailed
		}
	}
	// Both halves must meet at pos. Preserve the original input for
	// assertions and use the absolute end returned by the anchored search.
	matchEnd = s.forwardDFA.SearchAtAnchored(fwdCache, haystack, pos)
	if matchEnd < 0 {
		return 0, 0, candidateSuffixFailed
	}
	return matchStart, matchEnd, candidateOK
}

// Find returns the first match using the same candidate checks as FindAll.
func (s *ReverseInnerSearcher) Find(haystack []byte) *Match {
	start, end, found := s.FindIndicesAt(haystack, 0)
	if !found {
		return nil
	}
	return NewMatch(start, end, haystack)
}

// IsMatch checks if the pattern matches using inner prefilter + bidirectional DFA.
//
// This is optimized for boolean matching:
//   - Uses prefilter for fast candidate finding
//   - Uses bidirectional DFA for fast verification
//   - No Match object allocation
//   - Early termination on first match
//   - Anti-quadratic guard: tracks minStart to avoid re-scanning already-checked regions
//
// Algorithm:
//  1. Prefilter finds inner literal candidates
//  2. For each candidate:
//     a. Reverse DFA checks if we can reach inner from start (with anti-quadratic guard)
//     b. Forward DFA checks if we can reach end from inner
//  3. Return true on first valid match
func (s *ReverseInnerSearcher) IsMatch(haystack []byte) bool {
	if len(haystack) == 0 {
		return false
	}

	// Acquire caches once for the entire candidate loop
	revCache := s.revCachePool.Get().(*lazy.DFACache)
	fwdCache := s.fwdCachePool.Get().(*lazy.DFACache)
	defer s.revCachePool.Put(revCache)
	defer s.fwdCachePool.Put(fwdCache)

	return s.isMatchAt(haystack, 0, fwdCache, revCache)
}

func (s *ReverseInnerSearcher) isMatchAt(haystack []byte, at int, fwdCache, revCache *lazy.DFACache) bool {
	minStart := at
	for searchStart := at; searchStart < len(haystack); {
		pos := s.prefilter.Find(haystack, searchStart)
		if pos < 0 {
			return false
		}

		// Skip the first reverse scan for a nullable prefix. On retries
		// keep the overlap guard so failed suffix scans stay bounded.
		prefixMatches := searchStart == at && (s.prefixCanBeEmpty || (pos == 0 && s.startAnchored))
		if !prefixMatches && pos > at {
			start := s.reverseDFA.SearchReverseLimited(revCache, haystack, at, pos, minStart)
			if start == lazy.SearchReverseLimitedQuadratic {
				_, _, matched := s.pikevms.searchAt(haystack, at)
				return matched
			}
			prefixMatches = start >= at
		}
		if prefixMatches && s.forwardDFA.IsMatchAtAnchored(fwdCache, haystack, pos) {
			return true
		}
		minStart = pos + s.innerLen
		searchStart = pos + 1
	}
	return false
}

// FindIndicesAt returns match indices starting from position 'at' - zero allocation version.
// This is used by FindAll* operations for efficient iteration.
// Includes anti-quadratic guard to prevent O(n^2) behavior with many inner literal false positives.
func (s *ReverseInnerSearcher) FindIndicesAt(haystack []byte, at int) (start, end int, found bool) {
	revCache := s.revCachePool.Get().(*lazy.DFACache)
	fwdCache := s.fwdCachePool.Get().(*lazy.DFACache)
	defer s.revCachePool.Put(revCache)
	defer s.fwdCachePool.Put(fwdCache)
	return s.findIndicesAtImpl(haystack, at, fwdCache, revCache)
}

// FindIndicesAtWithCaches is like FindIndicesAt but uses externally provided caches
// instead of pool.Get/Put. This eliminates per-call pool overhead in FindAll loops
// where the caller already holds caches for the entire iteration.
func (s *ReverseInnerSearcher) FindIndicesAtWithCaches(haystack []byte, at int, fwdCache, revCache *lazy.DFACache) (start, end int, found bool) {
	if fwdCache == nil || revCache == nil {
		return s.FindIndicesAt(haystack, at)
	}
	return s.findIndicesAtImpl(haystack, at, fwdCache, revCache)
}

// findIndicesAtImpl is the shared implementation for FindIndicesAt and FindIndicesAtWithCaches.
func (s *ReverseInnerSearcher) findIndicesAtImpl(haystack []byte, at int, fwdCache, revCache *lazy.DFACache) (start, end int, found bool) {
	if at >= len(haystack) {
		return -1, -1, false
	}

	// Dotall stars fix the bounds only after verifying the entire suffix.
	// A prefilter hit can represent just a common prefix of the alternatives.
	if s.universalDotall {
		if s.isMatchAt(haystack, at, fwdCache, revCache) {
			return at, len(haystack), true
		}
		return -1, -1, false
	}

	minMatchStart := at
	for searchStart := at; searchStart < len(haystack); {
		pos := s.prefilter.Find(haystack, searchStart)
		if pos < 0 {
			if searchStart == at && s.innerComplete {
				return -1, -1, false
			}
			break
		}

		start, end, status := s.evaluateCandidate(revCache, fwdCache, haystack, at, pos, minMatchStart)
		switch status {
		case candidateOK:
			// A greedy prefix can consume another candidate at the same
			// start. Resolve competing matches in one linear forward scan.
			if s.checkLater && s.prefilter.Find(haystack, pos+1) >= 0 {
				return s.pikevms.searchAt(haystack, at)
			}
			return start, end, true
		case candidateQuadratic:
			return s.pikevms.searchAt(haystack, at)
		}
		// A reverse scan reaching the previous candidate may be clipped.
		// SearchReverseLimited signals this so we can fall back to PikeVM.
		minMatchStart = pos + s.innerLen
		searchStart = pos + 1
	}

	return s.pikevms.searchAt(haystack, at)
}
