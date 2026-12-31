package nfa

import "sync"

// BoundedBacktracker implements a bounded backtracking regex matcher.
// It uses generation-based visited tracking with uint8 for (state, position) pairs,
// providing 4x memory efficiency over uint32 tracking while maintaining O(1) reset.
//
// Memory usage: 1 byte per (state, position) pair = numStates * inputLen bytes.
// For 35 states and 6MB input: 35 * 6MB = 210MB.
//
// This engine is selected when:
//   - numStates * (haystackLen + 1) <= maxVisitedSize
//   - No prefilter is available (no good literals)
//   - Pattern doesn't benefit from DFA (simple character classes)
//
// BoundedBacktracker is 2-5x faster than PikeVM for patterns like \d+, \w+, [a-z]+.
//
// Thread safety: BoundedBacktracker config is immutable after creation.
// Use BacktrackerState for per-search mutable state to enable concurrent usage.
type BoundedBacktracker struct {
	nfa *NFA

	// numStates is cached for bounds checking (immutable)
	numStates int

	// maxVisitedSize limits memory usage (in entries/bytes)
	// Default: 256M entries = 256MB memory, handles 6MB+ inputs for 35-state patterns
	maxVisitedSize int

	// internalState is used by legacy non-thread-safe methods.
	// For concurrent usage, use *WithState methods with external BacktrackerState.
	internalState BacktrackerState

	// Lazily computed graph metadata for capture backtracking (thread-safe via sync.Once).
	capInit          sync.Once
	capVisitID       []int32 // >=0 compact visited index for merge/cycle states; -1 otherwise
	capNumChecked    int     // number of states requiring visited tracking
	capSparseOverlap bool    // true if any StateSparse has overlapping byte ranges
}

// BacktrackerState holds mutable per-search state for BoundedBacktracker.
// This struct should be constructed with NewBacktrackerState() (or keyed struct
// literals) and pooled (via sync.Pool) for concurrent usage.
// Each goroutine must use its own BacktrackerState instance.
type BacktrackerState struct {
	// Visited stores generation numbers for (state, position) pairs.
	// Layout: Visited[pos * NumStates + state] = generation when visited.
	// Uses uint16 for 2x memory savings over uint32 (65536 generations before overflow).
	// Generation-based approach enables O(1) reset between search attempts.
	Visited []uint16

	// Generation is incremented for each new search attempt (0-65535).
	// A position is considered visited if Visited[idx] == Generation.
	// When overflow occurs, array is cleared and generation resets to 1.
	Generation uint16

	// NumStates is cached for index calculations (column stride)
	NumStates int

	// InputLen is cached for bounds checking
	InputLen int

	// SpanStart is the starting offset within the haystack for this search.
	// The visited table is sized for the span [SpanStart, SpanStart+InputLen],
	// and positions are stored relative to SpanStart.
	// This follows Rust regex's Input span model: the visited table covers
	// only the search span, while the full haystack remains available for
	// zero-width assertions like \b that need backward context.
	SpanStart int

	// Longest enables leftmost-longest match semantics (POSIX/AWK compatibility).
	// When true, explores all branches to find the longest match instead of
	// returning on the first match found.
	Longest bool

	// Capture-backtracker per-search state (lazily allocated on first capture search).
	capBits   []uint64  // 1-bit visited bitset per (state, relPos)
	capRowGen []uint16  // per-position lazy-clear generation counter
	capGen    uint16    // current capture-search generation
	capStack  []btFrame // explicit DFS + capture undo stack
	capSlots  []int     // working capture slots when caller passes dst == nil
}

// NewBoundedBacktracker creates a new bounded backtracker for the given NFA.
// Default maxVisitedSize is 32M entries (64MB memory with uint16), allowing
// ~900KB inputs for patterns with 35 states like (\w{2,8})+.
//
// This large limit is required for UseBoundedBacktracker strategy where BT
// is the primary engine with leftmost-longest semantics. PikeVM fallback
// gives leftmost-first results which would break correctness.
//
// For UseNFA strategy (where BT is optional), use NewBoundedBacktrackerSmall.
func NewBoundedBacktracker(nfa *NFA) *BoundedBacktracker {
	return &BoundedBacktracker{
		nfa:            nfa,
		numStates:      nfa.States(),
		maxVisitedSize: 32 * 1024 * 1024, // 32M entries = 64MB (unchanged for BT strategy)
	}
}

