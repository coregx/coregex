package nfa

import (
	"unicode/utf8"

	"github.com/coregx/coregex/internal/conv"
)

// capVisitedBudgetBytes limits per-search capture-backtracker visited memory
// (matching Rust regex-automata's 256 KiB default visited_capacity).
const capVisitedBudgetBytes = 256 * 1024

// btFrame is an explicit stack entry for iterative capture backtracking.
// When state == InvalidState, the frame is a capture-slot undo record:
// pos holds the slot index and val holds the previous slot value.
type btFrame struct {
	state StateID
	pos   int
	val   int
}

// isUTF8RuneStart reports whether byte offset pos in b is a valid UTF-8 rune
// boundary (i.e., not a continuation byte inside a valid multi-byte UTF-8 rune).
// Orphan invalid continuation bytes return true, matching Go stdlib regexp.
func isUTF8RuneStart(b []byte, pos int) bool {
	if pos <= 0 || pos >= len(b) || b[pos]&0xC0 != 0x80 {
		return true
	}
	for back := 1; back <= 3 && pos-back >= 0; back++ {
		if b[pos-back]&0xC0 != 0x80 {
			_, w := utf8.DecodeRune(b[pos-back:])
			return w <= back
		}
	}
	return true
}

// nextUTF8RuneStart returns the smallest offset >= pos in b that is a valid
// UTF-8 rune boundary (or len(b)).
func nextUTF8RuneStart(b []byte, pos int) int {
	for pos < len(b) && !isUTF8RuneStart(b, pos) {
		pos++
	}
	return pos
}

// sparseHasOverlap reports whether any two transitions in s cover a common byte.
func sparseHasOverlap(transitions []Transition) bool {
	var seen [4]uint64
	for _, tr := range transitions {
		for by := int(tr.Lo); by <= int(tr.Hi); by++ {
			w := by >> 6
			bit := uint64(1) << (uint(by) & 63)
			if seen[w]&bit != 0 {
				return true
			}
			seen[w] |= bit
		}
	}
	return false
}

// initCaptureGraph lazily computes the minimal cycle/merge cut-set and sparse
// transition overlap property for b.nfa.
//
// For any immutable graph with valid targets, every cycle and every merge of
// distinct paths passes through a state with in-degree >= 2, or through
// StartAnchored when StartAnchored has in-degree >= 1. Tracking visited bits
// only for this compact cut-set guarantees polynomial O(N*E) worst-case time
// across all startPos values while skipping visited overhead on straight-line
// states and shrinking per-position bitset width.
func (b *BoundedBacktracker) initCaptureGraph() {
	b.capInit.Do(func() {
		states := b.nfa.states
		n := len(states)
		if n == 0 {
			return
		}

		inDeg := make([]uint32, n)
		addEdge := func(dst StateID) {
			if dst != InvalidState && uint64(dst) < uint64(n) {
				inDeg[dst]++
			}
		}

		hasOverlap := false
		for i := range states {
			s := &states[i]
			switch s.kind {
			case StateByteRange, StateEpsilon, StateCapture, StateLook, StateRuneAny, StateRuneAnyNotNL:
				addEdge(s.next)
			case StateSplit:
				addEdge(s.left)
				addEdge(s.right)
			case StateSparse:
				for _, tr := range s.transitions {
					addEdge(tr.Next)
				}
				if !hasOverlap && sparseHasOverlap(s.transitions) {
					hasOverlap = true
				}
			}
		}

		visitID := make([]int32, n)
		start := b.nfa.StartAnchored()
		numChecked := 0
		for i := range states {
			if inDeg[i] >= 2 || (StateID(i) == start && inDeg[i] >= 1) {
				visitID[i] = int32(conv.IntToUint32(numChecked))
				numChecked++
			} else {
				visitID[i] = -1
			}
		}

		b.capVisitID = visitID
		b.capNumChecked = numChecked
		b.capSparseOverlap = hasOverlap
	})
}

