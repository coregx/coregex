package meta

import (
	"math"
	"testing"
)

func TestMatchWithFlatSlots_OverflowSafeBounds(t *testing.T) {
	m := NewMatchWithFlatSlots([]byte("abc"), []int{0, 3, 1, 2})
	if got := m.Group(math.MaxInt); got != nil {
		t.Fatalf("Group(math.MaxInt) = %v, want nil", got)
	}
	if got := m.GroupIndex(math.MaxInt); got != nil {
		t.Fatalf("GroupIndex(math.MaxInt) = %v, want nil", got)
	}
	if got := m.Group(-1); got != nil {
		t.Fatalf("Group(-1) = %v, want nil", got)
	}
	if got := m.GroupIndex(-1); got != nil {
		t.Fatalf("GroupIndex(-1) = %v, want nil", got)
	}
	if got := string(m.Group(1)); got != "b" {
		t.Fatalf("Group(1) = %q, want %q", got, "b")
	}
}
