package prefilter

import (
	"bytes"

	"github.com/coregx/ahocorasick"
	"github.com/coregx/coregex/literal"
)

// AhoCorasickPrefilter wraps an Aho-Corasick DFA automaton as a Prefilter.
//
// Used for patterns with many literals (>32) where Teddy's fingerprint
// collision rate becomes too high. AC provides zero false positives via
// deterministic state machine traversal.
//
// Performance characteristics:
//   - O(n) scan with flat transition table (DFA backend)
//   - Zero false positives (exact multi-pattern match)
//   - No SIMD, but no Go/ASM round-trip overhead either
//   - 100-130x faster than FatTeddy for 48+ short (3-byte) patterns
type AhoCorasickPrefilter struct {
	ac       *ahocorasick.Automaton
	complete bool
	minLen   int
	overlaps [][]acOverlap
}

type acOverlap struct {
	id, offset int
}

// newACPrefilter builds an Aho-Corasick prefilter from a literal sequence.
// Returns nil if construction fails.
func newACPrefilter(seq *literal.Seq) Prefilter {
	patterns := make([][]byte, seq.Len())
	for i := 0; i < seq.Len(); i++ {
		patterns[i] = seq.Get(i).Bytes
	}

	ac, err := ahocorasick.NewBuilder().
		AddPatterns(patterns).
		SetPrefilter(false). // Disable start-byte skip — degrades to O(n²) when start bytes are common
		Build()
	if err != nil {
		return nil
	}

	return NewAhoCorasickPrefilter(ac, seq.AllComplete())
}

// NewAhoCorasickPrefilter wraps an automaton built with LeftmostFirst.
func NewAhoCorasickPrefilter(ac *ahocorasick.Automaton, complete bool) *AhoCorasickPrefilter {
	minLen := int(^uint(0) >> 1) // MaxInt
	// v0.3.1 returns the earliest end. Any better match must contain
	// that hit and see it as its own first hit at a fixed offset.
	var overlaps [][]acOverlap
	for id := range ac.PatternCount() {
		pattern := ac.Pattern(id)
		minLen = min(minLen, len(pattern))
		m, _ := ac.Find(pattern, 0)
		if m.Start > 0 || id < m.PatternID {
			if overlaps == nil {
				overlaps = make([][]acOverlap, ac.PatternCount())
			}
			overlaps[m.PatternID] = append(overlaps[m.PatternID], acOverlap{id, m.Start})
		}
	}
	return &AhoCorasickPrefilter{ac: ac, complete: complete, minLen: minLen, overlaps: overlaps}
}

// Find returns the position of the first matching literal at or after start.
func (p *AhoCorasickPrefilter) Find(haystack []byte, start int) int {
	m, found := p.FindLeftmost(haystack, start)
	if !found {
		return -1
	}
	return m.Start
}

// FindLeftmost returns the earliest literal, breaking ties by pattern order.
func (p *AhoCorasickPrefilter) FindLeftmost(haystack []byte, start int) (ahocorasick.Match, bool) {
	if start < 0 || start >= len(haystack) {
		return ahocorasick.Match{}, false
	}
	m, found := p.ac.Find(haystack, start)
	if !found || p.overlaps == nil {
		return m, found
	}
	best := m
	for _, alt := range p.overlaps[m.PatternID] {
		pos := m.Start - alt.offset
		if pos < start || pos > best.Start || (pos == best.Start && alt.id >= best.PatternID) {
			continue
		}
		pattern := p.ac.Pattern(alt.id)
		if bytes.HasPrefix(haystack[pos:], pattern) {
			best = ahocorasick.Match{PatternID: alt.id, Start: pos, End: pos + len(pattern)}
		}
	}
	return best, true
}

// IsComplete returns true if prefilter match guarantees a full regex match.
func (p *AhoCorasickPrefilter) IsComplete() bool {
	return p.complete
}

// LiteralLen returns 0 (AC matches variable-length patterns).
func (p *AhoCorasickPrefilter) LiteralLen() int {
	return 0
}

// HeapBytes returns approximate heap memory used by the AC automaton.
func (p *AhoCorasickPrefilter) HeapBytes() int {
	// Approximate: states * 256 bytes for DFA transition table
	return p.ac.StateCount() * 256
}

// IsFast returns true. AC DFA scan is O(n) with no false positives,
// making it faster than running the regex engine for multi-literal patterns.
func (p *AhoCorasickPrefilter) IsFast() bool {
	return p.minLen >= 2
}
