// Package lazy implements a Lazy DFA (Deterministic Finite Automaton) engine
// for regex matching.
//
// The Lazy DFA constructs DFA states on-demand during matching, rather than
// building the complete DFA upfront. This provides:
//   - Fast matching: O(n) time complexity (linear in input length)
//   - Bounded memory: States are cached with a configurable limit
//   - Cache reuse: A full cache can be cleared for subsequent searches
//   - Graceful degradation: PikeVM retries the original search on DFA failure
//
// The lazy approach is ideal for:
//   - Patterns with many potential states (avoids exponential blowup)
//   - Real-world regex where most states are never visited
//   - Memory-constrained environments
//
// Example usage:
//
//	// Compile pattern to DFA
//	dfa, err := lazy.CompilePattern("(foo|bar)\\d+")
//	if err != nil {
//	    return err
//	}
//
//	// Search for match
//	input := []byte("test foo123 end")
//	pos := dfa.Find(input)
//	if pos != -1 {
//	    fmt.Printf("Match found at position %d\n", pos)
//	}
//
//	// Check if matches (boolean)
//	if dfa.IsMatch(input) {
//	    fmt.Println("Input matches pattern")
//	}
package lazy

import (
	"github.com/coregx/coregex/nfa"
	"github.com/coregx/coregex/prefilter"
	"github.com/coregx/coregex/simd"
)

// DFA is a Lazy DFA engine that performs on-demand determinization.
//
// After compilation, DFA is fully immutable and safe to share across goroutines.
// All mutable state (cached DFA states, start table, transition cache) lives in
// DFACache, which is created per-goroutine via DFA.NewCache().
//
// The DFA maintains:
//   - An NFA (the source automaton) — immutable
//   - A configuration — immutable
//   - An optional prefilter for fast candidate finding — immutable
//   - ByteClasses for alphabet reduction — immutable
//
// Thread safety: The DFA struct is immutable after compilation and safe
// to share across goroutines. Each goroutine must use its own DFACache.
//
// This separation is inspired by the Rust regex crate's approach where
// the regex configuration is immutable and per-thread cache is mutable.
type DFA struct {
	nfa       *nfa.NFA
	config    Config
	prefilter prefilter.Prefilter

	// byteClasses maps bytes to equivalence classes for alphabet reduction.
	// Bytes in the same class have identical transitions in all DFA states.
	// This enables memory optimization from 256 to ~8-16 transitions per state.
	byteClasses *nfa.ByteClasses

	// unanchoredStart caches the unanchored start state ID
	unanchoredStart nfa.StateID

	// hasWordBoundary is true if the pattern contains \b or \B assertions.
	// When true, determinize resolves them with the next input byte.
	hasWordBoundary bool

	// hasEndLine is true if the NFA contains EndLine ($) look assertions.
	// When true, determinize performs look-ahead re-computation on '\n' bytes.
	// When false (most patterns), this check is skipped entirely.
	hasEndLine bool

	// isAlwaysAnchored is true if the pattern is inherently anchored (has ^ prefix).
	// When true, we only need to try matching from position 0.
	isAlwaysAnchored bool

	// hasInvalidUTF8Look is true if the NFA contains LookInvalidUTF8 assertions.
	// When true, determinize sets QuitState for all bytes >= 0x80 (temporary 3c).
	// Phase 3 replaces this with a UTF-8 validator product.
	hasInvalidUTF8Look bool

	// startByteMap is the immutable byte-to-StartKind mapping used to initialize
	// DFACache.startTable. Computed once during compilation.
	startByteMap [256]StartKind
}

// NewCache creates a new DFACache for use with this DFA.
//
// Each goroutine must have its own DFACache. The cache can be reused
// across searches via Reset(), or pooled via sync.Pool in the meta layer.
//
// The cache is initialized with:
//   - A state map (grows on demand up to CacheCapacityBytes)
//   - A stateList for O(1) state-by-ID lookup
//   - A StartTable with the DFA's immutable byteMap
func (d *DFA) NewCache() *DFACache {
	// Start small — grow on demand during search. Most WAF patterns never
	// exercise more than a handful of DFA states. Reducing from 64 to 16
	// saves ~48 map entries + 48*stride flatTrans slots per cache.
	// Issue #158: with ~900 OWASP CRS patterns, this alone saves ~3 MB.
	const initCap = 16
	stride := d.AlphabetLen()
	return &DFACache{
		states:        make(map[StateKey]*State, initCap),
		stateList:     make([]*State, 0, initCap),
		flatTrans:     make([]StateID, 0, initCap*stride),
		stride:        stride,
		startTable:    newStartTableFromByteMap(&d.startByteMap),
		capacityBytes: d.config.effectiveCapacityBytes(),
		nextID:        StateID(stride), // premultiplied: next state starts at offset=stride
	}
}

// Find returns the index of the first match in the haystack, or -1 if no match.
//
// The search algorithm:
//  1. If prefilter available: use it to find candidate positions
//  2. For each candidate (or entire input if no prefilter):
//     a. Start from DFA start state
//     b. For each input byte, determinize on-demand if needed
//     c. If match state reached: return position
//     d. If cache full: fall back to NFA
//
// Time complexity:
//   - Best case: O(n) with prefilter hit
//   - Typical case: O(n) DFA search
//   - Worst case: O(m*n) NFA fallback (m = pattern size)
//
// Example:
//
//	dfa, _ := lazy.CompilePattern("hello")
//	pos := dfa.Find([]byte("say hello world"))
//	// pos == 4
func (d *DFA) Find(cache *DFACache, haystack []byte) int {
	return d.FindAt(cache, haystack, 0)
}

