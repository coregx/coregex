package onepass

import (
	"fmt"
	"regexp/syntax"

	"github.com/coregx/coregex/internal/conv"
	"github.com/coregx/coregex/internal/sparse"
	"github.com/coregx/coregex/nfa"
)

// Builder constructs a one-pass DFA from an NFA.
type Builder struct {
	nfa *nfa.NFA

	// Each DFA state is the epsilon closure of a single NFA root. Queue
	// newly discovered roots so we can finish one row before starting another.
	roots    []nfa.StateID
	nfaToDFA []StateID

	seen  *sparse.SparseSet
	stack []stackEntry
}

// stackEntry carries the effects of one epsilon path up to a byte or match.
type stackEntry struct {
	nfaID nfa.StateID
	slots uint32
	look  syntax.EmptyOp
}

// Build attempts to build a one-pass DFA from the given NFA.
// Returns (nil, ErrNotOnePass) if the pattern is not one-pass.
// Returns (nil, ErrTooManyCaptures) if more than 16 capture groups (including group 0).
func Build(n *nfa.NFA) (*DFA, error) {
	if n.CaptureCount() > 16 {
		return nil, ErrTooManyCaptures
	}
	if !IsOnePass(n) {
		return nil, ErrNotOnePass
	}

	// Reserve state zero (and its all-zero row) for DeadState. Repetitions
	// such as a* can transition back to the start state.
	start := n.StartAnchored()
	b := Builder{
		nfa:      n,
		roots:    []nfa.StateID{nfa.InvalidState, start},
		nfaToDFA: make([]StateID, n.States()),
		seen:     sparse.NewSparseSet(conv.IntToUint32(n.States())),
		stack:    make([]stackEntry, 0, 16),
	}
	b.nfaToDFA[start] = 1

	classes := n.ByteClasses()
	alphabetLen := classes.AlphabetLen()
	stride := nextPowerOf2(alphabetLen)
	d := &DFA{
		numCaptures: n.CaptureCount(),
		classes:     classes,
		stride2:     log2(stride),
		startState:  1,
		table:       make([]Transition, stride, 64*stride),
		states:      make([]dfaState, 1, 64),
	}

	for i := 1; i < len(b.roots); i++ {
		d.table = append(d.table, make([]Transition, stride)...)
		row := d.table[i*stride:]
		var state dfaState
		if err := b.epsilonClosureOnePass(b.roots[i], &state, row); err != nil {
			return nil, err
		}
		if !state.invalidUTF8.IsDead() {
			// Mark both dead classes and potential UTF-8 lead bytes.
			for class := int(classes.Get(0x80)); class < alphabetLen; class++ {
				row[class] = row[class].WithLookAround(row[class].LookAround() | lookInvalidUTF8Bit)
			}
		}
		d.states = append(d.states, state)
	}
	d.stateCount = len(d.states) - 1
	return d, nil
}

// transition queues the target and records the source path's captures and
// assertions. A match already visited in DFS order outranks this transition,
// provided the match's own assertions succeed at the current position.
func (b *Builder) transition(next nfa.StateID, entry stackEntry, matchWins bool) (Transition, error) {
	if next == nfa.InvalidState {
		return 0, ErrNotOnePass
	}
	sid := b.nfaToDFA[next]
	if sid == DeadState {
		if len(b.roots) > int(MaxStateID) {
			return 0, fmt.Errorf("too many DFA states (max %d)", MaxStateID)
		}
		sid = StateID(conv.IntToUint32(len(b.roots)))
		b.nfaToDFA[next] = sid
		b.roots = append(b.roots, next)
	}
	return NewTransition(sid, matchWins, entry.slots).WithLookAround(uint16(entry.look) << emptyOpShift), nil
}

