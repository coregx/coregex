// Package meta implements the meta-engine orchestrator.
//
// findall.go contains FindAll*, Count, and FindSubmatch methods.

package meta

import (
	"sync/atomic"
	"unicode/utf8"

	"github.com/coregx/coregex/nfa"
)

// advanceAfterEmpty returns the next position after an empty match.
// Advances by one UTF-8 rune (not one byte) to respect codepoint boundaries,
// matching Go stdlib regexp behavior. Invalid UTF-8 lead bytes advance by 1.
func advanceAfterEmpty(b []byte, pos int) int {
	if pos < len(b) {
		_, w := utf8.DecodeRune(b[pos:])
		return pos + w
	}
	return pos + 1
}

func ensureSubmatchSlots(dst []int, n int) []int {
	if cap(dst) >= n {
		return dst[:n]
	}
	return make([]int, n)
}

func (e *Engine) submatchPikeVM(state *SearchState) *nfa.PikeVM {
	if e.skipPikeVMSafe {
		return e.skipPikeVM(state)
	}
	return state.pikevm
}

func (e *Engine) submatchBTState(state *SearchState) *nfa.BacktrackerState {
	if state.backtracker == nil {
		state.backtracker = nfa.NewBacktrackerState()
	}
	return state.backtracker
}

func (e *Engine) submatchSkipAhead() nfa.SkipAhead {
	if e.skipPikeVMSafe {
		return e.prefilter
	}
	return nil
}

// FindSubmatchIndexInto finds the first match with capture group positions,
// writing flat offsets [start0, end0, start1, end1, ...] into dst.
//
// Returns a slice of length 2*NumCaptures() on match (reusing dst if capacity
// suffices), or nil if no match is found. Unmatched groups have -1, -1.
func (e *Engine) FindSubmatchIndexInto(haystack []byte, dst []int) []int {
	return e.FindSubmatchAtInto(haystack, 0, dst)
}

// FindSubmatchAtInto finds the first match with capture group positions
// starting from 'at', writing flat offsets into dst.
// Returns nil if no match is found.
func (e *Engine) FindSubmatchAtInto(haystack []byte, at int, dst []int) []int {
	if at < 0 || at > len(haystack) {
		return nil
	}

	// Fast path for certified exact fixed-length literal with no explicit captures:
	// skip SearchState acquisition and PikeVM entirely.
	if !e.longest && e.exactLiteralSubmatch && e.nfa.CaptureCount() <= 1 {
		pos := e.prefilter.Find(haystack, at)
		if pos == -1 {
			return nil
		}
		atomic.AddUint64(&e.stats.PrefilterHits, 1)
		out := ensureSubmatchSlots(dst, 2)
		out[0] = pos
		out[1] = pos + e.prefilter.LiteralLen()
		return out
	}

	state := e.getSearchState()
	defer e.putSearchState(state)

	return e.findSubmatchAtIntoWithState(haystack, at, dst, state)
}

// FindSubmatch returns the first match with capture group information.
// Returns nil if no match is found.
//
// Group 0 is always the entire match. Groups 1+ are explicit capture groups.
// Unmatched optional groups will have nil values.
func (e *Engine) FindSubmatch(haystack []byte) *MatchWithCaptures {
	return e.FindSubmatchAt(haystack, 0)
}

// FindSubmatchAt returns the first match with capture group information,
// starting from position 'at' in the haystack.
// Returns nil if no match is found.
//
// Thread-safe: uses pooled state for both OnePass cache and PikeVM.
func (e *Engine) FindSubmatchAt(haystack []byte, at int) *MatchWithCaptures {
	slots := e.FindSubmatchAtInto(haystack, at, nil)
	if slots == nil {
		return nil
	}
	return NewMatchWithFlatSlots(haystack, slots)
}

