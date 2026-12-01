// Package deduct chooses which receipts to claim for a reimbursement.
package deduct

import "sort"

// Choose returns the indices of the amounts whose sum is as large as possible
// without exceeding target: "reimburse me up to $X, using whole receipts".
//
// The previous version kept every subset it had ever seen, so its memory
// doubled with each receipt and a few dozen receipts exhausted the pod. This
// is the standard 0/1 subset-sum over cents: one slot per reachable total,
// O(n × min(target, sum)) time and O(min(target, sum)) memory.
//
// Ties (several subsets reach the same best total) are broken towards the
// subset found with the earliest receipts in the given order, which callers
// sort oldest first, so older receipts are used first.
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
	if total <= target {
		// Everything fits: take every positive receipt.
		out := []int{}
		for i, a := range amounts {
			if a > 0 {
				out = append(out, i)
			}
		}
		return out
	}
	limit := target
	// parent[s] = index of the item that first reached total s, or -1.
	// Reached-first with a descending sweep means s - amounts[i] was reached
	// using only earlier items, so following parents never reuses an item.
	parent := make([]int32, limit+1)
	for i := range parent {
		parent[i] = -1
	}
	reached := make([]bool, limit+1)
	reached[0] = true
	best := int64(0)
	for i, a := range amounts {
		if a <= 0 || a > limit {
			continue
		}
		for s := limit; s >= a; s-- {
			if !reached[s] && reached[s-a] {
				reached[s] = true
				parent[s] = int32(i)
				if s > best {
					best = s
				}
			}
		}
		if best == limit {
			break
		}
	}
	out := []int{}
	for s := best; s > 0; {
		i := int(parent[s])
		out = append(out, i)
		s -= amounts[i]
	}
	sort.Ints(out)
	return out
}
