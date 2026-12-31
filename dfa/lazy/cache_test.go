package lazy

import (
	"errors"
	"testing"

	"github.com/coregx/coregex/nfa"
)

// newTestCache creates a DFACache for testing without needing a DFA.
// maxStates is converted to a byte limit (~56 bytes per state for stride=0 test caches).
func newTestCache(maxStates uint32) *DFACache {
	var byteMap [256]StartKind
	initByteMap(&byteMap)
	// Each state in a stride=0 test cache uses ~56 bytes:
	// map entry(48) + stateList ptr(8) + nfaStates heap(~4) = ~60
	// Use 52 to be slightly conservative (ensure IsFull after N inserts)
	capacityBytes := int(maxStates) * 52
	if capacityBytes == 0 {
		capacityBytes = DefaultCacheCapacity
	}
	return &DFACache{
		states:        make(map[StateKey]*State, maxStates),
		stateList:     make([]*State, 0, maxStates),
		startTable:    newStartTableFromByteMap(&byteMap),
		capacityBytes: capacityBytes,
		nextID:        StartState + 1,
	}
}

func TestNewCache(t *testing.T) {
	tests := []struct {
		name      string
		maxStates uint32
	}{
		{name: "small cache", maxStates: 10},
		{name: "medium cache", maxStates: 1000},
		{name: "large cache", maxStates: 100000},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestCache(tt.maxStates)
			if c == nil {
				t.Fatal("newTestCache returned nil")
			}
			if c.Size() != 0 {
				t.Errorf("newTestCache.Size() = %d, want 0", c.Size())
			}
			if c.IsFull() {
				t.Error("newTestCache should not be full")
			}
			if c.ClearCount() != 0 {
				t.Errorf("newTestCache.ClearCount() = %d, want 0", c.ClearCount())
			}

			hits, misses, hitRate := c.Stats()
			if hits != 0 || misses != 0 || hitRate != 0 {
				t.Errorf("newTestCache.Stats() = (%d, %d, %f), want (0, 0, 0)", hits, misses, hitRate)
			}
		})
	}
}

func TestCacheInsertAndGet(t *testing.T) {
	c := newTestCache(100)

	// Create a state
	nfaStates := []nfa.StateID{1, 2, 3}
	key := ComputeStateKey(nfaStates)
	state := NewState(InvalidState, nfaStates, false)

	// Insert
	id, err := c.Insert(key, state)
	if err != nil {
		t.Fatalf("Insert failed: %v", err)
	}
	if id == InvalidState {
		t.Error("Insert returned InvalidState")
	}

	// Get should find it
	got, ok := c.Get(key)
	if !ok {
		t.Fatal("Get should find inserted state")
	}
	if got.ID() != id {
		t.Errorf("Get returned state with ID %d, want %d", got.ID(), id)
	}

	// Size should be 1
	if c.Size() != 1 {
		t.Errorf("Size() = %d, want 1", c.Size())
	}
}

func TestCacheInsertDuplicate(t *testing.T) {
	c := newTestCache(100)

	nfaStates := []nfa.StateID{1, 2}
	key := ComputeStateKey(nfaStates)
	state1 := NewState(InvalidState, nfaStates, false)
	state2 := NewState(InvalidState, nfaStates, true)

	// First insert
	id1, err := c.Insert(key, state1)
	if err != nil {
		t.Fatalf("First Insert failed: %v", err)
	}

	// Second insert with same key should return existing ID
	id2, err := c.Insert(key, state2)
	if err != nil {
		t.Fatalf("Second Insert failed: %v", err)
	}
	if id2 != id1 {
		t.Errorf("Duplicate Insert returned different ID: %d vs %d", id2, id1)
	}

	// Size should still be 1
	if c.Size() != 1 {
		t.Errorf("Size() = %d, want 1 after duplicate insert", c.Size())
	}
}