// NewBoundedBacktrackerSmall creates a BoundedBacktracker with Rust-aligned
// visited capacity (128K entries = 256KB). Use for UseNFA paths where BT
// is an optional optimization and PikeVM is the correct fallback.
//
// This prevents massive visited table allocations (37MB+) for patterns like
// ` [5][0-9]{2} | [4][0-9]{2} ` on large inputs. When BT can't handle
// the input size, the caller falls back to PikeVM which is O(n*states)
// memory per step, not O(n*states) total.
//
// Matches Rust regex's default visited_capacity of 256KB.
func NewBoundedBacktrackerSmall(nfa *NFA) *BoundedBacktracker {
	return &BoundedBacktracker{
		nfa:            nfa,
		numStates:      nfa.States(),
		maxVisitedSize: 128 * 1024, // 128K entries × 2 bytes = 256KB (Rust default)
	}
}

// NewBacktrackerState creates a new mutable state for use with BoundedBacktracker.
// This should be pooled via sync.Pool for concurrent usage.
func NewBacktrackerState() *BacktrackerState {
	return &BacktrackerState{}
}

// SetLongest enables or disables leftmost-longest match semantics on internal state.
// When enabled, the backtracker finds the longest match at each position
// instead of returning on the first match found.
// Note: For thread-safe usage, set Longest directly on BacktrackerState.
func (b *BoundedBacktracker) SetLongest(longest bool) {
	b.internalState.Longest = longest
}

// NumStates returns the number of NFA states (for state allocation).
func (b *BoundedBacktracker) NumStates() int {
	return b.numStates
}

// MaxVisitedSize returns the maximum visited array size in entries.
func (b *BoundedBacktracker) MaxVisitedSize() int {
	return b.maxVisitedSize
}

// MaxInputSize returns the maximum input size this engine can handle.
// This is derived from maxVisitedSize / numStates - 1.
func (b *BoundedBacktracker) MaxInputSize() int {
	if b.numStates == 0 {
		return 0
	}
	return b.maxVisitedSize/b.numStates - 1
}

// CanHandle returns true if this engine can handle the given input size.
// Returns false if the visited array would exceed maxVisitedSize entries.
func (b *BoundedBacktracker) CanHandle(haystackLen int) bool {
	// Need (numStates * (haystackLen + 1)) entries
	entriesNeeded := b.numStates * (haystackLen + 1)
	return entriesNeeded <= b.maxVisitedSize
}

// reset prepares the given state for a new search.
// This is an internal method that operates on external state.
func (b *BoundedBacktracker) reset(state *BacktrackerState, haystackLen int) {
	state.InputLen = haystackLen
	state.NumStates = b.numStates
	state.SpanStart = 0 // Default: span starts at beginning of haystack

	// Calculate required size in entries
	entriesNeeded := b.numStates * (haystackLen + 1)

	// Reuse or allocate visited array
	if cap(state.Visited) >= entriesNeeded {
		state.Visited = state.Visited[:entriesNeeded]
	} else {
		state.Visited = make([]uint16, entriesNeeded)
		state.Generation = 0 // New array starts fresh
	}

	// Increment generation for fresh visited state (O(1) instead of O(n) clear)
	state.Generation++
	// Handle overflow by clearing full capacity (every 65536 searches - rare)
	if state.Generation == 0 {
		clear(state.Visited[:cap(state.Visited)])
		state.Generation = 1
	}
}

// shouldVisit checks if (state, pos) has been visited and marks it if not.
// Returns true if we should visit (not yet visited), false if already visited.
// This is the hot path - must be as fast as possible.
// This method operates on external state for thread safety.
//
// Layout: Visited[pos * numStates + state] provides cache locality when
// checking multiple states at the same position (common in epsilon traversal).
func (b *BoundedBacktracker) shouldVisit(s *BacktrackerState, state StateID, pos int) bool {
	// Calculate index using position relative to span start.
	// This matches Rust regex's visited.insert(sid, at - input.start()).
	relPos := pos - s.SpanStart
	idx := relPos*s.NumStates + int(state)

	// Check if visited in current generation
	if s.Visited[idx] == s.Generation {
		return false // Already visited
	}
	s.Visited[idx] = s.Generation
	return true
}