// findSubmatchAtIntoWithState writes flat capture slots into dst reusing state.
//
//nolint:cyclop // Strategy-gated fast paths with defensive fallbacks
func (e *Engine) findSubmatchAtIntoWithState(haystack []byte, at int, dst []int, state *SearchState) []int {
	if at < 0 || at > len(haystack) {
		return nil
	}

	totalSlots := e.nfa.CaptureCount() * 2
	if totalSlots < 2 {
		totalSlots = 2
	}

	// Longest (POSIX) semantics require full PikeVM leftmost-longest matching.
	if e.longest {
		if e.isStartAnchored {
			if at > 0 {
				return nil
			}
			atomic.AddUint64(&e.stats.NFASearches, 1)
			return state.pikevm.SearchCapturesInSpanInto(haystack, 0, len(haystack), dst)
		}
		atomic.AddUint64(&e.stats.NFASearches, 1)
		return e.submatchPikeVM(state).SearchCapturesAtInto(haystack, at, dst)
	}

	// Start-anchored patterns (^...) can never match at at > 0.
	if e.isStartAnchored && at > 0 {
		return nil
	}

	// Certified exact fixed-length literal fast path (no anchors, complete prefilter).
	if e.exactLiteralSubmatch {
		pos := e.prefilter.Find(haystack, at)
		if pos == -1 {
			return nil
		}
		atomic.AddUint64(&e.stats.PrefilterHits, 1)
		end := pos + e.prefilter.LiteralLen()
		if e.nfa.CaptureCount() <= 1 {
			out := ensureSubmatchSlots(dst, 2)
			out[0] = pos
			out[1] = end
			return out
		}
		return e.extractCapturesInSpanInto(haystack, at, pos, end, totalSlots, dst, state)
	}

	// Position-0 OnePass DFA fast path for start-anchored patterns
	// (guarded against non-leading assertions, lazy quantifiers, and match-before-transition states).
	if at == 0 && e.onePassAtZeroSafe && state.onepassCache != nil {
		atomic.AddUint64(&e.stats.OnePassSearches, 1)
		slots, definitive := e.onepass.SearchPrefix(haystack, state.onepassCache)
		if slots != nil && len(slots) == totalSlots {
			out := ensureSubmatchSlots(dst, totalSlots)
			copy(out, slots)
			return out
		}
		if definitive {
			return nil
		}
		// Partial greedy branch failed after visiting an earlier match state —
		// fall through to backtracker/PikeVM to recover the earlier match.
	}

	// Start-anchored patterns: search anchored at position 0 only (never scan pos 1..N).
	if e.isStartAnchored {
		if e.captureBT != nil {
			if slots, handled := e.captureBT.SearchCapturesInSpanInto(
				haystack, 0, len(haystack), dst, e.submatchBTState(state),
			); handled {
				atomic.AddUint64(&e.stats.NFASearches, 1)
				return slots
			}
		}
		atomic.AddUint64(&e.stats.NFASearches, 1)
		return state.pikevm.SearchCapturesInSpanInto(haystack, 0, len(haystack), dst)
	}

	// Strategies that go directly to capture BoundedBacktracker (within 256 KiB
	// visited budget, with prefilter skip-ahead when certified safe) and fall
	// back to SlotTable PikeVM for oversized inputs.
	// UseTeddy / UseAhoCorasick are also routed here so truncated (>64B) or
	// partially-covered multi-literal sets cannot return unverified submatch bounds.
	switch e.strategy {
	case UseBoundedBacktracker, UseNFA,
		UseDFA, UseBoth, UseDigitPrefilter,
		UseReverseAnchored, UseTeddy, UseAhoCorasick:
		if e.captureBT != nil {
			if slots, handled := e.captureBT.SearchCapturesAtInto(
				haystack, at, dst, e.submatchBTState(state), e.submatchSkipAhead(),
			); handled {
				atomic.AddUint64(&e.stats.NFASearches, 1)
				return slots
			}
		}
		atomic.AddUint64(&e.stats.NFASearches, 1)
		return e.submatchPikeVM(state).SearchCapturesAtInto(haystack, at, dst)
	}

	// Phase 1: Use strategy to find match boundaries [start, end].
	start, end, found := e.findIndicesAtWithState(haystack, at, state)
	if !found {
		return nil
	}

	// Optimization: if only group 0 is needed (no explicit captures), skip Phase 2.
	if e.nfa.CaptureCount() <= 1 {
		out := ensureSubmatchSlots(dst, 2)
		out[0] = start
		out[1] = end
		return out
	}

	return e.extractCapturesInSpanInto(haystack, at, start, end, totalSlots, dst, state)
}

