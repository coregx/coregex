package onepass

import (
	"regexp/syntax"
	"unicode/utf8"

	"github.com/coregx/coregex/nfa"
)

// Search performs an anchored search starting at input[0].
// Returns the capture group slots or nil if no match.
//
// The returned slice belongs to cache and contains [start0, end0, start1,
// end1, ...] where group i is at indices [i*2, i*2+1]. Group 0 is the
// entire match. Unmatched groups have both slots set to -1.
func (d *DFA) Search(input []byte, cache *Cache) []int {
	return d.SearchAt(input, 0, cache)
}

// SearchAt matches only at start, preserving the full input for assertions.
// All capture offsets are relative to the start of input.
func (d *DFA) SearchAt(input []byte, start int, cache *Cache) []int {
	if start < 0 || start > len(input) {
		return nil
	}
	// Empty matches also require a rune boundary. A stray continuation
	// byte is a valid start, but a byte inside a well-formed rune is not.
	if start > 0 && start < len(input) && !utf8.RuneStart(input[start]) && !nfa.IsInvalidUTF8Position(input, start) {
		return nil
	}

	cache.Reset()
	state := d.startState
	lastPos := -1
	var lastMask uint32
	saved := false

	// Test acceptance before consuming, including at start and end of input.
	// A higher-priority continuation may fail after consuming several bytes.
	for pos := start; ; pos++ {
		if d.states[state].matchesAt(input, pos) {
			lastPos = pos
			lastMask = d.getMatchSlots(state)
			saved = false
		}
		if pos == len(input) {
			break
		}
		trans := d.getTransition(state, d.classes.Get(input[pos]))
		if trans.LookAround() != 0 {
			trans = d.states[state].checkTransition(trans, input, pos)
		}
		if trans.IsDead() || (trans.IsMatchWins() && lastPos == pos) {
			break
		}

		// Snapshot only on the first write after a match. In particular,
		// scanning a long ([a-z]+) doesn't copy captures for every byte.
		if trans.SlotMask() != 0 {
			if lastPos >= 0 && !saved {
				copy(cache.saved, cache.slots)
				saved = true
			}
			trans.UpdateSlots(cache.slots, pos)
		}
		state = trans.NextState()
	}

	if lastPos < 0 {
		return nil
	}
	if saved {
		copy(cache.slots, cache.saved)
	}
	// Only the winning path applies its final epsilon capture updates.
	applyMatchSlots(cache.slots, lastMask, lastPos)
	if len(cache.slots) >= 2 {
		cache.slots[0], cache.slots[1] = start, lastPos
	}
	return cache.slots
}

func (s *dfaState) matchesAt(input []byte, pos int) bool {
	return s.match && (s.matchLook == 0 || satisfies(s.matchLook, input, pos))
}

// checkTransition resolves a conditional edge at the source position.
// Select the actual path before testing its assertions or match priority.
func (s *dfaState) checkTransition(trans Transition, input []byte, pos int) Transition {
	if trans.NeedsInvalidUTF8Check() && nfa.IsInvalidUTF8Position(input, pos) {
		trans = s.invalidUTF8
	}
	if look := syntax.EmptyOp(trans.LookAround() >> emptyOpShift); look != 0 && !satisfies(look, input, pos) {
		return 0
	}
	return trans
}

func satisfies(look syntax.EmptyOp, input []byte, pos int) bool {
	switch look {
	case syntax.EmptyBeginText:
		return pos == 0
	case syntax.EmptyEndText:
		return pos == len(input)
	}

	// Go's line and word assertions distinguish only ASCII newline and
	// ASCII word characters. Adjacent bytes suffice even for non-ASCII runes.
	before, after := rune(-1), rune(-1)
	if pos > 0 {
		before = rune(input[pos-1])
	}
	if pos < len(input) {
		after = rune(input[pos])
	}
	return syntax.EmptyOpContext(before, after)&look == look
}