// IsMatch returns true if the pattern matches anywhere in the haystack.
// This is optimized for boolean-only matching.
// This method uses internal state and is NOT thread-safe.
// For concurrent usage, use IsMatchWithState.
func (b *BoundedBacktracker) IsMatch(haystack []byte) bool {
	return b.IsMatchWithState(haystack, &b.internalState)
}

// IsMatchWithState returns true if the pattern matches anywhere in the haystack.
// This method uses external state and IS thread-safe when each goroutine uses its own state.
func (b *BoundedBacktracker) IsMatchWithState(haystack []byte, state *BacktrackerState) bool {
	if !b.CanHandle(len(haystack)) {
		return false // Caller should use PikeVM instead
	}

	b.reset(state, len(haystack))

	// Try to match starting at each position (unanchored)
	for startPos := 0; startPos <= len(haystack); startPos++ {
		if b.backtrackWithState(haystack, startPos, b.nfa.StartAnchored(), state) {
			return true
		}
	}
	return false
}

// IsMatchAnchored returns true if the pattern matches at the start of haystack.
// This method uses internal state and is NOT thread-safe.
func (b *BoundedBacktracker) IsMatchAnchored(haystack []byte) bool {
	return b.IsMatchAnchoredWithState(haystack, &b.internalState)
}

// IsMatchAnchoredWithState returns true if the pattern matches at the start of haystack.
// This method uses external state and IS thread-safe when each goroutine uses its own state.
func (b *BoundedBacktracker) IsMatchAnchoredWithState(haystack []byte, state *BacktrackerState) bool {
	if !b.CanHandle(len(haystack)) {
		return false
	}

	b.reset(state, len(haystack))
	return b.backtrackWithState(haystack, 0, b.nfa.StartAnchored(), state)
}

// Search finds the first match in the haystack.
// Returns (start, end, true) if found, (-1, -1, false) otherwise.
// This method uses internal state and is NOT thread-safe.
func (b *BoundedBacktracker) Search(haystack []byte) (int, int, bool) {
	return b.SearchAtWithState(haystack, 0, &b.internalState)
}

// SearchWithState finds the first match in the haystack.
// Returns (start, end, true) if found, (-1, -1, false) otherwise.
// This method uses external state and IS thread-safe when each goroutine uses its own state.
func (b *BoundedBacktracker) SearchWithState(haystack []byte, state *BacktrackerState) (int, int, bool) {
	return b.SearchAtWithState(haystack, 0, state)
}

// SearchAt finds the first match starting from position 'at'.
// Returns (start, end, true) if found, (-1, -1, false) otherwise.
// This is used by FindAll* operations for efficient iteration.
// In longest mode, finds the longest match at the leftmost position.
// This method uses internal state and is NOT thread-safe.
func (b *BoundedBacktracker) SearchAt(haystack []byte, at int) (int, int, bool) {
	return b.SearchAtWithState(haystack, at, &b.internalState)
}

// SearchAtWithState finds the first match starting from position 'at'.
// Returns (start, end, true) if found, (-1, -1, false) otherwise.
// This method uses external state and IS thread-safe when each goroutine uses its own state.
func (b *BoundedBacktracker) SearchAtWithState(haystack []byte, at int, state *BacktrackerState) (int, int, bool) {
	// Use span-based sizing: only the remaining portion [at, len(haystack)]
	// needs visited table entries. This matches Rust regex's Input span model
	// (backtrack.rs line 1848: haylen = input.get_span().len()).
	// The full haystack is kept for byte matching so zero-width assertions
	// like \b can see context before 'at'.
	spanLen := len(haystack) - at
	if !b.CanHandle(spanLen) {
		return -1, -1, false
	}

	b.reset(state, spanLen)
	state.SpanStart = at // Visited table positions are relative to this offset

	// Try to match starting at each position from 'at'
	for startPos := at; startPos <= len(haystack); startPos++ {
		var end int
		if state.Longest {
			end = b.backtrackFindLongestWithState(haystack, startPos, b.nfa.StartAnchored(), state)
		} else {
			end = b.backtrackFindWithState(haystack, startPos, b.nfa.StartAnchored(), state)
		}
		if end >= 0 {
			return startPos, end, true
		}
		// O(1) reset: increment generation instead of O(n) array clear
		// This is the key optimization that makes Search fast on large inputs
		state.Generation++
		// Handle overflow by resetting full capacity (every 65536 searches)
		if state.Generation == 0 {
			clear(state.Visited[:cap(state.Visited)])
			state.Generation = 1
		}
	}
	return -1, -1, false
}