// FindAt finds a match starting from position 'at' in the haystack.
// Returns the end position of the first match, or -1 if no match.
//
// This method is used by FindAll* operations to correctly handle anchors like ^.
// Unlike Find, it takes the FULL haystack and a starting position, so assertions
// like ^ correctly check against the original input start, not a sliced position.
func (d *DFA) FindAt(cache *DFACache, haystack []byte, at int) int {
	if at > len(haystack) {
		return -1
	}

	// If prefilter available, use it to find candidates
	if d.prefilter != nil && at < len(haystack) {
		return d.findWithPrefilterAt(cache, haystack, at)
	}

	// No prefilter: use DFA search from position 'at'
	// The NFA now has proper unanchored start state with implicit (?s:.)*? prefix,
	// so DFA search is O(n) for both anchored and unanchored patterns
	return d.searchForward(cache, haystack, at, at, false)
}

// SearchAt returns the end of the leftmost-first match from at, or -1.
// It starts the DFA directly, skipping FindAt's initial prefilter scan.
func (d *DFA) SearchAt(cache *DFACache, haystack []byte, at int) int {
	return d.searchForward(cache, haystack, at, at, false)
}

// SearchAtAnchored performs ANCHORED DFA search from position 'at'.
// Returns the end position of the match, or -1 if no match.
//
// Unlike SearchAt (unanchored), this uses the anchored start state which
// requires the match to begin exactly at position 'at' (no implicit (?s:.)*? prefix).
// This is used by ReverseSuffix after finding match start via reverse DFA.
func (d *DFA) SearchAtAnchored(cache *DFACache, haystack []byte, at int) int {
	return d.searchAnchored(cache, haystack, at, false)
}

// searchAnchored verifies exactly one candidate, even on cache exhaustion.
// Like the unanchored search, only boolean queries can stop at the first tag.
func (d *DFA) searchAnchored(cache *DFACache, haystack []byte, at int, earliest bool) int {
	if at > len(haystack) {
		return -1
	}
	start := d.getStartState(cache, haystack, at, true)
	if start == nil {
		return d.nfaFallbackAnchored(cache, haystack, at)
	}

	lastMatch := -1
	sid := start.id
	ft := cache.flatTrans
	for pos := at; pos < len(haystack); pos++ {
		b := haystack[pos]
		next := ft[sid.Offset()+int(d.byteToClass(b))]
		if next == InvalidState {
			next = d.buildTransition(cache, sid, b)
			ft = cache.flatTrans
		}
		switch next {
		case QuitState:
			return d.nfaFallbackAnchored(cache, haystack, at)
		case DeadState:
			return lastMatch
		}
		sid = next
		// A delayed match ends just before the byte that resolved it.
		if sid.IsMatchTag() {
			if earliest {
				return pos
			}
			lastMatch = pos
		}
	}
	if d.needsEOIFallback(cache, sid) {
		return d.nfaFallbackAnchored(cache, haystack, at)
	}
	if d.checkEOIMatch(cache.getState(sid)) {
		return len(haystack)
	}
	return lastMatch
}

// SearchFirstAt returns the earliest accepting end without extending a
// greedy match. Use SearchAt for the full leftmost-first match.
func (d *DFA) SearchFirstAt(cache *DFACache, haystack []byte, at int) int {
	return d.searchForward(cache, haystack, at, at, true)
}

// IsMatch returns true if the pattern matches anywhere in the haystack.
//
// This is optimized for early termination: returns true as soon as any
// match state is reached, without continuing to find leftmost-longest.
// This provides 2-10x speedup compared to Find() for boolean queries.
//
// Example:
//
//	if dfa.IsMatch([]byte("test foo123 end")) {
//	    fmt.Println("Pattern matches!")
//	}
func (d *DFA) IsMatch(cache *DFACache, haystack []byte) bool {
	return d.searchForward(cache, haystack, 0, 0, true) >= 0
}

// IsMatchAt reports whether there is a match starting at or after at.
func (d *DFA) IsMatchAt(cache *DFACache, haystack []byte, at int) bool {
	return d.searchForward(cache, haystack, at, at, true) >= 0
}

// searchEarliestMatchAnchored checks for a match starting exactly at startPos.
func (d *DFA) searchEarliestMatchAnchored(cache *DFACache, haystack []byte, startPos int) bool {
	return d.searchAnchored(cache, haystack, startPos, true) >= 0
}

// findWithPrefilterAt can skip to the first candidate, but fallbacks must
// still search the original window, including its look-behind context.
func (d *DFA) findWithPrefilterAt(cache *DFACache, haystack []byte, startAt int) int {
	candidate := d.prefilter.Find(haystack, startAt)
	if candidate == -1 || d.prefilter.IsComplete() {
		return candidate
	}
	return d.searchForward(cache, haystack, startAt, candidate, false)
}

