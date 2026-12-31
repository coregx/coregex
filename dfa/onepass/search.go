package onepass

import "github.com/coregx/coregex/nfa"

// Search performs an anchored search starting at input[0].
// Returns the capture group slots or nil if no match.
//
// The returned slice contains [start0, end0, start1, end1, ...]
// where group i is at indices [i*2, i*2+1].
// Group 0 is the entire match.
//
// Example:
//
//	dfa, _ := Build(nfa)
//	cache := NewCache(dfa.NumCaptures())
//	slots := dfa.Search(input, cache)
//	if slots != nil {
//	    entireMatch := input[slots[0]:slots[1]]
//	    group1 := input[slots[2]:slots[3]]
//	}
func (d *DFA) Search(input []byte, cache *Cache) []int {
	cache.Reset()

	// Initialize group 0 start (entire match always starts at 0 for anchored search)
	if len(cache.slots) >= 2 {
		cache.slots[0] = 0
	}

	state := d.startState
	pos := 0

	// Main search loop
	for pos < len(input) {
		b := input[pos]
		class := d.classes.Get(b)
		trans := d.getTransition(state, class)

		// Conditional FFFD transition: check assertion at runtime
		if trans.NeedsInvalidUTF8Check() && !nfa.IsInvalidUTF8Position(input, pos) {
			return nil
		}
		if trans.IsDead() {
			return nil
		}

		// Update capture slots BEFORE consuming byte
		// Slots represent epsilon transitions leading TO this byte transition
		// They should be recorded at the current position (before advancing)
		trans.UpdateSlots(cache.slots, pos)

		// Consume the byte AFTER updating slots
		pos++

		// Transition to next state
		nextState := trans.NextState()

		// Check for match (leftmost-first: return on first match if match-wins)
		if trans.IsMatchWins() && d.isMatchState(nextState) {
			// Apply match slots (capture END positions from match state's epsilon closure)
			applyMatchSlots(cache.slots, d.getMatchSlots(nextState), pos)
			// Set end of entire match (group 0)
			if len(cache.slots) >= 2 {
				cache.slots[1] = pos
			}
			return cache.slots
		}

		state = nextState
	}

	// Check final state for match
	if d.isMatchState(state) {
		// Apply match slots at end of input (capture END positions)
		applyMatchSlots(cache.slots, d.getMatchSlots(state), len(input))
		// Set end of entire match to end of input
		if len(cache.slots) >= 2 {
			cache.slots[1] = len(input)
		}
		return cache.slots
	}

	return nil
}

// applyMatchSlots applies the slot mask at the given position.
// This is used to set capture END positions when reaching a match state.
func applyMatchSlots(slots []int, mask uint32, pos int) {
	for i := 0; mask != 0 && i < len(slots); i++ {
		if mask&1 != 0 {
			slots[i] = pos
		}
		mask >>= 1
	}
}

// SearchAt performs an anchored search starting at input[start:].
// This is a convenience wrapper around Search.
func (d *DFA) SearchAt(input []byte, start int, cache *Cache) []int {
	if start < 0 || start > len(input) {
		return nil
	}

	// Search on the substring
	slots := d.Search(input[start:], cache)
	if slots == nil {
		return nil
	}

	// Adjust slot positions to be relative to original input
	for i := range slots {
		if slots[i] >= 0 {
			slots[i] += start
		}
	}

	return slots
}

// SearchPrefix performs an anchored greedy prefix search starting at input[0].
// Unlike Search (which only succeeds when the match reaches len(input) unless
// matchWins is set), SearchPrefix also returns a completed match when the
// current state is already a match state and the next input byte transitions
// to a dead state.
//
// Returns:
//   - (slots, true): confirmed leftmost-first match
//   - (nil, true): confirmed non-match (no match state was ever visited)
//   - (nil, false): inconclusive — an earlier match state was passed before a
//     greedy continuation failed; caller must fall back to PikeVM
//
// Callers must only use SearchPrefix when d.PrefixSafe() is true and the
// pattern has no look assertions other than a leading start-of-text anchor.
func (d *DFA) SearchPrefix(input []byte, cache *Cache) ([]int, bool) {
	cache.Reset()

	if len(cache.slots) >= 2 {
		cache.slots[0] = 0
	}

	state := d.startState
	pos := 0
	sawMatch := false

	for pos < len(input) {
		if d.isMatchState(state) {
			sawMatch = true
		}

		b := input[pos]
		class := d.classes.Get(b)
		trans := d.getTransition(state, class)

		if trans.IsDead() || (trans.NeedsInvalidUTF8Check() && !nfa.IsInvalidUTF8Position(input, pos)) {
			if d.isMatchState(state) {
				applyMatchSlots(cache.slots, d.getMatchSlots(state), pos)
				if len(cache.slots) >= 2 {
					cache.slots[1] = pos
				}
				return cache.slots, true
			}
			return nil, !sawMatch
		}

		trans.UpdateSlots(cache.slots, pos)
		pos++
		nextState := trans.NextState()

		if trans.IsMatchWins() && d.isMatchState(nextState) {
			applyMatchSlots(cache.slots, d.getMatchSlots(nextState), pos)
			if len(cache.slots) >= 2 {
				cache.slots[1] = pos
			}
			return cache.slots, true
		}

		state = nextState
	}

	if d.isMatchState(state) {
		applyMatchSlots(cache.slots, d.getMatchSlots(state), len(input))
		if len(cache.slots) >= 2 {
			cache.slots[1] = len(input)
		}
		return cache.slots, true
	}

	return nil, !sawMatch
}
