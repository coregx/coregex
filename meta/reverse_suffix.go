package meta

import (
	"bytes"
	"errors"
	"sync"

	"github.com/coregx/coregex/dfa/lazy"
	"github.com/coregx/coregex/literal"
	"github.com/coregx/coregex/nfa"
	"github.com/coregx/coregex/prefilter"
)

// ErrNoPrefilter indicates that no prefilter could be built for suffix literals.
// This is not a fatal error - it just means ReverseSuffix optimization cannot be used.
var ErrNoPrefilter = errors.New("no prefilter available for suffix literals")

// lineStartBefore returns the position of the start of the line containing pos.
// For .* (AnyCharNotNL) patterns, match cannot cross \n boundaries.
// Returns at if no \n found between at and pos.
func lineStartBefore(haystack []byte, at, pos int) int {
	if at >= pos {
		return at
	}
	idx := bytes.LastIndexByte(haystack[at:pos], '\n')
	if idx >= 0 {
		return at + idx + 1
	}
	return at
}

// ReverseSuffixSearcher performs suffix literal prefilter + reverse DFA search.
//
// This strategy is used for patterns with literal suffixes like `.*\.txt` where:
//   - The pattern is NOT anchored at start (^)
//   - Has a good suffix literal for prefiltering
//   - Can use reverse DFA to verify the prefix pattern
//
// Algorithm:
//  1. Extract suffix literals from pattern
//  2. Build prefilter for suffix literals
//  3. Search algorithm:
//     a. Prefilter finds suffix candidates in haystack
//     b. For each candidate:
//     - Build reverse search from haystack start to suffix end
//     - Use reverse DFA to verify prefix pattern
//     - If match, use forward DFA to find full match end
//     c. Return first match
//
// Performance:
//   - Forward naive search: O(n*m) where n=haystack length, m=pattern length
//   - ReverseSuffix: O(k*m) where k=number of suffix candidates (usually k << n)
//   - Speedup: 10-100x for patterns like `.*\.txt` on large haystacks
//
// Example:
//
//	// Pattern `.*\.txt` on 1MB data with 10 `.txt` occurrences
//	// Forward: tries pattern match at every position (~1M attempts)
//	// ReverseSuffix: prefilter finds 10 `.txt` positions, reverse DFA verifies (~10 attempts)
//	// Speedup: ~100,000x
type ReverseSuffixSearcher struct {
	forwardNFA     *nfa.NFA
	reverseNFA     *nfa.NFA
	reverseDFA     *lazy.DFA
	forwardDFA     *lazy.DFA
	prefilter      prefilter.Prefilter
	pikevms        *pikeVMPool // NFA fallback; a search takes its own PikeVM from the pool
	suffixLen      int         // Length of the suffix literal for calculating revEnd
	suffixBytes    []byte      // Suffix literal bytes for FindLast optimization
	matchStartZero bool        // True if pattern starts with .* (match always starts at 0)
	fwdCachePool   sync.Pool
	revCachePool   sync.Pool
}