// searchForward is the unanchored loop shared by Find, SearchAt and the
// early-exit searches. Only determinize resolves assertions. A tagged
// transition reports a match at pos, before the byte that resolved it.
func (d *DFA) searchForward(cache *DFACache, haystack []byte, startAt, pos int, earliest bool) int {
	if pos > len(haystack) || (d.isAlwaysAnchored && pos > 0) {
		return -1
	}
	start := d.getStartStateForUnanchored(cache, haystack, pos)
	if start == nil {
		return d.nfaFallback(cache, haystack, startAt)
	}

	sid := start.id
	ft := cache.flatTrans
	lastMatch := -1
	first := pos
	hasPre := d.prefilter != nil

	for pos < len(haystack) {
		// Only a true restart can skip input. Once a match is pending,
		// higher-priority threads must be allowed to extend it.
		if hasPre && sid.IsStartTag() && lastMatch < 0 && pos > first {
			pos, sid = d.nextCandidate(cache, haystack, pos, sid)
			if pos < 0 {
				return -1
			}
			if sid == InvalidState {
				return d.nfaFallback(cache, haystack, startAt)
			}
			ft = cache.flatTrans
		}

		if len(haystack)-pos >= 4 && !sid.IsMatchTag() {
			pos, sid = d.advanceCached(ft, haystack, pos, sid)
			if pos == len(haystack) {
				break
			}
		}

		if !sid.IsTagged() && !d.hasWordBoundary {
			pos = d.accelerateState(cache, sid, haystack, pos)
			if pos < 0 {
				break
			}
		}

		b := haystack[pos]
		next := ft[sid.Offset()+int(d.byteToClass(b))]
		if next == InvalidState {
			next = d.buildTransition(cache, sid, b)
			ft = cache.flatTrans
		}
		switch next {
		case QuitState:
			return d.nfaFallback(cache, haystack, startAt)
		case DeadState:
			return lastMatch
		}
		if next.IsMatchTag() {
			if earliest {
				return pos
			}
			lastMatch = pos
		}
		sid, pos = next, pos+1
	}

	if d.needsEOIFallback(cache, sid) {
		return d.nfaFallback(cache, haystack, startAt)
	}
	if d.checkEOIMatch(cache.getState(sid)) {
		return len(haystack)
	}
	return lastMatch
}

// nextCandidate refreshes the look-behind context only when skipping bytes.
func (d *DFA) nextCandidate(cache *DFACache, haystack []byte, pos int, sid StateID) (int, StateID) {
	candidate := d.prefilter.Find(haystack, pos)
	if candidate <= pos {
		return candidate, sid
	}
	start := d.getStartStateForUnanchored(cache, haystack, candidate)
	if start == nil {
		return candidate, InvalidState
	}
	return candidate, start.id
}

// advanceCached batches four ordinary transitions until a tagged one needs
// attention. Every registered state has a full row, including after a reset.
func (d *DFA) advanceCached(ft []StateID, haystack []byte, pos int, sid StateID) (int, StateID) {
	for len(haystack)-pos >= 4 {
		n1 := ft[sid.Offset()+int(d.byteToClass(haystack[pos]))]
		if n1.IsTagged() {
			return pos, sid
		}
		n2 := ft[n1.Offset()+int(d.byteToClass(haystack[pos+1]))]
		if n2.IsTagged() {
			return pos + 1, n1
		}
		n3 := ft[n2.Offset()+int(d.byteToClass(haystack[pos+2]))]
		if n3.IsTagged() {
			return pos + 2, n2
		}
		n4 := ft[n3.Offset()+int(d.byteToClass(haystack[pos+3]))]
		if n4.IsTagged() {
			return pos + 3, n3
		}
		sid, pos = n4, pos+4
	}
	return pos, sid
}

func (d *DFA) accelerateState(cache *DFACache, sid StateID, haystack []byte, pos int) int {
	current := cache.getState(sid)
	if current == nil {
		return pos
	}
	d.tryDetectAccelerationWithCache(current, cache)
	if exits := current.AccelExitBytes(); len(exits) > 0 {
		return d.accelerate(haystack, pos, exits)
	}
	return pos
}

// buildTransition represents a cache miss with the same tags as a hit.
// Errors, including cache clears, must leave the DFA for this search.
func (d *DFA) buildTransition(cache *DFACache, sid StateID, b byte) StateID {
	current := cache.getState(sid)
	if current == nil {
		return QuitState
	}
	next, err := d.determinize(cache, current, b)
	if err != nil {
		return QuitState
	}
	if next == nil {
		return DeadState
	}
	return next.id
}