// CanHandleCaptures reports whether the capture backtracker's 1-bit visited
// table fits within capVisitedBudgetBytes for a search span of spanLen bytes.
func (b *BoundedBacktracker) CanHandleCaptures(spanLen int) bool {
	if spanLen < 0 || b.numStates <= 0 {
		return false
	}
	b.initCaptureGraph()
	if b.capNumChecked == 0 {
		// Purely acyclic tree/linear NFA: no merge or cycle states require visited tracking.
		return true
	}
	wordsPerPos := (b.capNumChecked + 63) >> 6
	bytesPerPos := wordsPerPos*8 + 2 // capBits row + uint16 row generation
	maxSpan := capVisitedBudgetBytes/bytesPerPos - 1
	return spanLen <= maxSpan
}

// ensureCapSlots returns a reusable working slot slice of length n inside st.
func (s *BacktrackerState) ensureCapSlots(n int) []int {
	if cap(s.capSlots) >= n {
		return s.capSlots[:n]
	}
	s.capSlots = make([]int, n)
	return s.capSlots
}

// resetCaptures prepares per-row generation tracking and 1-bit visited storage
// for a span of spanLen bytes. Reset is O(1) — individual position rows are
// zeroed lazily on first visit.
func (b *BoundedBacktracker) resetCaptures(st *BacktrackerState, spanLen int) int {
	if b.capNumChecked == 0 {
		return 0
	}
	wordsPerPos := (b.capNumChecked + 63) >> 6
	rows := spanLen + 1

	if cap(st.capRowGen) < rows {
		st.capRowGen = make([]uint16, rows)
		st.capGen = 0
	} else {
		st.capRowGen = st.capRowGen[:rows]
	}

	bitsNeeded := rows * wordsPerPos
	if cap(st.capBits) < bitsNeeded {
		st.capBits = make([]uint64, bitsNeeded)
	} else {
		st.capBits = st.capBits[:bitsNeeded]
	}

	st.capGen++
	if st.capGen == 0 {
		// Clear full backing capacity so previously grown tail rows never carry
		// stale generation values after wraparound.
		clear(st.capRowGen[:cap(st.capRowGen)])
		st.capGen = 1
	}

	return wordsPerPos
}

// nextSkipCandidate finds the next valid candidate position >= minPos using
// skipAhead, filtering out interior bytes of valid multi-byte UTF-8 runes when
// isUTF8 is true and guarding against non-monotonic/out-of-range callbacks.
func nextSkipCandidate(haystack []byte, minPos int, skipAhead SkipAhead, isUTF8 bool) int {
	pos := minPos
	for pos < len(haystack) {
		cand := skipAhead.Find(haystack, pos)
		if cand < pos || cand > len(haystack) {
			return -1
		}
		if !isUTF8 || isUTF8RuneStart(haystack, cand) {
			return cand
		}
		pos = cand + 1
	}
	return -1
}

// nextUnanchoredStart returns the next start offset strictly after startPos,
// or len(haystack)+1 when no further start position exists.
func nextUnanchoredStart(haystack []byte, startPos int, skipAhead SkipAhead, isUTF8 bool) int {
	if skipAhead != nil {
		cand := nextSkipCandidate(haystack, startPos+1, skipAhead, isUTF8)
		if cand < 0 {
			return len(haystack) + 1
		}
		return cand
	}
	if isUTF8 && startPos < len(haystack) && haystack[startPos] >= 0x80 {
		_, w := utf8.DecodeRune(haystack[startPos:])
		return startPos + w
	}
	return startPos + 1
}

