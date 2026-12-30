// Package deduct chooses which receipts to claim for a reimbursement.
package deduct

import (
	"math/bits"
	"slices"
)

// maxExact is the largest amount (in cents) the exact search runs on: $200,000.
// The search needs about two bytes per cent, so this is about 42 MB.
const maxExact = 200_000_00

// Choose returns the indices of the amounts whose sum is as large as possible
// without exceeding target: "reimburse me up to $X, using whole receipts".
//
// The first version kept every subset it had ever seen, so its memory
// doubled with each receipt and a few dozen receipts exhausted the pod. This
// is the standard 0/1 subset-sum over cents: one slot per reachable total,
// with the reachable totals as a bitset, so adding a receipt handles 64
// totals at a time.
//
// Ties (several subsets reach the same best total) are broken towards the
// subset found with the earliest receipts in the given order, which callers
// sort oldest first, so older receipts are used first.
//
// Above maxExact, the oldest receipts are taken as they come until what is
// left is within it, and the search fills the rest: memory stays bounded, and
// the result still never exceeds target.
func Choose(amounts []int64, target int64) []int {
	if target <= 0 || len(amounts) == 0 {
		return []int{}
	}
	var total int64
	for _, a := range amounts {
		if a > 0 {
			total += a
		}
	}
	out := []int{}
	if total <= target {
		// Everything fits: take every positive receipt.
		for i, a := range amounts {
			if a > 0 {
				out = append(out, i)
			}
		}
		return out
	}
	// The receipts the search may use, as indices into amounts.
	var open []int
	left := target
	for i, a := range amounts {
		switch {
		case a <= 0:
		case left > maxExact && a <= left:
			out = append(out, i)
			left -= a
		default:
			open = append(open, i)
		}
	}
	if left <= maxExact {
		if len(open) <= 1<<16 {
			out = search[uint16](amounts, open, left, out)
		} else {
			out = search[uint32](amounts, open, left, out)
		}
	}
	slices.Sort(out)
	return out
}

// search appends to out the indices, among open, of the best subset for limit.
func search[I uint16 | uint32](amounts []int64, open []int, limit int64, out []int) []int {
	if limit <= 0 {
		return out
	}
	// parent[s] = position in open of the item that first reached total s.
	// Reached-first means s minus that item was reached using only earlier
	// items, so following parents never reuses an item.
	parent := make([]I, limit+1)
	// reached: bit s is set when some subset adds up to s.
	reached := make([]uint64, limit/64+1)
	reached[0] = 1
	best := int64(0) // also the highest bit set
	for i, idx := range open {
		a := amounts[idx]
		if a > limit {
			continue
		}
		words, shift := a/64, uint(a%64)
		top := min(best+a, limit)
		// Highest word first: every word read is still from before this item.
		for w := top / 64; w >= words; w-- {
			moved := reached[w-words] << shift
			if shift > 0 && w > words {
				moved |= reached[w-words-1] >> (64 - shift)
			}
			for fresh := moved &^ reached[w]; fresh != 0; fresh &= fresh - 1 {
				if s := w*64 + int64(bits.TrailingZeros64(fresh)); s <= limit {
					reached[w] |= 1 << uint(s%64)
					parent[s] = I(i)
					best = max(best, s)
				}
			}
		}
		if best == limit {
			break
		}
	}
	for s := best; s > 0; {
		idx := open[parent[s]]
		out = append(out, idx)
		s -= amounts[idx]
	}
	return out
}
