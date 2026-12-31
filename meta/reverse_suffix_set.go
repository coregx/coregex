package meta

// DO NOT REGRESS: ReverseSuffixSet is 27% faster than Rust regex on multi-suffix patterns.
// This optimization is UNIQUE TO COREGEX - Rust regex falls back to Core strategy.
// Uses Teddy multi-pattern prefilter + reverse DFA for patterns like .*\.(txt|log|md).
// See docs/OPTIMIZATIONS.md for algorithm details and benchmark data.

import (
	"bytes"
	"errors"
	"sync"

	"github.com/coregx/coregex/dfa/lazy"
	"github.com/coregx/coregex/literal"
	"github.com/coregx/coregex/nfa"
	"github.com/coregx/coregex/prefilter"
)

// ErrNoSuffixSet indicates that no suffix set prefilter could be built.
var ErrNoSuffixSet = errors.New("no suffix set prefilter available")

// ReverseSuffixSetSearcher performs Teddy multi-suffix prefilter + reverse DFA search.
//
// This strategy handles patterns like `.*\.(txt|log|md)` where:
//   - The suffix is an alternation with no common suffix (LCS is empty)
//   - Multiple suffix literals are available (2-8 literals, each >= 3 bytes)
//   - Teddy can efficiently search for any of the suffixes
//
// This optimization is NOT present in rust-regex (they fall back to Core strategy).
//
// Algorithm:
//  1. Build Teddy prefilter from all suffix literals
//  2. Search algorithm:
//     a. Teddy finds any suffix literal in haystack
//     b. Use reverse DFA to verify prefix pattern
//     c. For `.*` prefix patterns, match starts at position 0 (skip reverse scan)
//     d. Return match
//
// Performance:
//   - Without this optimization: O(n*m) using UseBoth strategy
//   - With Teddy suffix prefilter: O(n + k*m) where k = suffix candidates
//   - Speedup: 5-10x for patterns like `.*\.(txt|log|md)`
type ReverseSuffixSetSearcher struct {
	forwardNFA     *nfa.NFA
	reverseNFA     *nfa.NFA
	reverseDFA     *lazy.DFA
	forwardDFA     *lazy.DFA
	prefilter      prefilter.Prefilter
	pikevms        *pikeVMPool  // NFA fallback; a search takes its own PikeVM from the pool
	suffixLiterals *literal.Seq // All suffix literals
	matchStartZero bool         // True if pattern starts with .* (match always starts at 0)
	revCachePool   sync.Pool
	fwdCachePool   sync.Pool
}

// NewReverseSuffixSetSearcher creates a reverse suffix set searcher.
//
// Requirements:
//   - Pattern must have 2-8 suffix literals
//   - Each suffix literal must be >= 2 bytes (allows extensions like ".md")
//   - Pattern must NOT be start-anchored (^)
//
// Returns nil if the optimization cannot be applied.
func NewReverseSuffixSetSearcher(
	forwardNFA *nfa.NFA,
	suffixLiterals *literal.Seq,
	config lazy.Config,
	matchStartZero bool,
) (*ReverseSuffixSetSearcher, error) {
	if suffixLiterals == nil || suffixLiterals.IsEmpty() {
		return nil, ErrNoSuffixSet
	}

	litCount := suffixLiterals.Len()
	if litCount < 2 || litCount > 32 {
		return nil, ErrNoSuffixSet
	}

	// Verify all literals are long enough (2 bytes minimum for extensions like ".md")
	for i := 0; i < litCount; i++ {
		if len(suffixLiterals.Get(i).Bytes) < 2 {
			return nil, ErrNoSuffixSet
		}
	}

	// Build Teddy prefilter from suffix literals
	builder := prefilter.NewBuilder(nil, suffixLiterals)
	pre := builder.Build()
	if pre == nil {
		return nil, ErrNoSuffixSet
	}

	// Build reverse NFA
	reverseNFA := nfa.Reverse(forwardNFA)

	// Build reverse DFA. Disable BreakAtMatch for reverse DFA.
	revConfig := config
	revConfig.BreakAtMatch = false
	reverseDFA, err := lazy.CompileWithConfig(reverseNFA, revConfig)
	if err != nil {
		return nil, err
	}

	// Build forward DFA
	forwardDFA, err := lazy.CompileWithConfig(forwardNFA, config)
	if err != nil {
		return nil, err
	}

	// matchStartZero is true only when pattern has .* prefix (e.g., `.*\.(txt|log|md)`).
	// Only OpStar(AnyChar) guarantees match starts at 0/at — skip reverse DFA.
	s := &ReverseSuffixSetSearcher{
		forwardNFA:     forwardNFA,
		reverseNFA:     reverseNFA,
		reverseDFA:     reverseDFA,
		forwardDFA:     forwardDFA,
		prefilter:      pre,
		pikevms:        newPikeVMPool(forwardNFA),
		suffixLiterals: suffixLiterals,
		matchStartZero: matchStartZero,
	}
	s.revCachePool = sync.Pool{
		New: func() any { return s.reverseDFA.NewCache() },
	}
	s.fwdCachePool = sync.Pool{
		New: func() any { return s.forwardDFA.NewCache() },
	}
	return s, nil
}

