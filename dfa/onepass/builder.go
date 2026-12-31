package onepass

import (
	"fmt"

	"github.com/coregx/coregex/internal/conv"
	"github.com/coregx/coregex/internal/sparse"
	"github.com/coregx/coregex/nfa"
)

// Builder constructs a one-pass DFA from an NFA.
type Builder struct {
	nfa *nfa.NFA

	// Working state for DFS during one-pass check
	seen                *sparse.SparseSet // visited NFA states during epsilon closure
	stack               []stackEntry      // DFS stack
	matched             bool              // true if we've reached a match state in current closure
	matchMask           uint32            // slot mask accumulated to reach match state
	fffdTargets         []closureEntry    // NFA states behind LookInvalidUTF8 (for FFFD fallback)
	hasMatchBeforeTrans bool              // true if any byte transition follows a match in DFS order

	// DFA state being built
	numStates  int                     // number of DFA states created
	table      []Transition            // transition table
	matchFlags []bool                  // match state flags
	matchSlots []uint32                // slots to apply at each match state
	nfaToDFA   map[nfa.StateID]StateID // maps NFA state to DFA state ID

	// Configuration
	stride  int
	stride2 uint
}

// stackEntry represents an entry in the DFS stack during epsilon closure.
type stackEntry struct {
	nfaID nfa.StateID
	slots uint32 // slot mask accumulated along epsilon path
}

// Build attempts to build a one-pass DFA from the given NFA.
// Returns (nil, ErrNotOnePass) if the pattern is not one-pass.
// Returns (nil, ErrTooManyCaptures) if more than 16 capture groups (including group 0).
func Build(n *nfa.NFA) (*DFA, error) {
	// Check capture count limit: uint32 slot mask has 32 bits, so max 16 groups
	// (group 0 + 15 explicit captures = 32 slots = bits 0..31)
	if n.CaptureCount() > 16 {
		return nil, ErrTooManyCaptures
	}

	// Quick heuristic check before attempting full build
	if !IsOnePass(n) {
		return nil, ErrNotOnePass
	}

	// Create builder
	b := &Builder{
		nfa:      n,
		seen:     sparse.NewSparseSet(conv.IntToUint32(n.States())),
		stack:    make([]stackEntry, 0, 16),
		nfaToDFA: make(map[nfa.StateID]StateID, n.States()),
	}

	// Get alphabet size from byte classes
	classes := n.ByteClasses()
	alphabetLen := classes.AlphabetLen()

	// Calculate stride (next power of 2 >= alphabetLen)
	b.stride = nextPowerOf2(alphabetLen)
	b.stride2 = log2(b.stride)

	// Allocate transition table and reserve StateID(0) for DeadState so
	// transitions returning to startState (StateID(1)) never appear dead.
	b.table = make([]Transition, b.stride, 64*b.stride)
	b.numStates = 1
	b.matchFlags = make([]bool, 1, 64)
	b.matchSlots = make([]uint32, 1, 64)

	// Build DFA starting from anchored start state (gets StateID(1))
	startNFA := n.StartAnchored()
	startDFA, err := b.buildState(startNFA)
	if err != nil {
		return nil, err
	}

	// Create DFA
	dfa := &DFA{
		numCaptures:         n.CaptureCount(),
		table:               b.table,
		classes:             classes,
		alphabetLen:         alphabetLen,
		stride:              b.stride,
		stride2:             b.stride2,
		startState:          startDFA,
		matchStates:         b.matchFlags,
		matchSlots:          b.matchSlots,
		stateCount:          b.numStates,
		hasMatchBeforeTrans: b.hasMatchBeforeTrans,
	}

	// Find minimum match state ID for fast detection
	dfa.minMatchID = StateID(conv.IntToUint32(len(dfa.matchStates)))
	for i := 1; i < len(dfa.matchStates); i++ {
		if dfa.matchStates[i] {
			dfa.minMatchID = StateID(conv.IntToUint32(i))
			break
		}
	}

	return dfa, nil
}

// buildState builds a DFA state from the given NFA state's epsilon closure.
// Returns the DFA state ID or error if not one-pass.
func (b *Builder) buildState(nfaRoot nfa.StateID) (StateID, error) {
	// Check if already built
	if sid, ok := b.nfaToDFA[nfaRoot]; ok {
		return sid, nil
	}

	// Compute epsilon closure with one-pass checking
	closure, isMatch, err := b.epsilonClosureOnePass(nfaRoot)
	if err != nil {
		return 0, err
	}

	// Allocate new DFA state
	sid := StateID(conv.IntToUint32(b.numStates))
	if sid > MaxStateID {
		return 0, fmt.Errorf("too many DFA states (max %d)", MaxStateID)
	}

	b.numStates++
	b.matchFlags = append(b.matchFlags, isMatch)
	// Store match slots (slots to apply when reaching this match state)
	if isMatch {
		b.matchSlots = append(b.matchSlots, b.matchMask)
	} else {
		b.matchSlots = append(b.matchSlots, 0)
	}
	b.nfaToDFA[nfaRoot] = sid

	// Allocate transition row (initialize to dead state)
	startIdx := len(b.table)
	for i := 0; i < b.stride; i++ {
		b.table = append(b.table, NewTransition(DeadState, false, 0))
	}

	// Build transitions for each byte class
	err = b.buildTransitions(startIdx, closure)
	if err != nil {
		return 0, err
	}

	return sid, nil
}