// NewReverseSuffixSearcher creates a reverse suffix searcher from forward NFA.
//
// Requirements:
//   - Pattern must have good suffix literals
//   - Pattern must NOT be start-anchored (^)
//   - Prefilter must be available
//
// Parameters:
//   - forwardNFA: the compiled forward NFA
//   - suffixLiterals: extracted suffix literals from pattern
//   - config: DFA configuration for reverse DFA cache
//
// Returns nil if reverse suffix optimization cannot be applied.
func NewReverseSuffixSearcher(
	forwardNFA *nfa.NFA,
	suffixLiterals *literal.Seq,
	config lazy.Config,
	matchStartZero bool,
) (*ReverseSuffixSearcher, error) {
	// Get suffix bytes from longest common suffix
	var suffixBytes []byte
	if suffixLiterals != nil && !suffixLiterals.IsEmpty() {
		suffixBytes = suffixLiterals.LongestCommonSuffix()
	}
	if len(suffixBytes) == 0 {
		return nil, ErrNoPrefilter
	}
	suffixLen := len(suffixBytes)

	// Build prefilter from suffix literals
	if suffixLiterals.Len() > 1 {
		// Candidate positions must refer to the common suffix used for revEnd.
		suffixLiterals = literal.NewSeq(literal.NewLiteral(suffixBytes, false))
	}
	builder := prefilter.NewBuilder(nil, suffixLiterals)
	pre := builder.Build()
	if pre == nil {
		// No prefilter available - cannot use this optimization
		return nil, ErrNoPrefilter
	}

	// Build reverse NFA - unanchored (we need to match from any position backward)
	// Unlike ReverseAnchored, we don't use ReverseAnchored() because we're not
	// searching for $ anchor, but for suffix literals.
	reverseNFA := nfa.Reverse(forwardNFA)

	// Build reverse DFA from reverse NFA.
	// Disable BreakAtMatch for reverse DFA.
	revConfig := config
	revConfig.BreakAtMatch = false
	reverseDFA, err := lazy.CompileWithConfig(reverseNFA, revConfig)
	if err != nil {
		return nil, err
	}

	// Build forward DFA for finding match end after reverse match
	forwardDFA, err := lazy.CompileWithConfig(forwardNFA, config)
	if err != nil {
		return nil, err
	}

	// matchStartZero is true only when pattern has .* prefix (e.g., `.*\.txt`).
	// Only OpStar(AnyChar) guarantees match starts at 0/at — skip reverse DFA.
	// Other wildcards like .+, [^\s]+, \w{2,8} do NOT guarantee this.
	s := &ReverseSuffixSearcher{
		forwardNFA:     forwardNFA,
		reverseNFA:     reverseNFA,
		reverseDFA:     reverseDFA,
		forwardDFA:     forwardDFA,
		prefilter:      pre,
		pikevms:        newPikeVMPool(forwardNFA),
		suffixLen:      suffixLen,
		suffixBytes:    suffixBytes,
		matchStartZero: matchStartZero,
	}
	s.fwdCachePool = sync.Pool{
		New: func() any { return s.forwardDFA.NewCache() },
	}
	s.revCachePool = sync.Pool{
		New: func() any { return s.reverseDFA.NewCache() },
	}
	return s, nil
}

// Find searches using suffix literal prefilter + reverse DFA and returns the match.
//
// Algorithm (find LAST suffix for greedy semantics):
//  1. Use prefilter to find the LAST suffix literal candidate
//  2. Use reverse DFA to find match START (leftmost)
//  3. Return match immediately (no forward scan needed!)
//
// Why find LAST suffix?
//   - Pattern `.*\.txt` is greedy - `.*` matches as much as possible
//   - For input "a.txt.txt", the greedy match is the ENTIRE string [0:9]
//   - Finding the LAST `.txt` (at position 5) and reverse scanning gives us this
//   - No expensive forward DFA scan needed!
//
// Performance:
//   - Single prefilter scan to find last suffix: O(n)
//   - Single reverse DFA scan: O(n)
//   - Total: O(n) with small constant
//
// Example:
//
//	Pattern: `.*\.txt`
//	Haystack: "a.txt.txt"
//	Suffix literal: `.txt`
//
//	1. Prefilter finds LAST `.txt` at position 5
//	2. Reverse DFA from [0,9] finds match start = 0
//	3. Return [0:9] = "a.txt.txt" (greedy!)
func (s *ReverseSuffixSearcher) Find(haystack []byte) *Match {
	if len(haystack) == 0 {
		return nil
	}

	// For matchStartZero (a non-dotall .* prefix), the leftmost match is on the
	// line of the FIRST suffix, not the last one (#191); FindAt implements that.
	if s.matchStartZero {
		return s.FindAt(haystack, 0)
	}

	// For bounded wildcards (e.g., \d+\.\d+\.35), find the FIRST suffix
	// candidate for leftmost match semantics. LastIndex would give rightmost.
	firstPos := bytes.Index(haystack, s.suffixBytes)
	if firstPos == -1 {
		return nil
	}

	// Acquire caches once for the entire candidate loop
	revCache := s.revCachePool.Get().(*lazy.DFACache)
	fwdCache := s.fwdCachePool.Get().(*lazy.DFACache)
	defer s.revCachePool.Put(revCache)
	defer s.fwdCachePool.Put(fwdCache)

	// Try each suffix candidate left-to-right until we find a valid match.
	// This ensures leftmost semantics for multi-wildcard patterns.
	pos := firstPos
	for pos >= 0 && pos+s.suffixLen <= len(haystack) {
		revEnd := pos + s.suffixLen

		// Use reverse DFA to find match START position
		matchStart := s.reverseDFA.SearchReverse(revCache, haystack, 0, revEnd)
		if matchStart >= 0 {
			// Forward verification: get correct greedy match end.
			matchEnd := s.forwardDFA.SearchAtAnchored(fwdCache, haystack, matchStart)
			if matchEnd >= 0 {
				return NewMatch(matchStart, matchEnd, haystack)
			}
			// DFA failed — fallback to PikeVM
			start, end, found := s.pikevms.searchAt(haystack, matchStart)
			if found {
				return NewMatch(start, end, haystack)
			}
		}

		// Try next suffix candidate
		next := bytes.Index(haystack[pos+1:], s.suffixBytes)
		if next == -1 {
			break
		}
		pos = pos + 1 + next
	}

	// No valid match found
	return nil
}