// extractCapturesInSpanInto extracts capture groups within a Phase-1 [start, end] span.
// Tries guarded OnePass DFA first, then bounded capture backtracker, then
// SlotTable PikeVM bounded to [start, end], with defensive fallback to full search.
func (e *Engine) extractCapturesInSpanInto(
	haystack []byte,
	at, start, end, totalSlots int,
	dst []int,
	state *SearchState,
) []int {
	// Phase 2a: OnePass DFA on exact [start, end] span when certified safe.
	if e.onePassSpanSafe && state.onepassCache != nil && start >= at && start <= end && end <= len(haystack) {
		atomic.AddUint64(&e.stats.OnePassSearches, 1)
		slots := e.onepass.Search(haystack[start:end], state.onepassCache)
		if slots != nil && len(slots) == totalSlots && slots[0] == 0 && slots[1] == end-start {
			out := ensureSubmatchSlots(dst, totalSlots)
			for i, v := range slots {
				if v >= 0 {
					v += start
				}
				out[i] = v
			}
			return out
		}
	}

	// Phase 2b: Bounded capture backtracker on [start, end] span.
	if !e.longest && e.captureBT != nil {
		if out, handled := e.captureBT.SearchCapturesInSpanInto(
			haystack, start, end, dst, e.submatchBTState(state),
		); handled {
			atomic.AddUint64(&e.stats.NFASearches, 1)
			if out != nil {
				return out
			}
			// Defensive fallback: Phase 1 found a match but span extraction disagreed.
			return e.submatchPikeVM(state).SearchCapturesAtInto(haystack, at, dst)
		}
	}

	// Phase 2c: SlotTable PikeVM bounded to [start, end] (zero COW allocations).
	atomic.AddUint64(&e.stats.NFASearches, 1)
	out := state.pikevm.SearchCapturesInSpanInto(haystack, start, end, dst)
	if out == nil {
		// Defensive fallback: Phase 1 found a match but span extraction disagreed.
		return e.submatchPikeVM(state).SearchCapturesAtInto(haystack, at, dst)
	}
	return out
}

// ForEachSubmatch iterates over all successive non-overlapping matches with
// capture group slots, invoking fn with a borrowed flat slot slice for each match.
// If n > 0, yields at most n matches. If n < 0, yields all matches. If n == 0,
// returns immediately without invoking fn.
//
// Acquires SearchState once and reuses a single flat slot scratch buffer across
// the entire iteration. Callers must NOT retain the slots slice after fn returns.
func (e *Engine) ForEachSubmatch(haystack []byte, n int, fn func(slots []int) bool) {
	e.ForEachSubmatchFrom(haystack, 0, -1, n, fn)
}

// ForEachSubmatchFrom is like ForEachSubmatch but resumes iteration from byte
// position startPos with previous non-empty match end lastMatchEnd.
func (e *Engine) ForEachSubmatchFrom(
	haystack []byte,
	startPos, lastMatchEnd, n int,
	fn func(slots []int) bool,
) {
	if n == 0 || startPos > len(haystack) {
		return
	}

	pos := startPos
	count := 0

	var scratchBuf [32]int
	scratch := scratchBuf[:0]

	state := e.getSearchState()
	defer e.putSearchState(state)

	for pos <= len(haystack) {
		slots := e.findSubmatchAtIntoWithState(haystack, pos, scratch, state)
		if slots == nil {
			break
		}
		scratch = slots[:0]

		matchStart := slots[0]
		matchEnd := slots[1]

		// Skip empty matches at the end of previous non-empty match (stdlib behavior).
		//nolint:gocritic // badCond: intentional - checking empty match at lastMatchEnd
		if matchStart == matchEnd && matchStart == lastMatchEnd {
			pos = advanceAfterEmpty(haystack, pos)
			if pos > len(haystack) {
				break
			}
			continue
		}

		count++
		if !fn(slots) {
			break
		}
		if n > 0 && count >= n {
			break
		}

		if matchStart != matchEnd {
			lastMatchEnd = matchEnd
		}

		switch {
		case matchStart == matchEnd:
			pos = advanceAfterEmpty(haystack, matchEnd)
		case matchEnd > pos:
			pos = matchEnd
		default:
			pos = advanceAfterEmpty(haystack, pos)
		}

		if pos > len(haystack) {
			break
		}
	}
}