// backtrackWithState performs recursive backtracking search for IsMatch.
// Returns true if a match is found from the given (pos, state).
// This method uses external state for thread safety.
//
//nolint:gocyclo,cyclop // complexity is inherent to state machine dispatch
func (b *BoundedBacktracker) backtrackWithState(haystack []byte, pos int, nfaState StateID, st *BacktrackerState) bool {
	// Check bounds
	if nfaState == InvalidState || int(nfaState) >= b.numStates {
		return false
	}

	// Check and mark visited
	if !b.shouldVisit(st, nfaState, pos) {
		return false
	}

	s := b.nfa.State(nfaState)
	if s == nil {
		return false
	}

	switch s.Kind() {
	case StateMatch:
		return true

	case StateByteRange:
		lo, hi, next := s.ByteRange()
		if pos < len(haystack) {
			c := haystack[pos]
			if c >= lo && c <= hi {
				return b.backtrackWithState(haystack, pos+1, next, st)
			}
		}
		return false

	case StateSparse:
		if pos >= len(haystack) {
			return false
		}
		c := haystack[pos]
		for _, tr := range s.Transitions() {
			if c >= tr.Lo && c <= tr.Hi {
				return b.backtrackWithState(haystack, pos+1, tr.Next, st)
			}
		}
		return false

	case StateSplit:
		left, right := s.Split()
		// Try left branch first (greedy), then right
		return b.backtrackWithState(haystack, pos, left, st) || b.backtrackWithState(haystack, pos, right, st)

	case StateEpsilon:
		return b.backtrackWithState(haystack, pos, s.Epsilon(), st)

	case StateCapture:
		_, _, next := s.Capture()
		return b.backtrackWithState(haystack, pos, next, st)

	case StateLook:
		look, next := s.Look()
		if checkLookAssertion(look, haystack, pos) {
			return b.backtrackWithState(haystack, pos, next, st)
		}
		return false

	case StateRuneAny:
		// Match any rune (including newline)
		if pos < len(haystack) {
			width := runeWidth(haystack[pos:])
			if width > 0 {
				return b.backtrackWithState(haystack, pos+width, s.RuneAny(), st)
			}
		}
		return false

	case StateRuneAnyNotNL:
		// Match any rune except newline
		if pos < len(haystack) && haystack[pos] != '\n' {
			width := runeWidth(haystack[pos:])
			if width > 0 {
				return b.backtrackWithState(haystack, pos+width, s.RuneAnyNotNL(), st)
			}
		}
		return false

	case StateFail:
		return false
	}

	return false
}

// backtrackFindWithState performs recursive backtracking to find match end position.
// Returns end position if match found, -1 otherwise.
// This method uses external state for thread safety.
//
//nolint:gocyclo,cyclop // complexity is inherent to state machine dispatch
func (b *BoundedBacktracker) backtrackFindWithState(haystack []byte, pos int, nfaState StateID, st *BacktrackerState) int {
	// Check bounds
	if nfaState == InvalidState || int(nfaState) >= b.numStates {
		return -1
	}

	// Check and mark visited
	if !b.shouldVisit(st, nfaState, pos) {
		return -1
	}

	s := b.nfa.State(nfaState)
	if s == nil {
		return -1
	}

	switch s.Kind() {
	case StateMatch:
		return pos

	case StateByteRange:
		lo, hi, next := s.ByteRange()
		if pos < len(haystack) {
			c := haystack[pos]
			if c >= lo && c <= hi {
				return b.backtrackFindWithState(haystack, pos+1, next, st)
			}
		}
		return -1

	case StateSparse:
		if pos >= len(haystack) {
			return -1
		}
		c := haystack[pos]
		for _, tr := range s.Transitions() {
			if c >= tr.Lo && c <= tr.Hi {
				return b.backtrackFindWithState(haystack, pos+1, tr.Next, st)
			}
		}
		return -1

	case StateSplit:
		left, right := s.Split()
		// Try left first, then right
		if end := b.backtrackFindWithState(haystack, pos, left, st); end >= 0 {
			return end
		}
		return b.backtrackFindWithState(haystack, pos, right, st)

	case StateEpsilon:
		return b.backtrackFindWithState(haystack, pos, s.Epsilon(), st)

	case StateCapture:
		_, _, next := s.Capture()
		return b.backtrackFindWithState(haystack, pos, next, st)

	case StateLook:
		look, next := s.Look()
		if checkLookAssertion(look, haystack, pos) {
			return b.backtrackFindWithState(haystack, pos, next, st)
		}
		return -1

	case StateRuneAny:
		if pos < len(haystack) {
			width := runeWidth(haystack[pos:])
			if width > 0 {
				return b.backtrackFindWithState(haystack, pos+width, s.RuneAny(), st)
			}
		}
		return -1

	case StateRuneAnyNotNL:
		if pos < len(haystack) && haystack[pos] != '\n' {
			width := runeWidth(haystack[pos:])
			if width > 0 {
				return b.backtrackFindWithState(haystack, pos+width, s.RuneAnyNotNL(), st)
			}
		}
		return -1

	case StateFail:
		return -1
	}

	return -1
}