// closureEntry represents a state in the epsilon closure with accumulated slots.
type closureEntry struct {
	nfaID nfa.StateID
	slots uint32
}

// epsilonClosureOnePass computes epsilon closure while checking one-pass property.
// Returns (closure entries with slots, isMatch, error).
// If isMatch is true, b.matchMask contains the slot mask to apply at match.
//
//nolint:gocognit,cyclop // complexity inherent to one-pass epsilon closure
func (b *Builder) epsilonClosureOnePass(root nfa.StateID) ([]closureEntry, bool, error) {
	b.seen.Clear()
	b.matched = false
	b.matchMask = 0
	b.fffdTargets = b.fffdTargets[:0]
	b.stack = b.stack[:0]

	// Start DFS from root
	if err := b.stackPush(root, 0); err != nil {
		return nil, false, err
	}

	var closure []closureEntry

	for len(b.stack) > 0 {
		// Pop from stack
		entry := b.stack[len(b.stack)-1]
		b.stack = b.stack[:len(b.stack)-1]

		nfaID := entry.nfaID
		slots := entry.slots

		// Save this entry with accumulated slots
		closure = append(closure, closureEntry{nfaID, slots})

		state := b.nfa.State(nfaID)
		if state == nil {
			continue
		}

		switch state.Kind() {
		case nfa.StateByteRange, nfa.StateSparse:
			if b.matched {
				b.hasMatchBeforeTrans = true
			}

		case nfa.StateMatch:
			// Check for multiple match paths
			if b.matched {
				return nil, false, ErrNotOnePass
			}
			b.matched = true
			// Save the slots accumulated to reach match state
			// These are the capture END positions
			b.matchMask = slots

		case nfa.StateSplit:
			// Push right first, then left, so LIFO pop visits left before right
			// (leftmost-first priority order).
			left, right := state.Split()
			if right != nfa.InvalidState {
				if err := b.stackPush(right, slots); err != nil {
					return nil, false, err
				}
			}
			if left != nfa.InvalidState {
				if err := b.stackPush(left, slots); err != nil {
					return nil, false, err
				}
			}

		case nfa.StateEpsilon:
			// Follow epsilon transition
			if next := state.Epsilon(); next != nfa.InvalidState {
				if err := b.stackPush(next, slots); err != nil {
					return nil, false, err
				}
			}

		case nfa.StateCapture:
			// Update slot mask for explicit groups [1..15] (group 0 is always
			// [0, matchEnd] for anchored one-pass search) and guard against
			// uint32 overflow on arbitrary builder capture indices.
			idx, isStart, next := state.Capture()
			if idx >= 1 && uint64(idx) < 16 {
				slotIdx := idx * 2
				if !isStart {
					slotIdx++
				}
				slots |= (1 << slotIdx)
			}
			if next != nfa.InvalidState {
				if err := b.stackPush(next, slots); err != nil {
					return nil, false, err
				}
			}

		case nfa.StateRuneAny, nfa.StateRuneAnyNotNL:
			// Multi-byte rune states are not modeled by byte-class one-pass transitions.
			return nil, false, ErrNotOnePass

		case nfa.StateLook:
			look, next := state.Look()
			if next == nfa.InvalidState {
				continue
			}
			if look == nfa.LookInvalidUTF8 {
				// Don't follow as epsilon — it would create byte-range
				// overlap with multi-byte UTF-8 transitions. Record the
				// target; buildTransitions fills dead byte classes ≥ 0x80
				// with conditional FFFD transitions checked at runtime.
				if b.matched {
					b.hasMatchBeforeTrans = true
				}
				b.fffdTargets = append(b.fffdTargets, closureEntry{next, slots})
				continue
			}
			if err := b.stackPush(next, slots); err != nil {
				return nil, false, err
			}
		}
	}

	return closure, b.matched, nil
}

// stackPush adds an NFA state to the DFS stack.
// Returns error if state already visited (indicates non-one-pass).
func (b *Builder) stackPush(nfaID nfa.StateID, slots uint32) error {
	// Check if already visited via epsilon path
	if b.seen.Contains(uint32(nfaID)) {
		// Multiple epsilon paths to same state = NOT one-pass
		return ErrNotOnePass
	}

	b.seen.Insert(uint32(nfaID))
	b.stack = append(b.stack, stackEntry{nfaID, slots})
	return nil
}