// FindAllIndicesStreaming returns all non-overlapping match indices using streaming algorithm.
// For CharClassSearcher strategy, this uses single-pass state machine which is significantly
// faster than repeated FindIndicesAt calls (no per-match function call overhead).
//
// Returns slice of [2]int{start, end} pairs. Limit n (0=no limit) restricts match count.
// The results slice is reused if provided (pass nil for fresh allocation).
//
// This method is optimized for patterns like \w+, \d+, [a-z]+ where matches are frequent.
func (e *Engine) FindAllIndicesStreaming(haystack []byte, n int, results [][2]int) [][2]int {
	// Only CharClassSearcher benefits from streaming - others use standard loop
	if e.strategy != UseCharClassSearcher || e.charClassSearcher == nil {
		return e.findAllIndicesLoop(haystack, n, results)
	}

	// Use streaming state machine for CharClassSearcher
	allMatches := e.charClassSearcher.FindAllIndices(haystack, results)

	// Apply limit if specified
	if n > 0 && len(allMatches) > n {
		return allMatches[:n]
	}

	return allMatches
}

// findAllIndicesLoop is the standard loop-based FindAll for non-streaming strategies.
// Optimized: acquires SearchState once for entire loop to avoid sync.Pool overhead per match.
//
//nolint:cyclop // DFA direct path adds necessary branching
func (e *Engine) findAllIndicesLoop(haystack []byte, n int, results [][2]int) [][2]int {
	if results == nil {
		// Smart allocation: anchored patterns have max 1 match, others use capped heuristic.
		// This avoids huge allocations on large inputs (6MB → 62k capacity was causing 170µs overhead).
		var initCap int
		if e.isStartAnchored {
			initCap = 1 // Start-anchored patterns match at most once (position 0 only)
		} else {
			// Estimate ~1 match per 100 bytes, but cap at reasonable size to avoid
			// allocating megabytes for large inputs with few matches.
			initCap = len(haystack)/100 + 1
			if initCap > 256 {
				initCap = 256 // Cap at 256 to limit allocation overhead; append will grow if needed
			}
		}
		results = make([][2]int, 0, initCap)
	} else {
		results = results[:0]
	}

	pos := 0
	lastMatchEnd := -1

	// Fast path: start-anchored patterns (^) match at most once at position 0.
	// Skip pool Get/Put overhead entirely — use non-pooled FindIndices.
	if e.nfa.IsAlwaysAnchored() {
		start, end, found := e.FindIndices(haystack)
		if found {
			results = append(results, [2]int{start, end})
		}
		return results
	}

	// Get state ONCE for entire iteration - eliminates 1.29M sync.Pool ops for FindAll
	state := e.getSearchState()
	defer e.putSearchState(state)

	// DFA fast path: call DFA functions directly, skip meta prefilter layer.
	// SearchFirstAt has integrated prefilter at start state — no duplicate scan.
	// Saves: 1 prefilter call per candidate + function dispatch overhead.
	useDFADirect := (e.strategy == UseDFA || e.strategy == UseBoth) &&
		e.dfa != nil && e.reverseDFA != nil &&
		state.dfaCache != nil && state.revDFACache != nil &&
		!e.longest

	for n <= 0 || len(results) < n {
		var start, end int
		var found bool

		if useDFADirect {
			// 2-pass bidirectional DFA, called directly (no meta prefilter).
			// SearchAt → match end (matches Rust find_fwd), reverse DFA → start.
			matchEnd := e.dfa.SearchAt(state.dfaCache, haystack, pos)
			if matchEnd < 0 {
				break
			}
			if matchEnd == pos {
				start, end, found = pos, pos, true
			} else {
				matchStart := e.reverseDFA.SearchReverse(state.revDFACache, haystack, pos, matchEnd)
				if matchStart < 0 {
					break
				}
				start, end, found = matchStart, matchEnd, true
			}
		} else {
			start, end, found = e.findIndicesAtWithState(haystack, pos, state)
		}
		if !found {
			break
		}

		// Skip empty matches that start exactly where the previous non-empty match ended.
		// This matches Go's stdlib behavior:
		// - "a*" on "ab" returns [[0 1] [2 2]], not [[0 1] [1 1] [2 2]]
		//nolint:gocritic // badCond: intentional - checking empty match (start==end) at lastMatchEnd
		if start == end && start == lastMatchEnd {
			pos = advanceAfterEmpty(haystack, pos)
			if pos > len(haystack) {
				break
			}
			continue
		}

		results = append(results, [2]int{start, end})

		// Track non-empty match ends for the skip rule
		if start != end {
			lastMatchEnd = end
		}

		// Move position past this match
		switch {
		case start == end:
			pos = advanceAfterEmpty(haystack, end)
		case end > pos:
			pos = end
		default:
			pos = advanceAfterEmpty(haystack, pos)
		}

		if pos > len(haystack) {
			break
		}
	}

	return results
}