// FindAt searches for a match starting from position 'at' using suffix prefilter + reverse DFA.
//
// Unlike Find() which returns the greedy (last suffix) match, FindAt returns the first
// match starting at or after position 'at'. This is essential for FindAll iteration.
//
// Algorithm:
//  1. Use prefilter to find suffix candidates >= at
//  2. For each candidate, use reverse DFA to find match START (from 'at' position)
//  3. Return first valid match [start, suffixEnd]
//  4. Anti-quadratic guard (minStart) prevents re-scanning already-checked regions
//
// Performance:
//   - Prefilter scan: O(n) from 'at' position
//   - Reverse DFA verification: O(m) where m is match length
//   - Anti-quadratic guard ensures total work across all candidates is O(n)
func (s *ReverseSuffixSearcher) FindAt(haystack []byte, at int) *Match {
	if at >= len(haystack) {
		return nil
	}

	searchStart := at
	minStart := at // Anti-quadratic guard

	// Acquire caches once for the entire candidate loop
	revCache := s.revCachePool.Get().(*lazy.DFACache)
	fwdCache := s.fwdCachePool.Get().(*lazy.DFACache)
	defer s.revCachePool.Put(revCache)
	defer s.fwdCachePool.Put(fwdCache)

	for {
		// Find next suffix candidate starting from searchStart
		pos := s.prefilter.Find(haystack, searchStart)
		if pos == -1 {
			return nil
		}

		// Calculate suffix end position
		suffixEnd := pos + s.suffixLen
		if suffixEnd > len(haystack) {
			suffixEnd = len(haystack)
		}

		// For unanchored patterns (like .*@suffix), .* cannot cross \n.
		// Match starts at the beginning of the line containing 'pos'.
		// For greedy semantics, find the LAST suffix on that line.
		if s.matchStartZero {
			// Find start of the line containing the suffix candidate
			matchLineStart := lineStartBefore(haystack, at, pos)
			// Find end of this line
			lineEnd := bytes.IndexByte(haystack[pos:], '\n')
			var lineEndAbs int
			if lineEnd == -1 {
				lineEndAbs = len(haystack)
			} else {
				lineEndAbs = pos + lineEnd
			}
			// Find LAST suffix on this line for greedy match
			lastPos := bytes.LastIndex(haystack[matchLineStart:lineEndAbs], s.suffixBytes)
			if lastPos >= 0 {
				matchEnd := matchLineStart + lastPos + s.suffixLen
				if matchEnd > len(haystack) {
					matchEnd = len(haystack)
				}
				return NewMatch(matchLineStart, matchEnd, haystack)
			}
			return nil
		}

		// Use reverse DFA with anti-quadratic guard to find match START position
		matchStart := s.reverseDFA.SearchReverseLimited(revCache, haystack, at, suffixEnd, minStart)
		if matchStart >= 0 {
			// Forward verification: get correct greedy match end (Issue #124)
			matchEnd := s.forwardDFA.SearchAtAnchored(fwdCache, haystack, matchStart)
			if matchEnd >= 0 {
				return NewMatch(matchStart, matchEnd, haystack)
			}
			// DFA failed — fallback to PikeVM
			fwdStart, fwdEnd, found := s.pikevms.searchAt(haystack, matchStart)
			if found {
				return NewMatch(fwdStart, fwdEnd, haystack)
			}
			return nil
		}
		if matchStart == lazy.SearchReverseLimitedQuadratic {
			// Quadratic behavior detected - fall back to PikeVM
			start, end, found := s.pikevms.searchAt(haystack, at)
			if found {
				return NewMatch(start, end, haystack)
			}
			return nil
		}

		// Update anti-quadratic guard
		minStart = suffixEnd

		// Try next candidate
		searchStart = pos + 1
		if searchStart >= len(haystack) {
			return nil
		}
	}
}