// backtrackFindLongestWithState performs backtracking to find the longest match end position.
// Unlike backtrackFindWithState, this explores ALL branches at splits to find the longest match.
// Returns end position if match found, -1 otherwise.
// This method uses external state for thread safety.
//
//nolint:gocyclo,cyclop // complexity is inherent to state machine dispatch
func (b *BoundedBacktracker) backtrackFindLongestWithState(haystack []byte, pos int, nfaState StateID, st *BacktrackerState) int {
	// Check bounds
	if nfaState == InvalidState || int(nfaState) >= b.numStates {
		return -1
	}

	// Check and mark visited
	if !b.shouldVisit(st, nfaState, pos) {
		return -1
	}

	s := b.nfa.State(nfaState)
	if s == nil {
		return -1
	}

	switch s.Kind() {
	case StateMatch:
		return pos

	case StateByteRange:
		lo, hi, next := s.ByteRange()
		if pos < len(haystack) {
			c := haystack[pos]
			if c >= lo && c <= hi {
				return b.backtrackFindLongestWithState(haystack, pos+1, next, st)
			}
		}
		return -1

	case StateSparse:
		if pos >= len(haystack) {
			return -1
		}
		c := haystack[pos]
		for _, tr := range s.Transitions() {
			if c >= tr.Lo && c <= tr.Hi {
				return b.backtrackFindLongestWithState(haystack, pos+1, tr.Next, st)
			}
		}
		return -1

	case StateSplit:
		left, right := s.Split()
		// For longest match: try BOTH branches and return the longer one
		leftEnd := b.backtrackFindLongestWithState(haystack, pos, left, st)
		rightEnd := b.backtrackFindLongestWithState(haystack, pos, right, st)

		// Return the longer match (or the one that matched if only one did)
		if leftEnd >= rightEnd {
			return leftEnd
		}
		return rightEnd

	case StateEpsilon:
		return b.backtrackFindLongestWithState(haystack, pos, s.Epsilon(), st)

	case StateCapture:
		_, _, next := s.Capture()
		return b.backtrackFindLongestWithState(haystack, pos, next, st)

	case StateLook:
		look, next := s.Look()
		if checkLookAssertion(look, haystack, pos) {
			return b.backtrackFindLongestWithState(haystack, pos, next, st)
		}
		return -1

	case StateRuneAny:
		if pos < len(haystack) {
			width := runeWidth(haystack[pos:])
			if width > 0 {
				return b.backtrackFindLongestWithState(haystack, pos+width, s.RuneAny(), st)
			}
		}
		return -1

	case StateRuneAnyNotNL:
		if pos < len(haystack) && haystack[pos] != '\n' {
			width := runeWidth(haystack[pos:])
			if width > 0 {
				return b.backtrackFindLongestWithState(haystack, pos+width, s.RuneAnyNotNL(), st)
			}
		}
		return -1

	case StateFail:
		return -1
	}

	return -1
}

// runeWidth returns the width in bytes of the first UTF-8 rune in b.
// Returns 0 if b is empty.
func runeWidth(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	// Fast path for ASCII
	if b[0] < 0x80 {
		return 1
	}
	// Multi-byte UTF-8
	switch {
	case b[0]&0xE0 == 0xC0 && len(b) >= 2:
		return 2
	case b[0]&0xF0 == 0xE0 && len(b) >= 3:
		return 3
	case b[0]&0xF8 == 0xF0 && len(b) >= 4:
		return 4
	default:
		return 1 // Invalid UTF-8, treat as single byte
	}
}