// epsilonClosureOnePass visits paths in priority order. A row may have one
// accepting path and at most one distinct transition for each byte class.
func (b *Builder) epsilonClosureOnePass(root nfa.StateID, dst *dfaState, row []Transition) error {
	b.seen.Clear()
	b.stack = append(b.stack[:0], stackEntry{nfaID: root})
	for len(b.stack) > 0 {
		entry := b.stack[len(b.stack)-1]
		b.stack = b.stack[:len(b.stack)-1]
		if entry.nfaID == nfa.InvalidState {
			continue // dangling epsilon edge of a never-matching expression
		}
		if !b.seen.Insert(uint32(entry.nfaID)) {
			return ErrNotOnePass // multiple epsilon paths to the same state
		}

		state := b.nfa.State(entry.nfaID)
		switch state.Kind() {
		case nfa.StateMatch:
			if dst.match {
				return ErrNotOnePass
			}
			dst.match = true
			dst.matchSlots = entry.slots
			dst.matchLook = entry.look
		case nfa.StateSplit:
			// The left edge is preferred, so push it last on the LIFO stack.
			left, right := state.Split()
			entry.nfaID = right
			b.stack = append(b.stack, entry)
			entry.nfaID = left
			b.stack = append(b.stack, entry)
		case nfa.StateEpsilon:
			entry.nfaID = state.Epsilon()
			b.stack = append(b.stack, entry)
		case nfa.StateCapture:
			idx, isStart, next := state.Capture()
			slot := idx * 2
			if !isStart {
				slot++
			}
			entry.slots |= 1 << slot
			entry.nfaID = next
			b.stack = append(b.stack, entry)
		case nfa.StateLook:
			if err := b.addLook(dst, entry, state); err != nil {
				return err
			}
		case nfa.StateByteRange, nfa.StateSparse:
			if err := b.addTransitions(row, entry, state, dst.match); err != nil {
				return err
			}
		case nfa.StateFail:
			continue
		default:
			return ErrNotOnePass
		}
	}
	return nil
}

// Map NFA assertions to the bits returned by syntax.EmptyOpContext.
var emptyOps = [...]syntax.EmptyOp{
	nfa.LookStartText:      syntax.EmptyBeginText,
	nfa.LookEndText:        syntax.EmptyEndText,
	nfa.LookStartLine:      syntax.EmptyBeginLine,
	nfa.LookEndLine:        syntax.EmptyEndLine,
	nfa.LookWordBoundary:   syntax.EmptyWordBoundary,
	nfa.LookNoWordBoundary: syntax.EmptyNoWordBoundary,
}

func (b *Builder) addLook(dst *dfaState, entry stackEntry, state *nfa.State) error {
	look, next := state.Look()
	if look != nfa.LookInvalidUTF8 {
		if int(look) >= len(emptyOps) || emptyOps[look] == 0 {
			return ErrNotOnePass
		}
		entry.look |= emptyOps[look]
		entry.nfaID = next
		b.stack = append(b.stack, entry)
		return nil
	}

	// The compiler emits LookInvalidUTF8 -> [80-FF] for a width-one
	// RuneError. Keep this edge separate: even a valid lead byte (e.g. EF)
	// can start a truncated sequence, so filling only dead classes is wrong.
	target := b.nfa.State(next)
	if target == nil || target.Kind() != nfa.StateByteRange || !dst.invalidUTF8.IsDead() {
		return ErrNotOnePass
	}
	lo, hi, after := target.ByteRange()
	if lo != 0x80 || hi != 0xFF {
		return ErrNotOnePass
	}
	trans, err := b.transition(after, entry, dst.match)
	if err != nil {
		return err
	}
	dst.invalidUTF8 = trans
	return nil
}

func (b *Builder) addTransitions(row []Transition, entry stackEntry, state *nfa.State, matchWins bool) error {
	if state.Kind() == nfa.StateByteRange {
		lo, hi, next := state.ByteRange()
		return b.addRange(row, entry, matchWins, nfa.Transition{Lo: lo, Hi: hi, Next: next})
	}
	for _, tr := range state.Transitions() {
		if err := b.addRange(row, entry, matchWins, tr); err != nil {
			return err
		}
	}
	return nil
}

func (b *Builder) addRange(row []Transition, entry stackEntry, matchWins bool, tr nfa.Transition) error {
	trans, err := b.transition(tr.Next, entry, matchWins)
	if err != nil {
		return err
	}

	// Byte classes are contiguous and split at every NFA range boundary.
	classes := b.nfa.ByteClasses()
	lo, hi := classes.Get(tr.Lo), classes.Get(tr.Hi)
	for class := int(lo); class <= int(hi); class++ {
		// Even identical destinations can have incompatible captures,
		// assertions or priority. Never combine effects from distinct paths.
		if !row[class].IsDead() && row[class] != trans {
			return ErrNotOnePass
		}
		row[class] = trans
	}
	return nil
}

// IsOnePass reports whether an NFA is eligible for an anchored one-pass
// search. Build checks path ambiguity and assertion support in each closure.
func IsOnePass(n *nfa.NFA) bool {
	return n.IsAlwaysAnchored() && n.CaptureCount() <= 16
}