// FindIndicesAt returns match indices starting from position 'at' - zero allocation version.
// Includes anti-quadratic guard to prevent O(n^2) behavior with many suffix false positives.
func (s *ReverseSuffixSearcher) FindIndicesAt(haystack []byte, at int) (start, end int, found bool) {
	revCache := s.revCachePool.Get().(*lazy.DFACache)
	fwdCache := s.fwdCachePool.Get().(*lazy.DFACache)
	defer s.revCachePool.Put(revCache)
	defer s.fwdCachePool.Put(fwdCache)
	return s.findIndicesAtImpl(haystack, at, fwdCache, revCache)
}

// FindIndicesAtWithCaches is like FindIndicesAt but uses externally provided caches
// instead of pool.Get/Put. This eliminates per-call pool overhead in FindAll loops
// where the caller already holds caches for the entire iteration.
func (s *ReverseSuffixSearcher) FindIndicesAtWithCaches(haystack []byte, at int, fwdCache, revCache *lazy.DFACache) (start, end int, found bool) {
	if fwdCache == nil || revCache == nil {
		return s.FindIndicesAt(haystack, at)
	}
	return s.findIndicesAtImpl(haystack, at, fwdCache, revCache)
}

// findIndicesAtImpl is the shared implementation for FindIndicesAt and FindIndicesAtWithCaches.
func (s *ReverseSuffixSearcher) findIndicesAtImpl(haystack []byte, at int, fwdCache, revCache *lazy.DFACache) (start, end int, found bool) {
	if at >= len(haystack) {
		return -1, -1, false
	}

	searchStart := at
	minStart := at

	for {
		pos := s.prefilter.Find(haystack, searchStart)
		if pos == -1 {
			return -1, -1, false
		}

		suffixEnd := pos + s.suffixLen
		if suffixEnd > len(haystack) {
			suffixEnd = len(haystack)
		}

		if s.matchStartZero {
			// .* (AnyCharNotNL) cannot cross \n boundaries.
			// Find the line containing the suffix candidate.
			lineStart := lineStartBefore(haystack, at, pos)
			lineEnd := bytes.IndexByte(haystack[pos:], '\n')
			var lineEndAbs int
			if lineEnd == -1 {
				lineEndAbs = len(haystack)
			} else {
				lineEndAbs = pos + lineEnd
			}
			// Find LAST suffix on this line for greedy match
			lastPos := bytes.LastIndex(haystack[lineStart:lineEndAbs], s.suffixBytes)
			if lastPos >= 0 {
				matchEnd := lineStart + lastPos + s.suffixLen
				if matchEnd > len(haystack) {
					matchEnd = len(haystack)
				}
				return lineStart, matchEnd, true
			}
			return -1, -1, false
		}

		matchStart := s.reverseDFA.SearchReverseLimited(revCache, haystack, at, suffixEnd, minStart)
		if matchStart >= 0 {
			matchEnd := s.forwardDFA.SearchAtAnchored(fwdCache, haystack, matchStart)
			if matchEnd >= 0 {
				return matchStart, matchEnd, true
			}
			return s.pikevms.searchAt(haystack, matchStart)
		}
		if matchStart == lazy.SearchReverseLimitedQuadratic {
			return s.pikevms.searchAt(haystack, at)
		}

		minStart = suffixEnd
		searchStart = pos + 1
		if searchStart >= len(haystack) {
			return -1, -1, false
		}
	}
}