// SearchCapturesAtInto finds the leftmost-first match with capture groups
// starting at or after 'at', writing flat offsets [start0, end0, start1, end1, ...]
// into dst.
//
// Returns (slots, true) when the search completed (slots is nil on no-match),
// or (nil, false) if the remaining haystack exceeds the backtracker's visited
// memory budget (caller should fall back to PikeVM).
//
// When skipAhead is non-nil, it MUST cover every valid match start position and
// the pattern MUST NOT be able to match the empty string.
//
// Always uses leftmost-first (Perl) semantics; callers in Longest() mode must
// use PikeVM instead.
func (b *BoundedBacktracker) SearchCapturesAtInto(
	haystack []byte,
	at int,
	dst []int,
	st *BacktrackerState,
	skipAhead SkipAhead,
) ([]int, bool) {
	if at < 0 || at > len(haystack) {
		return nil, true
	}

	if b.nfa.IsAnchored() {
		return b.SearchCapturesInSpanInto(haystack, at, len(haystack), dst, st)
	}

	isUTF8 := b.nfa.IsUTF8()
	firstStart := at
	if isUTF8 {
		firstStart = nextUTF8RuneStart(haystack, firstStart)
	}
	if skipAhead != nil {
		cand := nextSkipCandidate(haystack, firstStart, skipAhead, isUTF8)
		if cand < 0 {
			return nil, true
		}
		firstStart = cand
	}

	spanLen := len(haystack) - firstStart
	if !b.CanHandleCaptures(spanLen) {
		return nil, false
	}

	wordsPerPos := b.resetCaptures(st, spanLen)

	totalSlots := b.nfa.CaptureCount() * 2
	if totalSlots < 2 {
		totalSlots = 2
	}

	direct := cap(dst) >= totalSlots
	var workSlots []int
	if direct {
		workSlots = dst[:totalSlots]
	} else {
		workSlots = st.ensureCapSlots(totalSlots)
	}
	for i := range workSlots {
		workSlots[i] = -1
	}

	// Sharing visited across startPos values is sound (reachability of StateMatch
	// from (state, pos) does not depend on startPos) and guarantees polynomial time.
	for startPos := firstStart; startPos <= len(haystack); startPos = nextUnanchoredStart(haystack, startPos, skipAhead, isUTF8) {
		if b.backtrackCaptures(haystack, startPos, len(haystack), firstStart, wordsPerPos, workSlots, st) {
			if direct {
				return workSlots, true
			}
			out := ensureSlotSlice(dst, totalSlots)
			copy(out, workSlots)
			return out, true
		}
	}

	return nil, true
}

// SearchCapturesInSpanInto performs an anchored leftmost-first capture search
// starting at spanStart and not consuming past spanEnd, writing flat offsets
// into dst. The full haystack is preserved so look assertions (\b, ^, $) at
// span boundaries observe surrounding context.
//
// Returns (slots, true) when the search completed (slots is nil on no-match),
// or (nil, false) if spanEnd-spanStart exceeds the visited memory budget.
func (b *BoundedBacktracker) SearchCapturesInSpanInto(
	haystack []byte,
	spanStart, spanEnd int,
	dst []int,
	st *BacktrackerState,
) ([]int, bool) {
	if spanStart < 0 || spanStart > spanEnd || spanEnd > len(haystack) {
		return nil, true
	}

	spanLen := spanEnd - spanStart
	if !b.CanHandleCaptures(spanLen) {
		return nil, false
	}

	wordsPerPos := b.resetCaptures(st, spanLen)

	totalSlots := b.nfa.CaptureCount() * 2
	if totalSlots < 2 {
		totalSlots = 2
	}

	direct := cap(dst) >= totalSlots
	var workSlots []int
	if direct {
		workSlots = dst[:totalSlots]
	} else {
		workSlots = st.ensureCapSlots(totalSlots)
	}
	for i := range workSlots {
		workSlots[i] = -1
	}

	if b.backtrackCaptures(haystack, spanStart, spanEnd, spanStart, wordsPerPos, workSlots, st) {
		if direct {
			return workSlots, true
		}
		out := ensureSlotSlice(dst, totalSlots)
		copy(out, workSlots)
		return out, true
	}

	return nil, true
}