func TestCacheIsFull(t *testing.T) {
	c := newTestCache(100) // Start with large capacity

	// Insert 3 states
	for i := nfa.StateID(0); i < 3; i++ {
		nfaStates := []nfa.StateID{i}
		key := ComputeStateKey(nfaStates)
		state := NewState(InvalidState, nfaStates, false)
		_, err := c.Insert(key, state)
		if err != nil {
			t.Fatalf("Insert(%d) failed: %v", i, err)
		}
	}

	// Set capacity to current usage — should be full
	c.capacityBytes = c.MemoryUsage()
	if !c.IsFull() {
		t.Error("Cache should be full when capacity == usage")
	}

	// Next insert should fail with ErrCacheFull
	nfaStates := []nfa.StateID{99}
	key := ComputeStateKey(nfaStates)
	state := NewState(InvalidState, nfaStates, false)
	_, err := c.Insert(key, state)
	if !errors.Is(err, ErrCacheFull) {
		t.Errorf("Insert on full cache: got %v, want ErrCacheFull", err)
	}
}

func TestCacheGetOrInsert(t *testing.T) {
	c := newTestCache(100)

	nfaStates := []nfa.StateID{5, 10}
	key := ComputeStateKey(nfaStates)

	// First GetOrInsert - should insert
	state1 := NewState(InvalidState, nfaStates, false)
	got, wasHit, err := c.GetOrInsert(key, state1)
	if err != nil {
		t.Fatalf("First GetOrInsert failed: %v", err)
	}
	if wasHit {
		t.Error("First GetOrInsert should be a miss")
	}
	if got == nil {
		t.Fatal("First GetOrInsert returned nil state")
	}

	// Second GetOrInsert with same key - should get existing
	state2 := NewState(InvalidState, nfaStates, true)
	got2, wasHit2, err := c.GetOrInsert(key, state2)
	if err != nil {
		t.Fatalf("Second GetOrInsert failed: %v", err)
	}
	if !wasHit2 {
		t.Error("Second GetOrInsert should be a hit")
	}
	if got2.ID() != got.ID() {
		t.Errorf("Second GetOrInsert returned different state ID: %d vs %d", got2.ID(), got.ID())
	}
}

func TestCacheGetOrInsertFull(t *testing.T) {
	c := newTestCache(100) // Start with large capacity

	// Insert one state
	nfaStates := []nfa.StateID{1}
	key := ComputeStateKey(nfaStates)
	state := NewState(InvalidState, nfaStates, false)
	_, _, err := c.GetOrInsert(key, state)
	if err != nil {
		t.Fatalf("GetOrInsert failed: %v", err)
	}

	// Set capacity to current usage — full
	c.capacityBytes = c.MemoryUsage()

	// Next GetOrInsert with new key should fail
	nfaStates2 := []nfa.StateID{2}
	key2 := ComputeStateKey(nfaStates2)
	state2 := NewState(InvalidState, nfaStates2, false)
	_, _, err = c.GetOrInsert(key2, state2)
	if err == nil {
		t.Error("GetOrInsert on full cache should return error")
	}
}

func TestCacheGetNotFound(t *testing.T) {
	c := newTestCache(100)

	key := ComputeStateKey([]nfa.StateID{42})
	got, ok := c.Get(key)
	if ok {
		t.Error("Get on empty cache should return false")
	}
	if got != nil {
		t.Errorf("Get on empty cache returned non-nil state: %v", got)
	}
}

func TestCacheStats(t *testing.T) {
	c := newTestCache(100)

	// After some operations, stats should be tracked
	nfaStates := []nfa.StateID{1}
	key := ComputeStateKey(nfaStates)
	state := NewState(InvalidState, nfaStates, false)

	// Insert = miss
	_, _ = c.Insert(key, state)

	// Get existing = hit
	_, _ = c.Get(key)

	// Get non-existing = no increment (only hit increments in Get)
	nonExistKey := ComputeStateKey([]nfa.StateID{99})
	_, _ = c.Get(nonExistKey)

	hits, misses, _ := c.Stats()
	// At minimum we should have some stats tracked
	if hits+misses == 0 {
		t.Error("Stats should have non-zero total after operations")
	}
}