// Count returns the number of non-overlapping matches in the haystack.
//
// This is optimized for counting without allocating result slices.
// Uses early termination for boolean checks at each step.
// If n > 0, counts at most n matches. If n <= 0, counts all matches.
// Optimized: acquires SearchState once for entire loop to avoid sync.Pool overhead per match.
//
// Example:
//
//	engine, _ := meta.Compile(`\d+`)
//	count := engine.Count([]byte("1 2 3 4 5"), -1)
//	// count == 5
func (e *Engine) Count(haystack []byte, n int) int {
	if n == 0 {
		return 0
	}

	count := 0
	pos := 0
	lastNonEmptyEnd := -1

	// Get state ONCE for entire iteration - eliminates sync.Pool overhead per match
	state := e.getSearchState()
	defer e.putSearchState(state)

	// DFA fast path: call DFA functions directly, skip meta prefilter layer.
	// SearchAt has integrated prefilter at start state — no duplicate scan.
	useDFADirect := (e.strategy == UseDFA || e.strategy == UseBoth) &&
		e.dfa != nil && e.reverseDFA != nil &&
		state.dfaCache != nil && state.revDFACache != nil &&
		!e.longest

	for pos <= len(haystack) {
		var start, end int
		var found bool

		if useDFADirect {
			matchEnd := e.dfa.SearchAt(state.dfaCache, haystack, pos)
			if matchEnd < 0 {
				break
			}
			if matchEnd == pos {
				start, end, found = pos, pos, true
			} else {
				matchStart := e.reverseDFA.SearchReverse(state.revDFACache, haystack, pos, matchEnd)
				if matchStart < 0 {
					break
				}
				start, end, found = matchStart, matchEnd, true
			}
		} else {
			start, end, found = e.findIndicesAtWithState(haystack, pos, state)
		}
		if !found {
			break
		}

		// Skip empty matches at lastNonEmptyEnd (stdlib behavior)
		//nolint:gocritic // badCond: intentional - checking empty match (start==end) at lastNonEmptyEnd
		if start == end && start == lastNonEmptyEnd {
			pos = advanceAfterEmpty(haystack, pos)
			if pos > len(haystack) {
				break
			}
			continue
		}

		count++

		// Track non-empty match ends
		if start != end {
			lastNonEmptyEnd = end
		}

		// Move position past this match
		switch {
		case start == end:
			pos = advanceAfterEmpty(haystack, end)
		case end > pos:
			pos = end
		default:
			pos = advanceAfterEmpty(haystack, pos)
		}

		// Check limit
		if n > 0 && count >= n {
			break
		}
	}

	return count
}

// FindAllSubmatch returns all successive matches with capture group information.
// If n > 0, returns at most n matches. If n < 0, returns all matches. If n == 0, returns nil.
//
// Uses ForEachSubmatch to reuse a single pooled SearchState and flat slot buffer
// across all matches, dispatching each match through certified fast paths
// (exact literal, OnePass, bounded capture backtracker, or SlotTable PikeVM).
//
// Example:
//
//	engine, _ := meta.Compile(`(\w+)@(\w+)\.(\w+)`)
//	matches := engine.FindAllSubmatch([]byte("a@b.c x@y.z"), -1)
//	// len(matches) == 2
func (e *Engine) FindAllSubmatch(haystack []byte, n int) []*MatchWithCaptures {
	if n == 0 {
		return nil
	}

	var matches []*MatchWithCaptures
	e.ForEachSubmatch(haystack, n, func(slots []int) bool {
		owned := make([]int, len(slots))
		copy(owned, slots)
		matches = append(matches, NewMatchWithFlatSlots(haystack, owned))
		return true
	})

	return matches
}