// determinize creates a new DFA state for the given state + input byte.
// This is the on-demand state construction that makes the DFA "lazy".
//
// Algorithm:
//  1. Take current DFA state's NFA state set
//  2. Compute move(state set, byte) → new NFA state set
//  3. Check if this state is already cached (by hash key)
//  4. If not cached: create new DFA state and cache it
//  5. Add transition to current state
//
// Returns (nil, nil) if no transition is possible (dead state).
// On any error, including a cache clear, callers must fall back from the
// original search offset. A fresh start at the current byte loses the prefix.
func (d *DFA) determinize(cache *DFACache, current *State, b byte) (*State, error) {
	// UTF-8 validator product: track validator state for every byte when
	// the NFA has LookInvalidUTF8. The validator must see ALL bytes —
	// including ASCII — because an ASCII byte after a lead byte (VS1-VS8)
	// means the multi-byte sequence is truncated → quit to PikeVM.
	var nextValidatorState uint8
	if d.hasInvalidUTF8Look {
		vs := current.ValidatorState()
		nextVS, quit := ValidatorTransition(vs, b)
		if quit {
			classIdx := d.byteToClass(b)
			cache.SetFlatTransition(current.id, int(classIdx), QuitState)
			return nil, &DFAError{Kind: NFAFallback, Message: "quit: invalid UTF-8 byte"}
		}
		nextValidatorState = nextVS
	}

	// Need builder for move operations.
	// Use NewBuilderWithWordBoundary to pass pre-computed flag and avoid O(states) scan.
	builder := NewBuilderWithWordBoundary(d.nfa, d.config, d.hasWordBoundary)

	// Convert input byte to equivalence class index for transition storage
	// The actual byte value is still used for NFA move operations
	classIdx := d.byteToClass(b)

	// Resolve all assertions at the source position before deciding which
	// threads can step. A boundary match uses the same one-byte delay and
	// priority as an unconditional match. Cache hits need no extra checks.
	look := current.lookBehind
	if d.hasWordBoundary {
		look |= wordLook(current.IsFromWord() != isWordByte(b))
	}
	if d.hasEndLine && b == '\n' {
		look |= LookEndLine
	}
	states := current.NFAStates()
	if look != LookNone {
		states = builder.epsilonClosure(states, look)
	}
	nextNFAStates, isMatch := builder.moveResolved(states, b, d.config.BreakAtMatch)

	// No transitions on this byte → dead state (or dead-end match state)
	if len(nextNFAStates) == 0 && !isMatch {
		// Normal dead state — no match in source either
		cache.SetFlatTransition(current.id, int(classIdx), DeadState)
		return nil, nil //nolint:nilnil // dead state is valid, not an error
	}
	// When len(nextNFAStates) == 0 && isMatch: source has NFA match but target
	// is dead. Create a dead-end match state so the search loop can observe
	// the delayed match before seeing dead transitions. Fall through below.

	// Check if we've exceeded determinization limit
	if len(nextNFAStates) > d.config.DeterminizationLimit {
		// Too many NFA states: fall back to avoid exponential blowup
		return nil, &DFAError{
			Kind:    StateLimitExceeded,
			Message: "determinization limit exceeded",
		}
	}

	// The next state's isFromWord is determined by the CURRENT byte
	// This is the Rust regex-automata approach: the state we're transitioning TO
	// needs to know what byte got us there (for the next transition's word boundary check)
	nextIsFromWord := isWordByte(b)

	var lookBehind LookSet
	if d.hasWordBoundary && b == '\n' {
		lookBehind = LookStartLine
	}
	key := orderedStateKey(nextNFAStates, nextIsFromWord, isMatch, nextValidatorState, lookBehind)

	// Check if state already exists in cache
	if existing, ok := cache.Get(key); ok {
		// Cache hit: reuse existing state
		// Use classIdx for transition storage (compressed alphabet)
		cache.SetFlatTransition(current.id, int(classIdx), existing.ID())
		return existing, nil
	}

	// The move already produced a private copy in priority order.
	newState := &State{
		id:             InvalidState,
		nfaStates:      nextNFAStates,
		isMatch:        isMatch,
		isFromWord:     nextIsFromWord,
		validatorState: nextValidatorState,
		lookBehind:     lookBehind,
	}

	// Insert into cache
	_, err := cache.Insert(key, newState)
	if err != nil {
		// Prepare a fresh cache for subsequent searches. The current one
		// must fall back because its transition rows are no longer valid.
		if clearErr := d.tryClearCache(cache); clearErr != nil {
			// Max clears exceeded - fall back to NFA
			return nil, clearErr
		}
		return nil, errCacheCleared
	}

	// Register state in ID lookup map
	cache.registerState(newState)

	// Add transition from current state to new state
	// Use classIdx for transition storage (compressed alphabet)
	cache.SetFlatTransition(current.id, int(classIdx), newState.ID())

	return newState, nil
}

// containsNFAMatch checks if any of the given NFA state IDs is a match state.
// Used for EOI match detection with 1-byte match delay: at end of input,
// we check the current DFA state's NFA states directly rather than following
// an EOI transition.
func containsNFAMatch(n *nfa.NFA, states []nfa.StateID) bool {
	for _, sid := range states {
		if n.IsMatch(sid) {
			return true
		}
	}
	return false
}

