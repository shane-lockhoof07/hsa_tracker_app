package ai

// PricesAsOf: Anthropic first-party list prices in USD per million tokens
// (same table as tbr-app). Estimates only; the invoice is the truth.
const PricesAsOf = "2026-11-03"

type price struct {
	in, out             float64 // USD per million tokens
	longAt              int     // above this prompt size the price changes (0 = never)
	longIn, longOut     float64
}

var anthropicPrices = map[string]price{
	"claude-fable-5-2":  {in: 8, out: 40},
	"claude-fable-5-1":  {in: 10, out: 50},
	"claude-fable-5":    {in: 10, out: 50},
	"claude-opus-5-5":   {in: 4, out: 20},
	"claude-opus-5":     {in: 5, out: 25},
	"claude-opus-4-8":   {in: 5, out: 25},
	"claude-opus-4-7":   {in: 5, out: 25},
	"claude-opus-4-6":   {in: 5, out: 25},
	"claude-sonnet-5-5": {in: 2, out: 10},
	"claude-sonnet-5":   {in: 2, out: 10},
	"claude-sonnet-4-6": {in: 3, out: 15},
	"claude-haiku-5-5":  {in: 0.10, out: 0.50, longAt: 100_000, longIn: 0.50, longOut: 2.50},
	"claude-haiku-4-5":  {in: 1, out: 5},
}

// mostExpensive prices models missing from the table, so a typo or a new
// model can only make a spend limit stricter, never looser.
var mostExpensive = func() price {
	best := price{}
	for _, p := range anthropicPrices {
		if p.in+p.out > best.in+best.out {
			best = p
		}
	}
	return best
}()

// KnownPrice reports whether the model has its own price.
func KnownPrice(model string) bool { _, ok := anthropicPrices[model]; return ok }

// CostMicros estimates a call's cost in micro-dollars. Only Anthropic costs
// money per token here; local and OpenAI-compatible models are counted as 0
// (their usage is still recorded).
func CostMicros(kind, model string, in, out int) int64 {
	if kind != "anthropic" {
		return 0
	}
	p, ok := anthropicPrices[model]
	if !ok {
		p = mostExpensive
	}
	pin, pout := p.in, p.out
	if p.longAt > 0 && in > p.longAt {
		pin, pout = p.longIn, p.longOut
	}
	// USD/Mtok × tokens = micro-dollars.
	return int64(float64(in)*pin + float64(out)*pout + 0.5)
}
