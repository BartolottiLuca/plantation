package species

import "time"

// Usage is what a draft used, over all its calls.
type Usage struct {
	InputTokens, OutputTokens int64
	// Unmetered is set when a request may have been answered and nobody heard what
	// it used, as when it timed out.
	Unmetered bool
}

// price is in dollars per million tokens, which is also millionths of a dollar
// per token.
type price struct{ input, output int64 }

// OpenAI's list prices, retrieved 2026-12-22.
var prices = map[string]price{
	"gpt-6-astra":   {input: 10, output: 50},
	"gpt-6.3-astra": {input: 8, output: 40},
	"gpt-6.2-sol":   {input: 2, output: 10},
}

func priceOf(model string) price {
	if p, ok := prices[model]; ok {
		return p
	}
	var dearest price
	for _, p := range prices {
		dearest = price{input: max(dearest.input, p.input), output: max(dearest.output, p.output)}
	}
	return dearest
}

// Priced reports whether the model's price is known. One that is not is counted
// at the dearest price that is.
func Priced(model string) bool {
	_, ok := prices[model]
	return ok
}

const (
	callsPerDraft = 2
	// mostInputTokens bounds a draft's input over both calls: a token is at least
	// a byte, and the second call sends the first one's answer back.
	mostInputTokens = 60_000
)

// Most is the most one draft can cost, in millionths of a dollar.
func Most(model string) int64 {
	p := priceOf(model)
	return mostInputTokens*p.input + callsPerDraft*maxOutputTokens*p.output
}

// Cost is what a draft cost at list price, in millionths of a dollar.
func Cost(model string, u Usage) int64 {
	if u.Unmetered {
		return Most(model)
	}
	p := priceOf(model)
	return min(Most(model), u.InputTokens*p.input+u.OutputTokens*p.output)
}

const (
	firstDays     = 30
	firstDrafts   = 10
	monthlyDrafts = 3
)

// Allowance is how many drafts a household may have between two moments.
type Allowance struct {
	Limit        int
	Since, Until time.Time
	First        bool // the household's first days, when it has most of its plants to add
}

// AllowanceAt is the allowance that holds at now for a household made at created.
func AllowanceAt(created, now time.Time, zone *time.Location) Allowance {
	first := created.Add(firstDays * 24 * time.Hour)
	if now.Before(first) {
		return Allowance{Limit: firstDrafts, Since: created, Until: first, First: true}
	}
	y, m, _ := now.In(zone).Date()
	month := time.Date(y, m, 1, 0, 0, 0, 0, zone)
	out := Allowance{Limit: monthlyDrafts, Since: month, Until: month.AddDate(0, 1, 0)}
	if out.Since.Before(first) {
		out.Since = first
	}
	return out
}

// MonthlyDrafts is what a household has each month after its first days.
func MonthlyDrafts() int { return monthlyDrafts }