// tryClearCache attempts to clear the DFA cache and rebuild the start state.
// Returns nil when the cache is ready for the next search.
// Returns ErrCacheFull if the maximum number of cache clears has been exceeded.
//
// After a successful clear:
//   - All previously returned *State pointers are stale
//   - The start state is rebuilt and registered
//   - The StartTable is reset
//   - The states slice is reset (keeping allocated capacity)
//
// This is inspired by Rust regex-automata's try_clear_cache (hybrid/dfa.rs).
func (d *DFA) tryClearCache(cache *DFACache) error {
	// Check if we've exceeded the maximum number of cache clears
	if cache.ClearCount() >= d.config.MaxCacheClears {
		return ErrCacheFull
	}

	// Clear the cache, keeping allocated memory for reuse.
	// ClearKeepMemory also resets stateList and startTable.
	cache.ClearKeepMemory()

	// Rebuild the default start state for subsequent searches.
	builder := NewBuilderWithWordBoundary(d.nfa, d.config, d.hasWordBoundary)
	startState, key := ComputeStartStateWithStride(builder, d.nfa, DefaultStartConfig(), cache.stride)
	startState.id = StartState
	_, _ = cache.Insert(key, startState) // Cannot fail: cache was just cleared
	cache.registerState(startState)

	// Tag as start state (same as getStartState)
	startState.id = startState.id.WithStartTag()

	// Cache the default start state in StartTable
	cache.startTable.Set(StartText, false, startState.ID())

	return nil
}

// checkEOIMatch checks if the current state would match at end-of-input.
// This handles patterns with trailing word boundary assertions like `test\b`.
//
// At end-of-input:
//   - Previous byte is known from state.IsFromWord()
//   - "Next" byte is conceptually non-word (outside the string)
//   - \b is satisfied if previous was word char (word → non-word transition)
//   - \B is satisfied if previous was non-word char (non-word → non-word)
func (d *DFA) checkEOIMatch(state *State) bool {
	if state == nil {
		return false
	}

	// Create a temporary builder for EOI resolution
	// Use NewBuilderWithWordBoundary to avoid O(states) scan per call (Issue #105)
	builder := NewBuilderWithWordBoundary(d.nfa, d.config, d.hasWordBoundary)
	look := state.lookBehind | LookSetForEOI() | wordLook(state.IsFromWord())
	return builder.matchesWithLook(state.NFAStates(), look)
}

// checkReverseEnd evaluates a pending boundary at the lower bound of a
// reverse scan. A nonzero bound still has a byte on its left.
func (d *DFA) checkReverseEnd(state *State, haystack []byte, start int) bool {
	if state == nil {
		return false
	}
	if !d.hasWordBoundary {
		return containsNFAMatch(d.nfa, state.NFAStates())
	}
	look := state.lookBehind
	if start == 0 {
		look |= LookSetForEOI()
	} else if haystack[start-1] == '\n' {
		look |= LookEndLine
	}
	prevWord := start > 0 && isWordByte(haystack[start-1])
	builder := NewBuilderWithWordBoundary(d.nfa, d.config, true)
	return builder.matchesWithLook(state.NFAStates(), look|wordLook(state.IsFromWord() != prevWord))
}

// getStartState returns the appropriate start state for the given position.
//
// The start state depends on:
//   - Position in haystack (0 = start of text)
//   - Previous byte (for word boundary, line boundary detection)
//   - Anchored flag (anchored patterns use different NFA start)
//
// Start states are cached in the StartTable for O(1) access.
// If not cached, the state is computed and stored for future use.
func (d *DFA) getStartState(cache *DFACache, haystack []byte, pos int, anchored bool) *State {
	// Determine start kind based on position and previous byte
	var kind StartKind
	if pos == 0 {
		kind = StartText
	} else {
		kind = cache.startTable.GetKind(haystack[pos-1])
	}

	// Check if already cached in StartTable
	stateID := cache.startTable.Get(kind, anchored)
	if stateID != InvalidState {
		return cache.getState(stateID)
	}

	// Not cached - compute and store with proper stride for ByteClasses compression
	builder := NewBuilderWithWordBoundary(d.nfa, d.config, d.hasWordBoundary)
	config := StartConfig{Kind: kind, Anchored: anchored}
	state, key := ComputeStartStateWithStride(builder, d.nfa, config, d.AlphabetLen())

	// Try to insert into cache using GetOrInsert
	// This handles the case where another goroutine may have inserted it
	insertedState, existed, err := cache.GetOrInsert(key, state)
	if err != nil {
		// An unregistered state has no transition row. Use the caller's fallback.
		return nil
	}

	// Register in ID lookup map (only if we inserted a new state)
	if !existed {
		cache.registerState(insertedState)
	}

	// Tag this state as a start state (Rust LazyStateID start tag approach).
	// Start-tagged IDs always enter the slow path in the DFA hot loop,
	// enabling prefilter skip-ahead ONLY at start states (not every byte).
	// Offset() strips tags, so flatTrans lookups still work correctly.
	insertedState.id = insertedState.id.WithStartTag()

	// Cache in StartTable for fast lookup next time
	cache.startTable.Set(kind, anchored, insertedState.ID())

	return insertedState
}

// getStartStateForUnanchored is a convenience method for unanchored search.
// This is the common case for Find() operations.
func (d *DFA) getStartStateForUnanchored(cache *DFACache, haystack []byte, pos int) *State {
	return d.getStartState(cache, haystack, pos, false)
}

// needsEOIFallback returns true if the DFA is inside a truncated UTF-8
// sequence at end of input. The DFA consumed lead bytes that should have
// been matched as U+FFFD by PikeVM. Only relevant when hasInvalidUTF8Look.
func (d *DFA) needsEOIFallback(cache *DFACache, sid StateID) bool {
	if !d.hasInvalidUTF8Look {
		return false
	}
	st := cache.getState(sid)
	return st != nil && st.ValidatorState() != VS0
}