// transInfo tracks byte transition info including source slots.
type transInfo struct {
	targetNFA nfa.StateID
	slots     uint32 // Slots accumulated from SOURCE epsilon closure
}

// buildTransitions builds byte transitions for a DFA state.
// For each NFA state in the closure, add its byte transitions.
//
// IMPORTANT: Slots are collected from the SOURCE state's epsilon closure
// (entry.slots), not from the target state. These slots represent capture
// positions that should be recorded BEFORE consuming the byte.
//
//nolint:gocognit,gocyclo,cyclop // complexity inherent to DFA construction algorithm
func (b *Builder) buildTransitions(tableIdx int, closure []closureEntry) error {
	// Track which byte classes have transitions
	// Key: byte class, Value: target NFA state + source slots
	byteTransitions := make(map[byte]transInfo)

	for _, entry := range closure {
		state := b.nfa.State(entry.nfaID)
		if state == nil {
			continue
		}

		switch state.Kind() {
		case nfa.StateByteRange:
			lo, hi, next := state.ByteRange()
			// Use int to avoid overflow when hi=255 (byte wraps to 0)
			for by := int(lo); by <= int(hi); by++ {
				class := b.nfa.ByteClasses().Get(byte(by))
				// Check for conflict (different target state or conflicting capture slots)
				if existing, ok := byteTransitions[class]; ok {
					if existing.targetNFA != next || existing.slots != entry.slots {
						return ErrNotOnePass
					}
				} else {
					byteTransitions[class] = transInfo{
						targetNFA: next,
						slots:     entry.slots, // SOURCE slots!
					}
				}
			}

		case nfa.StateSparse:
			for _, trans := range state.Transitions() {
				// Use int to avoid overflow when trans.Hi=255 (byte wraps to 0)
				for by := int(trans.Lo); by <= int(trans.Hi); by++ {
					class := b.nfa.ByteClasses().Get(byte(by))
					// Check for conflict (different target state or conflicting capture slots)
					if existing, ok := byteTransitions[class]; ok {
						if existing.targetNFA != trans.Next || existing.slots != entry.slots {
							return ErrNotOnePass
						}
					} else {
						byteTransitions[class] = transInfo{
							targetNFA: trans.Next,
							slots:     entry.slots, // SOURCE slots!
						}
					}
				}
			}
		}
	}

	// Build DFA transitions from byte transitions
	for class, info := range byteTransitions {
		nextDFA, err := b.buildState(info.targetNFA)
		if err != nil {
			return err
		}

		trans := NewTransition(nextDFA, false, info.slots)

		idx := tableIdx + int(class)
		if idx >= len(b.table) {
			return fmt.Errorf("transition table index out of bounds")
		}
		b.table[idx] = trans
	}

	// FFFD fallback: for LookInvalidUTF8 targets, fill dead byte classes ≥ 0x80
	// with conditional transitions. These are checked at runtime via
	// isInvalidUTF8Position — the assertion is deterministic so one-pass
	// property is preserved.
	for _, entry := range b.fffdTargets {
		fffdState := b.nfa.State(entry.nfaID)
		if fffdState == nil {
			continue
		}
		// The FFFD target is a ByteRange(0x80, 0xFF) or Sparse state
		var fffdNext nfa.StateID
		switch fffdState.Kind() {
		case nfa.StateByteRange:
			_, _, fffdNext = fffdState.ByteRange()
		case nfa.StateSparse:
			trans := fffdState.Transitions()
			if len(trans) > 0 {
				fffdNext = trans[0].Next
			}
		default:
			continue
		}

		nextDFA, err := b.buildState(fffdNext)
		if err != nil {
			return err
		}

		// Fill dead byte classes in 0x80-0xFF with conditional FFFD transition
		for by := 0x80; by <= 0xFF; by++ {
			class := b.nfa.ByteClasses().Get(byte(by))
			if _, exists := byteTransitions[class]; exists {
				continue
			}
			idx := tableIdx + int(class)
			if idx >= len(b.table) {
				continue
			}
			if b.table[idx].IsDead() {
				trans := NewTransition(nextDFA, false, entry.slots)
				trans = trans.WithLookAround(lookInvalidUTF8Bit)
				b.table[idx] = trans
			}
		}
	}

	return nil
}

// IsOnePass quickly checks if an NFA might be one-pass (heuristic).
// This is a fast pre-check before attempting full DFA construction.
//
// Returns false for patterns that are definitely not one-pass:
//   - Patterns with unanchored prefix (one-pass requires anchored search)
//   - Patterns with too many capture groups
//
// Returns true for patterns that might be one-pass (need full check).
func IsOnePass(n *nfa.NFA) bool {
	// Check if anchored (one-pass requires anchored matching)
	if !n.IsAlwaysAnchored() {
		return false
	}

	// Check capture count
	if n.CaptureCount() > 16 {
		return false
	}

	// Heuristic: small NFAs are more likely to be one-pass
	// But we can't definitively say without full analysis
	return true
}