// IsMatch checks if the pattern matches using suffix prefilter + reverse DFA.
//
// This is optimized for boolean matching:
//   - Uses prefilter for fast candidate finding
//   - Uses reverse DFA for fast prefix verification
//   - No Match object allocation
//   - Early termination on first match
//   - ZERO PikeVM calls - reverse DFA confirmation is sufficient
//   - Anti-quadratic guard: tracks minStart to avoid re-scanning already-checked regions
func (s *ReverseSuffixSearcher) IsMatch(haystack []byte) bool {
	if len(haystack) == 0 {
		return false
	}

	if s.matchStartZero {
		// The start comes from the line, not the reverse NFA; verify with the
		// forward DFA, which preserves LookInvalidUTF8 semantics.
		fwdCache := s.fwdCachePool.Get().(*lazy.DFACache)
		matched := s.forwardDFA.IsMatch(fwdCache, haystack)
		s.fwdCachePool.Put(fwdCache)
		return matched
	}

	// Use prefilter to find suffix candidates
	start := 0
	// Anti-quadratic guard: tracks the minimum position the reverse scan should reach.
	// After scanning [0, revEnd) and finding no match, there is no reason to scan
	// that region again for subsequent candidates. Update minStart = revEnd.
	minStart := 0
	for {
		// Find next suffix candidate
		pos := s.prefilter.Find(haystack, start)
		if pos == -1 {
			// No more candidates
			return false
		}

		// Reverse search from haystack start to suffix end
		// pos is the START of the suffix, so we need to add suffixLen
		revEnd := pos + s.suffixLen
		if revEnd > len(haystack) {
			revEnd = len(haystack)
		}

		// Use reverse DFA to check if we can reach suffix from start
		// ZERO-ALLOCATION: IsMatchReverse scans backward without byte reversal
		//
		// KEY OPTIMIZATION: If reverse DFA matches, the forward pattern definitely
		// matches haystack[0:revEnd]. No need to verify with PikeVM again!
		// This eliminates the redundant full-haystack scan that was causing
		// 6-8x slowdown vs stdlib.
		//
		// Anti-quadratic: Use SearchReverseLimited to avoid re-scanning [0, minStart).
		// If the limited search signals quadratic behavior, fall back to PikeVM.
		revCache := s.revCachePool.Get().(*lazy.DFACache)
		revResult := s.reverseDFA.SearchReverseLimited(revCache, haystack, 0, revEnd, minStart)
		s.revCachePool.Put(revCache)
		if revResult >= 0 {
			// Reverse DFA confirmed: pattern matches haystack[revResult:revEnd]
			return true
		}
		if revResult == lazy.SearchReverseLimitedQuadratic {
			// Quadratic behavior detected - fall back to PikeVM
			_, _, matched := s.pikevms.searchAt(haystack, 0)
			return matched
		}

		// Update anti-quadratic guard: don't re-scan before this position
		minStart = revEnd

		// Try next candidate
		start = pos + 1
		if start >= len(haystack) {
			return false
		}
	}
}