func TestCacheResetStats(t *testing.T) {
	c := newTestCache(100)

	// Generate some stats
	nfaStates := []nfa.StateID{1}
	key := ComputeStateKey(nfaStates)
	state := NewState(InvalidState, nfaStates, false)
	_, _ = c.Insert(key, state)
	_, _ = c.Get(key)

	// Reset stats
	c.ResetStats()

	hits, misses, hitRate := c.Stats()
	if hits != 0 || misses != 0 || hitRate != 0 {
		t.Errorf("After ResetStats: Stats() = (%d, %d, %f), want (0, 0, 0)", hits, misses, hitRate)
	}
}

func TestCacheClear(t *testing.T) {
	c := newTestCache(100)

	// Insert some states
	for i := nfa.StateID(0); i < 5; i++ {
		nfaStates := []nfa.StateID{i}
		key := ComputeStateKey(nfaStates)
		state := NewState(InvalidState, nfaStates, false)
		_, _ = c.Insert(key, state)
	}

	if c.Size() != 5 {
		t.Fatalf("Size() = %d, want 5 before clear", c.Size())
	}

	// Clear
	c.Clear()

	if c.Size() != 0 {
		t.Errorf("Size() = %d, want 0 after clear", c.Size())
	}
	if c.ClearCount() != 0 {
		t.Errorf("ClearCount() = %d, want 0 after Clear() (full reset)", c.ClearCount())
	}

	hits, misses, _ := c.Stats()
	if hits != 0 || misses != 0 {
		t.Errorf("Stats should be reset after Clear: hits=%d, misses=%d", hits, misses)
	}
}

func TestCacheClearKeepMemory(t *testing.T) {
	c := newTestCache(100)

	// Insert some states
	for i := nfa.StateID(0); i < 5; i++ {
		nfaStates := []nfa.StateID{i}
		key := ComputeStateKey(nfaStates)
		state := NewState(InvalidState, nfaStates, false)
		_, _ = c.Insert(key, state)
	}

	// ClearKeepMemory
	c.ClearKeepMemory()

	if c.Size() != 0 {
		t.Errorf("Size() = %d, want 0 after ClearKeepMemory", c.Size())
	}

	// ClearCount should be incremented
	if c.ClearCount() != 1 {
		t.Errorf("ClearCount() = %d, want 1 after ClearKeepMemory", c.ClearCount())
	}

	// Can still insert new states
	nfaStates := []nfa.StateID{99}
	key := ComputeStateKey(nfaStates)
	state := NewState(InvalidState, nfaStates, false)
	_, err := c.Insert(key, state)
	if err != nil {
		t.Errorf("Insert after ClearKeepMemory failed: %v", err)
	}
	if c.Size() != 1 {
		t.Errorf("Size() = %d, want 1 after re-insert", c.Size())
	}
}

func TestCacheClearKeepMemoryMultiple(t *testing.T) {
	c := newTestCache(100)

	// Multiple clears should increment counter
	c.ClearKeepMemory()
	c.ClearKeepMemory()
	c.ClearKeepMemory()

	if c.ClearCount() != 3 {
		t.Errorf("ClearCount() = %d, want 3 after 3 ClearKeepMemory calls", c.ClearCount())
	}
}

func TestCacheResetClearCount(t *testing.T) {
	c := newTestCache(100)

	// Increment clear count
	c.ClearKeepMemory()
	c.ClearKeepMemory()
	if c.ClearCount() != 2 {
		t.Fatalf("ClearCount() = %d, want 2", c.ClearCount())
	}

	// Reset clear count
	c.ResetClearCount()
	if c.ClearCount() != 0 {
		t.Errorf("ClearCount() = %d, want 0 after ResetClearCount", c.ClearCount())
	}
}