// backtrackCaptures runs iterative leftmost-first DFS with explicit capture
// save/restore frames from (startAnchored, startPos) up to byte limit.
// On failure, every capture mutation is undone before returning false.
//
//nolint:gocognit,gocyclo,cyclop,funlen,nestif,maintidx // Hot-path state machine loop
func (b *BoundedBacktracker) backtrackCaptures(
	haystack []byte,
	startPos, limit, spanStart, wordsPerPos int,
	slots []int,
	st *BacktrackerState,
) bool {
	states := b.nfa.states
	numStates := len(states)
	visitID := b.capVisitID
	sparseOverlap := b.capSparseOverlap
	bits := st.capBits
	rowGen := st.capRowGen
	gen := st.capGen
	stack := st.capStack[:0]

	sid := b.nfa.StartAnchored()
	pos := startPos

	for {
		if sid == InvalidState || uint64(sid) >= uint64(numStates) {
			goto backtrack
		}

		// Visited check only on merge/cycle cut-set states (visitID[sid] >= 0).
		if vid := visitID[sid]; vid >= 0 {
			relPos := pos - spanStart
			if rowGen[relPos] != gen {
				rowGen[relPos] = gen
				base := relPos * wordsPerPos
				switch wordsPerPos {
				case 1:
					bits[base] = 0
				case 2:
					bits[base] = 0
					bits[base+1] = 0
				case 3:
					bits[base] = 0
					bits[base+1] = 0
					bits[base+2] = 0
				case 4:
					bits[base] = 0
					bits[base+1] = 0
					bits[base+2] = 0
					bits[base+3] = 0
				default:
					clear(bits[base : base+wordsPerPos])
				}
			}
			wordIdx := relPos*wordsPerPos + int(vid>>6)
			mask := uint64(1) << (uint(vid) & 63)
			if bits[wordIdx]&mask != 0 {
				goto backtrack
			}
			bits[wordIdx] |= mask
		}

		{
			s := &states[sid]
			switch s.kind {
			case StateByteRange:
				if pos < limit {
					c := haystack[pos]
					if c >= s.lo && c <= s.hi {
						sid = s.next
						pos++
						continue
					}
				}

			case StateSparse:
				if pos < limit {
					c := haystack[pos]
					if !sparseOverlap {
						for _, tr := range s.transitions {
							if c >= tr.Lo && c <= tr.Hi {
								sid = tr.Next
								pos++
								goto nextIter
							}
						}
					} else {
						firstIdx := -1
						for i, tr := range s.transitions {
							if c >= tr.Lo && c <= tr.Hi && tr.Next != InvalidState {
								firstIdx = i
								break
							}
						}
						if firstIdx >= 0 {
							nextPos := pos + 1
							for i := len(s.transitions) - 1; i > firstIdx; i-- {
								tr := s.transitions[i]
								if c >= tr.Lo && c <= tr.Hi && tr.Next != InvalidState {
									stack = append(stack, btFrame{state: tr.Next, pos: nextPos})
								}
							}
							sid = s.transitions[firstIdx].Next
							pos = nextPos
							continue
						}
					}
				}

			case StateSplit:
				// Push right branch for backtracking; follow left branch immediately.
				if s.right != InvalidState {
					stack = append(stack, btFrame{state: s.right, pos: pos})
				}
				if s.left != InvalidState {
					sid = s.left
					continue
				}

			case StateCapture:
				// Group 0 [start0, end0] is set directly on StateMatch; only track explicit groups >= 1.
				if s.captureIndex >= 1 && uint64(s.captureIndex) < uint64(len(slots)/2) {
					slotIdx := int(s.captureIndex) * 2
					if !s.captureStart {
						slotIdx++
					}
					oldVal := slots[slotIdx]
					if oldVal != pos {
						stack = append(stack, btFrame{state: InvalidState, pos: slotIdx, val: oldVal})
						slots[slotIdx] = pos
					}
				}
				if s.next != InvalidState {
					sid = s.next
					continue
				}

			case StateEpsilon:
				if s.next != InvalidState {
					sid = s.next
					continue
				}

			case StateMatch:
				slots[0] = startPos
				slots[1] = pos
				st.capStack = stack[:0]
				return true

			case StateLook:
				if checkLookAssertion(s.look, haystack, pos) && s.next != InvalidState {
					sid = s.next
					continue
				}

			case StateRuneAny:
				if pos < limit {
					_, w := utf8.DecodeRune(haystack[pos:limit])
					if w > 0 {
						sid = s.next
						pos += w
						continue
					}
				}

			case StateRuneAnyNotNL:
				if pos < limit {
					r, w := utf8.DecodeRune(haystack[pos:limit])
					if w > 0 && r != '\n' {
						sid = s.next
						pos += w
						continue
					}
				}

			case StateFail:
				// Fall through to backtrack.
			}
		}

	backtrack:
		for {
			n := len(stack)
			if n == 0 {
				st.capStack = stack[:0]
				return false
			}
			f := stack[n-1]
			stack = stack[:n-1]
			if f.state == InvalidState {
				slots[f.pos] = f.val
				continue
			}
			sid = f.state
			pos = f.pos
			break
		}
	nextIter:
	}
}
