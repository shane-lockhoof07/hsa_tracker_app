package deduct

import (
	"math/rand"
	"testing"
	"time"
)

func sum(amounts []int64, idx []int) int64 {
	var s int64
	seen := map[int]bool{}
	for _, i := range idx {
		if seen[i] {
			panic("index used twice")
		}
		seen[i] = true
		s += amounts[i]
	}
	return s
}

// bruteBest is the exhaustive answer, for small inputs.
func bruteBest(amounts []int64, target int64) int64 {
	best := int64(0)
	n := len(amounts)
	for mask := 0; mask < 1<<n; mask++ {
		var s int64
		for i := 0; i < n; i++ {
			if mask&(1<<i) != 0 {
				s += amounts[i]
			}
		}
		if s <= target && s > best {
			best = s
		}
	}
	return best
}

func TestMatchesExhaustiveSearch(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for trial := 0; trial < 400; trial++ {
		n := r.Intn(12)
		amounts := make([]int64, n)
		for i := range amounts {
			amounts[i] = int64(r.Intn(20000) + 1)
		}
		target := int64(r.Intn(60000))
		got := Choose(amounts, target)
		if s := sum(amounts, got); s > target || s != bruteBest(amounts, target) {
			t.Fatalf("amounts=%v target=%d: got sum %d, best is %d", amounts, target, s, bruteBest(amounts, target))
		}
	}
}

func TestEdgeCases(t *testing.T) {
	if got := Choose(nil, 100); len(got) != 0 {
		t.Fatal("no receipts")
	}
	if got := Choose([]int64{500}, 0); len(got) != 0 {
		t.Fatal("zero target")
	}
	if got := Choose([]int64{500, 700}, 100); len(got) != 0 {
		t.Fatal("nothing fits")
	}
	if got := Choose([]int64{500, 700}, 10000); len(got) != 2 {
		t.Fatal("everything fits")
	}
	// Exact hit.
	if got := Choose([]int64{1999, 2500, 1000}, 3500); sum([]int64{1999, 2500, 1000}, got) != 3500 {
		t.Fatal("exact")
	}
}

// The old algorithm kept 2^n subsets in memory. 300 receipts must finish
// quickly with a realistic target.
func TestManyReceiptsAreFast(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	amounts := make([]int64, 300)
	for i := range amounts {
		amounts[i] = int64(r.Intn(30000) + 100)
	}
	start := time.Now()
	got := Choose(amounts, 250000) // $2,500
	if time.Since(start) > 2*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if s := sum(amounts, got); s != 250000 {
		t.Fatalf("with 300 receipts an exact $2,500 should be reachable, got %d", s)
	}
}
