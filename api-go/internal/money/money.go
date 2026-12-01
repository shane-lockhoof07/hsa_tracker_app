// Package money converts between dollar amounts and integer cents.
//
// Amounts are stored and summed as cents. Floats only appear at the edges:
// JSON from the frontend and the AI worker.
package money

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Cents is an amount in US cents.
type Cents int64

// FromFloat rounds a dollar float to the nearest cent. It refuses NaN,
// infinities, negatives and absurd values instead of storing them.
func FromFloat(d float64) (Cents, error) {
	if math.IsNaN(d) || math.IsInf(d, 0) {
		return 0, fmt.Errorf("amount is not a number")
	}
	if d < 0 {
		return 0, fmt.Errorf("amount cannot be negative")
	}
	if d > 10_000_000 {
		return 0, fmt.Errorf("amount is implausibly large")
	}
	return Cents(math.Round(d * 100)), nil
}

// Parse reads an exact decimal string ("12.3", "12.34", "12") as cents,
// without going through a float. Used for Postgres NUMERIC values.
func Parse(s string) (Cents, error) {
	s = strings.TrimSpace(s)
	neg := strings.HasPrefix(s, "-")
	if neg {
		return 0, fmt.Errorf("negative amount %q", s)
	}
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" {
		whole = "0"
	}
	if len(frac) > 2 {
		if strings.Trim(frac[2:], "0") != "" {
			return 0, fmt.Errorf("amount %q has more than two decimal places", s)
		}
		frac = frac[:2]
	}
	for len(frac) < 2 {
		frac += "0"
	}
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bad amount %q", s)
	}
	f, err := strconv.ParseInt(frac, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bad amount %q", s)
	}
	return Cents(w*100 + f), nil
}

// Dollars is the float form, for JSON.
func (c Cents) Dollars() float64 { return float64(c) / 100 }

func (c Cents) String() string { return fmt.Sprintf("%d.%02d", c/100, c%100) }