// fallbackPikeVM returns the NFA fallback engine owned by cache, creating it
// on first use. Each goroutine has its own cache, so the PikeVM's mutable
// search state is never shared between concurrent searches.
func (d *DFA) fallbackPikeVM(cache *DFACache) *nfa.PikeVM {
	if cache.pikevm == nil {
		cache.pikevm = nfa.NewPikeVMLazy(d.nfa)
	}
	return cache.pikevm
}

// nfaFallback executes the NFA (PikeVM) when DFA gives up.
// This ensures correctness even when cache is full or pattern is too complex.
func (d *DFA) nfaFallback(cache *DFACache, haystack []byte, startPos int) int {
	// Search from startPos to end using SearchAt to preserve absolute positions
	// This is critical for anchor handling (^ should only match at position 0)
	_, end, matched := d.fallbackPikeVM(cache).SearchAt(haystack, startPos)
	if !matched {
		return -1
	}

	// PikeVM.SearchAt returns absolute positions
	return end
}

// nfaFallbackAnchored is like nfaFallback but requires the match to start
// exactly at startPos. Used by SearchAtAnchored where unanchored fallback
// would produce false positives from matches after the expected position.
func (d *DFA) nfaFallbackAnchored(cache *DFACache, haystack []byte, startPos int) int {
	start, end, matched := d.fallbackPikeVM(cache).SearchAt(haystack, startPos)
	if !matched || start != startPos {
		return -1
	}
	return end
}

// tryDetectAccelerationWithCache attempts acceleration detection using flatTrans.
func (d *DFA) tryDetectAccelerationWithCache(state *State, cache *DFACache) {
	if state == nil || state.AccelChecked() {
		return
	}

	var exitBytes []byte
	if cache != nil && cache.stride > 0 {
		exitBytes = DetectAccelerationFromFlat(state.ID(), cache.flatTrans, cache.stride, d.byteClasses)
	}
	if len(exitBytes) > 0 {
		state.SetAccelBytes(exitBytes)
	} else {
		state.MarkAccelChecked()
	}
}

// accelerate uses SIMD to skip ahead in the input when in an accelerable state.
//
// An accelerable state has 1-3 "exit bytes" - the only bytes that can transition
// to a different state. All other bytes either loop back to self or go dead.
//
// This uses memchr/memchr2/memchr3 to find the next exit byte position,
// allowing us to skip large portions of input that would just self-loop.
//
// Returns the position of the next exit byte, or -1 if none found.
func (d *DFA) accelerate(haystack []byte, pos int, exitBytes []byte) int {
	if pos >= len(haystack) {
		return -1
	}

	remaining := haystack[pos:]
	var found int

	switch len(exitBytes) {
	case 1:
		found = simd.Memchr(remaining, exitBytes[0])
	case 2:
		found = simd.Memchr2(remaining, exitBytes[0], exitBytes[1])
	case 3:
		found = simd.Memchr3(remaining, exitBytes[0], exitBytes[1], exitBytes[2])
	default:
		return pos // Not accelerable, stay at current position
	}

	if found == -1 {
		return -1
	}

	return pos + found
}

// CacheStats returns statistics about the DFA cache.
// Useful for performance tuning and diagnostics.
//
// Returns (size, capacity, hits, misses, hitRate).
// capacity is the cache limit in bytes.
func (d *DFA) CacheStats(cache *DFACache) (size int, capacity uint32, hits, misses uint64, hitRate float64) {
	size = cache.Size()
	capacity = uint32(cache.capacityBytes)
	hits, misses, hitRate = cache.Stats()
	return
}

// ResetCache clears the DFA cache and statistics.
// This forces all states to be recomputed on the next search.
// Primarily useful for testing and benchmarking.
func (d *DFA) ResetCache(cache *DFACache) {
	cache.Clear()
}

// ByteClasses returns the byte equivalence classes for this DFA.
// Bytes in the same class have identical transitions in all DFA states.
// This can be used for memory optimization (256 → ~8-16 classes).
//
// Returns nil if ByteClasses are not available (e.g., NFA without byte classes).
func (d *DFA) ByteClasses() *nfa.ByteClasses {
	return d.byteClasses
}

// AlphabetLen returns the number of equivalence classes in the alphabet.
// Returns 256 if ByteClasses are not available (no alphabet reduction).
func (d *DFA) AlphabetLen() int {
	if d.byteClasses == nil {
		return 256
	}
	return d.byteClasses.AlphabetLen()
}

// byteToClass converts a raw input byte to its equivalence class index.
// This is the key operation for ByteClasses compression - all transition
// lookups use the class index instead of the raw byte.
//
// Returns the byte itself if ByteClasses are not available (no compression).
func (d *DFA) byteToClass(b byte) byte {
	if d.byteClasses == nil {
		return b
	}
	return d.byteClasses.Get(b)
}

