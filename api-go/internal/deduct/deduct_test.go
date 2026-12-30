package deduct

import (
	"fmt"
	"math/rand"
	"runtime"
	"slices"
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

// plain is the textbook search, one total at a time: Choose must pick the
// very same receipts, only faster and in less memory.
func plain(amounts []int64, target int64) []int {
	parent := make([]int, target+1)
	reached := make([]bool, target+1)
	reached[0] = true
	best := int64(0)
	for i, a := range amounts {
		for s := target; a > 0 && s >= a && best < target; s-- {
			if !reached[s] && reached[s-a] {
				reached[s], parent[s] = true, i
				best = max(best, s)
			}
		}
	}
	out := []int{}
	for s := best; s > 0; s -= amounts[parent[s]] {
		out = append(out, parent[s])
	}
	slices.Sort(out)
	return out
}

func TestSamePicksAsThePlainSearch(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	for trial := 0; trial < 1500; trial++ {
		amounts := make([]int64, 1+r.Intn(40))
		most := 1 + r.Intn(3000)
		var total int64
		for i := range amounts {
			amounts[i] = int64(r.Intn(most)) // zeros too, and many under 64 cents
			total += amounts[i]
		}
		target := 1 + r.Int63n(total+10)
		if total <= target {
			continue // everything fits: no search
		}
		if got, want := Choose(amounts, target), plain(amounts, target); !slices.Equal(got, want) {
			t.Fatalf("amounts=%v target=%d: got %v, want %v", amounts, target, got, want)
		}
	}
}

// A very large amount must not need memory for every cent of it.
func TestLargeAmountsUseBoundedMemory(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	amounts := make([]int64, 5000)
	for i := range amounts {
		amounts[i] = int64(r.Intn(100_000_00) + 100)
	}
	const target = 10_000_000_00 // $10M, the most the API accepts
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := Choose(amounts, target)
	runtime.ReadMemStats(&after)
	if s := sum(amounts, got); s != target {
		t.Fatalf("got %d, want exactly %d", s, int64(target))
	}
	if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 64 {
		t.Fatalf("used %d MB", mb)
	}
	// Receipts bigger than the exact search, and nothing that fits.
	if got := Choose([]int64{400_000_00, 300_000_00, 500_000_00}, 350_000_00); !slices.Equal(got, []int{1}) {
		t.Fatalf("got %v", got)
	}
	if got := Choose([]int64{900_000_00}, 800_000_00); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func BenchmarkChoose(b *testing.B) {
	r := rand.New(rand.NewSource(1))
	amounts := make([]int64, 5000)
	for i := range amounts {
		amounts[i] = int64(r.Intn(30000) + 300)
	}
	for _, dollars := range []int64{2_500, 20_000, 100_000} {
		b.Run(fmt.Sprintf("$%d", dollars), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				Choose(amounts, dollars*100)
			}
		})
	}
}