// forwardEnd returns the leftmost-first match that starts at start. The reverse
// DFA only finds where the match starts; the end can extend past the suffix
// candidate (e.g. `(?s).*\.(txt|log)` ends at the LAST suffix), so it comes
// from a forward search, as in ReverseSuffixSearcher.
func (s *ReverseSuffixSetSearcher) forwardEnd(haystack []byte, start int) (int, int, bool) {
	fwdCache := s.fwdCachePool.Get().(*lazy.DFACache)
	end := s.forwardDFA.SearchAt(fwdCache, haystack, start)
	s.fwdCachePool.Put(fwdCache)
	if end >= 0 {
		return start, end, true
	}
	return s.pikevms.searchAt(haystack, start)
}

// Find returns the leftmost-first match, the same as FindAt(haystack, 0).
//
// It must not pick the rightmost suffix candidate: for `\w+\.(txt|log)` on
// "a.txt b.log" the match is [0 5], not [6 11] (#191).
func (s *ReverseSuffixSetSearcher) Find(haystack []byte) *Match {
	return s.FindAt(haystack, 0)
}

// FindAt searches for a match starting from position 'at'.
// Includes anti-quadratic guard to prevent O(n^2) behavior with many suffix false positives.
func (s *ReverseSuffixSetSearcher) FindAt(haystack []byte, at int) *Match {
	if at >= len(haystack) {
		return nil
	}

	// Acquire cache once for the entire candidate loop
	revCache := s.revCachePool.Get().(*lazy.DFACache)
	defer s.revCachePool.Put(revCache)

	searchStart := at
	minStart := at // Anti-quadratic guard
	var lenBuf [32]int
	for {
		// Find next suffix candidate starting from searchStart
		pos := s.prefilter.Find(haystack, searchStart)
		if pos == -1 {
			return nil
		}

		// Collect all distinct matching suffix lengths at pos (longest first),
		// so overlapping alternatives like (x+foo|foobar) try every candidate.
		matchLens := s.matchingSuffixLens(haystack, pos, lenBuf[:0])
		if len(matchLens) == 0 {
			searchStart = pos + 1
			if searchStart >= len(haystack) {
				return nil
			}
			continue
		}

		// For unanchored patterns, .* cannot cross \n boundaries.
		// Match starts at the beginning of the line containing the suffix.
		// For greedy semantics, find the LAST suffix on this line.
		if s.matchStartZero {
			suffixEnd := min(pos+matchLens[0], len(haystack))
			matchStart := lineStartBefore(haystack, at, pos)
			// Find line end
			lineEndRel := bytes.IndexByte(haystack[pos:], '\n')
			var lineEnd int
			if lineEndRel == -1 {
				lineEnd = len(haystack)
			} else {
				lineEnd = pos + lineEndRel
			}
			// Scan line for the last valid suffix candidate
			lastSuffixEnd := suffixEnd
			scan := pos + 1
			for scan < lineEnd {
				nextPos := s.prefilter.Find(haystack, scan)
				if nextPos == -1 || nextPos >= lineEnd {
					break
				}
				nextLens := s.matchingSuffixLens(haystack, nextPos, lenBuf[:0])
				if len(nextLens) > 0 {
					if nextEnd := nextPos + nextLens[0]; nextEnd <= lineEnd {
						lastSuffixEnd = nextEnd
					}
				}
				scan = nextPos + 1
			}
			return NewMatch(matchStart, lastSuffixEnd, haystack)
		}

		// Try reverse verification for each matching suffix length at pos.
		maxSuffixEnd := minStart
		for _, suffixLen := range matchLens {
			suffixEnd := min(pos+suffixLen, len(haystack))
			matchStart := s.reverseDFA.SearchReverseLimited(revCache, haystack, at, suffixEnd, minStart)
			if matchStart >= 0 {
				start, end, found := s.forwardEnd(haystack, matchStart)
				if found {
					return NewMatch(start, end, haystack)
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
			if suffixEnd > maxSuffixEnd {
				maxSuffixEnd = suffixEnd
			}
		}

		// Update anti-quadratic guard after checking all lengths at pos
		minStart = maxSuffixEnd

		searchStart = pos + 1
		if searchStart >= len(haystack) {
			return nil
		}
	}
}

// FindIndicesAt returns match indices - zero allocation version.
// Includes anti-quadratic guard to prevent O(n^2) behavior with many suffix false positives.
func (s *ReverseSuffixSetSearcher) FindIndicesAt(haystack []byte, at int) (start, end int, found bool) {
	revCache := s.revCachePool.Get().(*lazy.DFACache)
	defer s.revCachePool.Put(revCache)
	return s.findIndicesAtImpl(haystack, at, revCache)
}

// FindIndicesAtWithCaches is like FindIndicesAt but uses an externally provided cache
// instead of pool.Get/Put. This eliminates per-call pool overhead in FindAll loops
// where the caller already holds a cache for the entire iteration.
func (s *ReverseSuffixSetSearcher) FindIndicesAtWithCaches(haystack []byte, at int, revCache *lazy.DFACache) (start, end int, found bool) {
	if revCache == nil {
		return s.FindIndicesAt(haystack, at)
	}
	return s.findIndicesAtImpl(haystack, at, revCache)
}

// findIndicesAtImpl is the shared implementation for FindIndicesAt and FindIndicesAtWithCaches.
func (s *ReverseSuffixSetSearcher) findIndicesAtImpl(haystack []byte, at int, revCache *lazy.DFACache) (start, end int, found bool) {
	if at >= len(haystack) {
		return -1, -1, false
	}

	searchStart := at
	minStart := at // Anti-quadratic guard
	var lenBuf [32]int
	for {
		// Find next suffix candidate starting from searchStart
		pos := s.prefilter.Find(haystack, searchStart)
		if pos == -1 {
			return -1, -1, false
		}

		matchLens := s.matchingSuffixLens(haystack, pos, lenBuf[:0])
		if len(matchLens) == 0 {
			searchStart = pos + 1
			if searchStart >= len(haystack) {
				return -1, -1, false
			}
			continue
		}

		// For unanchored patterns, .* cannot cross \n boundaries.
		// Match starts at the beginning of the line containing the suffix.
		// For greedy semantics, find the LAST suffix on this line.
		if s.matchStartZero {
			suffixEnd := min(pos+matchLens[0], len(haystack))
			matchStart := lineStartBefore(haystack, at, pos)
			lineEndRel := bytes.IndexByte(haystack[pos:], '\n')
			var lineEnd int
			if lineEndRel == -1 {
				lineEnd = len(haystack)
			} else {
				lineEnd = pos + lineEndRel
			}
			lastSuffixEnd := suffixEnd
			scan := pos + 1
			for scan < lineEnd {
				nextPos := s.prefilter.Find(haystack, scan)
				if nextPos == -1 || nextPos >= lineEnd {
					break
				}
				nextLens := s.matchingSuffixLens(haystack, nextPos, lenBuf[:0])
				if len(nextLens) > 0 {
					if nextEnd := nextPos + nextLens[0]; nextEnd <= lineEnd {
						lastSuffixEnd = nextEnd
					}
				}
				scan = nextPos + 1
			}
			return matchStart, lastSuffixEnd, true
		}

		maxSuffixEnd := minStart
		for _, suffixLen := range matchLens {
			suffixEnd := min(pos+suffixLen, len(haystack))
			matchStart := s.reverseDFA.SearchReverseLimited(revCache, haystack, at, suffixEnd, minStart)
			if matchStart >= 0 {
				return s.forwardEnd(haystack, matchStart)
			}
			if matchStart == lazy.SearchReverseLimitedQuadratic {
				// Quadratic behavior detected - fall back to PikeVM
				return s.pikevms.searchAt(haystack, at)
			}
			if suffixEnd > maxSuffixEnd {
				maxSuffixEnd = suffixEnd
			}
		}

		// Update anti-quadratic guard
		minStart = maxSuffixEnd

		searchStart = pos + 1
		if searchStart >= len(haystack) {
			return -1, -1, false
		}
	}
}

// IsMatch checks if the pattern matches using suffix set prefilter.
// Includes anti-quadratic guard to prevent O(n^2) behavior with many suffix false positives.
func (s *ReverseSuffixSetSearcher) IsMatch(haystack []byte) bool {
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

	// Acquire cache once for the entire candidate loop
	revCache := s.revCachePool.Get().(*lazy.DFACache)
	defer s.revCachePool.Put(revCache)

	start := 0
	minStart := 0 // Anti-quadratic guard for reverse scans
	var lenBuf [32]int
	for {
		pos := s.prefilter.Find(haystack, start)
		if pos == -1 {
			return false
		}

		matchLens := s.matchingSuffixLens(haystack, pos, lenBuf[:0])
		if len(matchLens) == 0 {
			start = pos + 1
			if start >= len(haystack) {
				return false
			}
			continue
		}

		maxRevEnd := minStart
		for _, suffixLen := range matchLens {
			revEnd := min(pos+suffixLen, len(haystack))
			revResult := s.reverseDFA.SearchReverseLimited(revCache, haystack, 0, revEnd, minStart)
			if revResult >= 0 {
				return true
			}
			if revResult == lazy.SearchReverseLimitedQuadratic {
				_, _, matched := s.pikevms.searchAt(haystack, 0)
				return matched
			}
			if revEnd > maxRevEnd {
				maxRevEnd = revEnd
			}
		}

		// Update anti-quadratic guard
		minStart = maxRevEnd

		start = pos + 1
		if start >= len(haystack) {
			return false
		}
	}
}

// matchingSuffixLens appends all distinct lengths of suffix literals matching
// haystack[pos:] into dst, preserving pattern (alternation) order.
func (s *ReverseSuffixSetSearcher) matchingSuffixLens(haystack []byte, pos int, dst []int) []int {
	tail := haystack[pos:]
	for i := 0; i < s.suffixLiterals.Len(); i++ {
		litBytes := s.suffixLiterals.Get(i).Bytes
		litLen := len(litBytes)
		if litLen == 0 || !bytes.HasPrefix(tail, litBytes) {
			continue
		}
		dup := false
		for _, existing := range dst {
			if existing == litLen {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		dst = append(dst, litLen)
	}
	return dst
}