// SearchReverse performs backward DFA search from end to start.
// This is a zero-allocation implementation that reads bytes in reverse order
// instead of physically reversing the byte slice.
//
// Uses 4x loop unrolling for throughput: when enough bytes remain and all
// transitions are cached, 4 state transitions are batched together.
// This reduces branch overhead and improves instruction pipelining.
//
// Used by ReverseSuffix and ReverseAnchored strategies for efficient
// backward matching without memory allocation.
//
// Parameters:
//   - haystack: the input to search
//   - start: the start index (inclusive, search stops here)
//   - end: the end index (exclusive, search starts from end-1)
//
// Returns the position where a match ends (scanning backward), or -1 if no match.
// For reverse search, a "match" means the reverse DFA reached a match state,
// which corresponds to finding the START of a match in the original direction.
func (d *DFA) SearchReverse(cache *DFACache, haystack []byte, start, end int) int {
	if end <= start || end > len(haystack) {
		return -1
	}

	// Get start state for reverse search
	currentState := d.getStartStateForReverse(cache, haystack, end)
	if currentState == nil {
		return d.nfaFallbackReverse(cache, haystack, start, end)
	}

	lastMatch := -1
	// With 1-byte match delay, start states are never match states.

	at := end - 1

	// Hot loop: flat transition table (Rust approach).
	sid := currentState.id
	ft := cache.flatTrans
	// Stop before the first tagged transition so the tail handles it.
	for at >= start+3 {
		next := ft[sid.Offset()+int(d.byteToClass(haystack[at]))]
		if next.IsTagged() {
			break
		}
		sid, at = next, at-1
		next = ft[sid.Offset()+int(d.byteToClass(haystack[at]))]
		if next.IsTagged() {
			break
		}
		sid, at = next, at-1
		next = ft[sid.Offset()+int(d.byteToClass(haystack[at]))]
		if next.IsTagged() {
			break
		}
		sid, at = next, at-1
		next = ft[sid.Offset()+int(d.byteToClass(haystack[at]))]
		if next.IsTagged() {
			break
		}
		sid, at = next, at-1
	}

	// === SINGLE-BYTE REVERSE TAIL LOOP ===
	for at >= start {
		b := haystack[at]

		next := ft[sid.Offset()+int(d.byteToClass(b))]
		if next == InvalidState {
			next = d.buildTransition(cache, sid, b)
			ft = cache.flatTrans
		}
		switch next {
		case DeadState:
			return lastMatch
		case QuitState:
			return d.nfaFallbackReverse(cache, haystack, start, end)
		}
		sid = next

		// 1-byte match delay for reverse: the match tag on the new state means
		// the OLD state had NFA match. In reverse search, the match position
		// is at+1 (one byte forward from current, since we're going backward).
		// Rust: mat = Some(HalfMatch::new(pattern, at + 1))
		if cache.IsMatchState(sid) {
			lastMatch = at + 1
		}

		at--
	}

	// EOI for reverse: at region start, check if current state's NFA states
	// contain a delayed match. If so, the match starts at 'start'.
	eoi := cache.getState(sid)
	if d.checkReverseEnd(eoi, haystack, start) {
		lastMatch = start
	}

	return lastMatch
}

// SearchReverseLimitedQuadratic is returned by SearchReverseLimited when the reverse
// scan reaches the minStart bound, indicating potential quadratic behavior.
// The caller should fall back to a non-quadratic engine (e.g., PikeVM).
const SearchReverseLimitedQuadratic = -2

// SearchReverseLimited performs a backward DFA search like SearchReverse, but with
// an anti-quadratic guard. If the reverse scan reaches minStart without finding a
// dead state, it returns SearchReverseLimitedQuadratic (-2) to signal that the
// scan was limited and the caller should use a fallback strategy.
//
// This prevents O(n^2) behavior in reverse suffix/inner searches where suffix
// false positives cause repeated scans over the same region.
//
// Parameters:
//   - haystack: the full input
//   - start: the absolute lower bound for the search (from input span)
//   - end: the end index (exclusive, search starts from end-1)
//   - minStart: the anti-quadratic guard position; if the scan would go below this,
//     return SearchReverseLimitedQuadratic instead
//
// Returns:
//   - >= 0: match start position
//   - -1: no match (dead state reached, definitively no match)
//   - -2 (SearchReverseLimitedQuadratic): scan was limited by minStart, caller should
//     retry with a different strategy
func (d *DFA) SearchReverseLimited(cache *DFACache, haystack []byte, start, end, minStart int) int {
	if end <= start || end > len(haystack) {
		return -1
	}

	// nfaFallback keeps the anti-quadratic contract: when the guard position
	// minStart is above start, the full-window NFA fallback would rescan a region
	// the caller already proved dead, so signal Quadratic and let the caller use
	// its one-shot forward fallback instead.
	nfaFallback := func() int {
		if minStart > start {
			return SearchReverseLimitedQuadratic
		}
		return d.nfaFallbackReverse(cache, haystack, start, end)
	}

	currentState := d.getStartStateForReverse(cache, haystack, end)
	if currentState == nil {
		return nfaFallback()
	}

	lastMatch := -1
	// With 1-byte match delay, start states are never match states.

	lowerBound := start
	if minStart > lowerBound {
		lowerBound = minStart
	}

	// Hot loop: flat transition table (Rust approach).
	sid := currentState.id
	ft := cache.flatTrans

	for at := end - 1; at >= lowerBound; at-- {
		b := haystack[at]

		next := ft[sid.Offset()+int(d.byteToClass(b))]
		if next == InvalidState {
			next = d.buildTransition(cache, sid, b)
			ft = cache.flatTrans
		}
		switch next {
		case DeadState:
			return lastMatch
		case QuitState:
			return nfaFallback()
		}
		sid = next

		// 1-byte match delay for reverse: match position is at+1
		if cache.IsMatchState(sid) {
			lastMatch = at + 1
		}
	}

	// The loop ended without a dead state. If minStart stopped it before start,
	// the match could begin further left: any match recorded so far is clipped,
	// so signal Quadratic even when one was found (Rust meta/limited.rs).
	if lowerBound > start {
		return SearchReverseLimitedQuadratic
	}

	// EOI for reverse: check delayed match at region start
	eoi := cache.getState(sid)
	if d.checkReverseEnd(eoi, haystack, start) {
		lastMatch = lowerBound
	}

	// Reached start alive with a match that begins after start: Rust treats
	// this as a potential false positive and retries with another engine.
	if lastMatch > start {
		return SearchReverseLimitedQuadratic
	}

	return lastMatch
}