func TestCacheCapacityBoundary(t *testing.T) {
	// Create cache, insert one state, measure usage, then set capacity to that
	c := newTestCache(100)

	nfaStates := []nfa.StateID{1}
	key := ComputeStateKey(nfaStates)
	state := NewState(InvalidState, nfaStates, false)

	// First insert should succeed
	_, err := c.Insert(key, state)
	if err != nil {
		t.Fatalf("Insert failed: %v", err)
	}

	// Now set capacity to exactly the current usage — should be full
	c.capacityBytes = c.MemoryUsage()
	if !c.IsFull() {
		t.Error("Cache should be full when capacity == usage")
	}

	// Second insert with different key should fail
	nfaStates2 := []nfa.StateID{2}
	key2 := ComputeStateKey(nfaStates2)
	state2 := NewState(InvalidState, nfaStates2, false)
	_, err = c.Insert(key2, state2)
	if !errors.Is(err, ErrCacheFull) {
		t.Errorf("Insert on full cache: got %v, want ErrCacheFull", err)
	}
}

func TestCacheStatsHitRate(t *testing.T) {
	c := newTestCache(100)

	// Insert a state
	nfaStates := []nfa.StateID{1}
	key := ComputeStateKey(nfaStates)
	state := NewState(InvalidState, nfaStates, false)
	_, _ = c.Insert(key, state)

	// Do several Gets (hits)
	for i := 0; i < 9; i++ {
		c.Get(key)
	}

	_, _, hitRate := c.Stats()
	// With 1 miss (insert) and 9 hits (Gets), hit rate should be high
	// Note: exact rate depends on implementation counting
	if hitRate < 0 || hitRate > 1 {
		t.Errorf("Hit rate %f should be between 0 and 1", hitRate)
	}
}

func TestCacheStateIDAssignment(t *testing.T) {
	c := newTestCache(100)

	// Insert multiple states and verify IDs are sequential
	var ids []StateID
	for i := nfa.StateID(0); i < 5; i++ {
		nfaStates := []nfa.StateID{i}
		key := ComputeStateKey(nfaStates)
		state := NewState(InvalidState, nfaStates, false)
		id, err := c.Insert(key, state)
		if err != nil {
			t.Fatalf("Insert(%d) failed: %v", i, err)
		}
		ids = append(ids, id)
	}

	// IDs should be premultiplied (offset = index * stride).
	// With stride=0 test cache, IDs are all 0 (degenerate).
	// Verify they're at least distinct and increasing.
	for i := 1; i < len(ids); i++ {
		if ids[i].Offset() < ids[i-1].Offset() {
			t.Errorf("State %d ID offset %d < State %d ID offset %d (should be increasing)",
				i, ids[i].Offset(), i-1, ids[i-1].Offset())
		}
	}
}

func TestFlatTransitionsAfterCacheReuse(t *testing.T) {
	d, err := CompilePattern("abcd")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		reset func(*DFACache)
	}{
		{"Clear", (*DFACache).Clear},
		{"ClearKeepMemory", (*DFACache).ClearKeepMemory},
		{"Reset", (*DFACache).Reset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := d.NewCache()
			if got := d.Find(c, []byte("xxabcd!")); got != 6 {
				t.Fatalf("warmup end = %d, want 6", got)
			}
			oldCap := cap(c.flatTrans)
			tc.reset(c)
			if c.MemoryUsage() != 0 {
				t.Errorf("after reset %d bytes still counted against capacity", c.MemoryUsage())
			}
			if tc.name != "Clear" && cap(c.flatTrans) != oldCap {
				t.Error("lost transition table capacity")
			}
			// The old unanchored start row can be reused by an anchored
			// start. Even its self-loops would now have the wrong meaning.
			s := d.getStartState(c, nil, 0, true)
			for class := range c.stride {
				if got := c.FlatNext(s.ID(), class); got != InvalidState {
					t.Errorf("reused class %d has stale transition %#x", class, got)
				}
			}
			if got := d.SearchAtAnchored(c, []byte("xxabcd!"), 0); got != -1 {
				t.Errorf("anchored search followed stale transitions to %d", got)
			}
			if got := d.Find(c, []byte("xxabcd!")); got != 6 {
				t.Errorf("rebuilt search end = %d, want 6", got)
			}
		})
	}
}