// IsMatchReverse performs backward DFA search and returns true if any match is found.
// This is optimized for early termination - returns true as soon as any match state is reached.
//
// Zero-allocation implementation that reads bytes in reverse order.
func (d *DFA) IsMatchReverse(cache *DFACache, haystack []byte, start, end int) bool {
	if end <= start || end > len(haystack) {
		return false
	}

	currentState := d.getStartStateForReverse(cache, haystack, end)
	if currentState == nil {
		return d.nfaFallbackReverse(cache, haystack, start, end) >= 0
	}

	// With 1-byte match delay, start states are never match states.

	// Hot loop: flat transition table (Rust approach).
	sid := currentState.id
	ft := cache.flatTrans

	for at := end - 1; at >= start; at-- {
		b := haystack[at]

		next := ft[sid.Offset()+int(d.byteToClass(b))]
		if next == InvalidState {
			next = d.buildTransition(cache, sid, b)
			ft = cache.flatTrans
		}
		switch next {
		case DeadState:
			return false
		case QuitState:
			return d.nfaFallbackReverse(cache, haystack, start, end) >= 0
		}
		sid = next

		// 1-byte match delay: match detected after transition
		if cache.IsMatchState(sid) {
			return true
		}
	}

	// EOI for reverse: check if current state's NFA states contain match
	eoi := cache.getState(sid)
	return d.checkReverseEnd(eoi, haystack, start)
}

// getStartStateForReverse returns the appropriate start state for reverse search.
// For reverse search, we need to consider the context at the END of the search region.
func (d *DFA) getStartStateForReverse(cache *DFACache, haystack []byte, end int) *State {
	// For reverse search, the "start" is at the end of the region
	// Use StartText kind if at end of haystack, otherwise determine from next byte
	var kind StartKind
	if end >= len(haystack) {
		kind = StartText // End of input = "start of text" for reverse DFA
	} else {
		kind = cache.startTable.GetKind(haystack[end])
	}

	// Check if already cached in StartTable (use anchored=false for reverse)
	stateID := cache.startTable.Get(kind, false)
	if stateID != InvalidState {
		return cache.getState(stateID)
	}

	// Not cached - compute and store with proper stride for ByteClasses compression
	builder := NewBuilderWithWordBoundary(d.nfa, d.config, d.hasWordBoundary)
	cfg := StartConfig{Kind: kind, Anchored: false}
	state, key := ComputeStartStateWithStride(builder, d.nfa, cfg, d.AlphabetLen())

	insertedState, existed, err := cache.GetOrInsert(key, state)
	if err != nil {
		return nil
	}

	if !existed {
		cache.registerState(insertedState)
	}

	// Tag as start state (same as forward getStartState)
	insertedState.id = insertedState.id.WithStartTag()

	cache.startTable.Set(kind, false, insertedState.ID())
	return insertedState
}

// nfaFallbackReverse handles NFA fallback for reverse search.
// d.nfa is a reverse NFA: it reads haystack[start:end] backward from end, so
// the PikeVM runs on those bytes reversed. As in the DFA, the longest match
// anchored at end gives the leftmost match start.
func (d *DFA) nfaFallbackReverse(cache *DFACache, haystack []byte, start, end int) int {
	// Include one neighbor on each side for word assertions, but keep
	// those bytes outside the span the reverse NFA is allowed to consume.
	lo, hi := start, end
	if d.hasWordBoundary {
		lo = max(0, start-1)
		if end < len(haystack) {
			hi++
		}
	}
	reversed := make([]byte, hi-lo)
	for i := range reversed {
		reversed[i] = haystack[hi-1-i]
	}
	pikevm := d.fallbackPikeVM(cache)
	pikevm.SetLongest(true)
	defer pikevm.SetLongest(false)
	if lo != start || hi != end {
		match := pikevm.SearchWithCapturesInSpan(reversed, hi-end, hi-start)
		if match == nil {
			return -1
		}
		return hi - match.End
	}
	matchStart, matchEnd, matched := pikevm.Search(reversed)
	if !matched || matchStart != 0 {
		return -1
	}
	return end - matchEnd
}
