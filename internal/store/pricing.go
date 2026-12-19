package store

import (
	"math"
	"regexp"
	"strings"
)

var trailingDateRe = regexp.MustCompile(`-\d{8}$`)

// DefaultModelPrices provides reasonable initial per-1M-token USD prices for common
// CPA upstream models so spend tracking works out of the box and can be edited anytime.
func DefaultModelPrices() []ModelPrice {
	return []ModelPrice{
		{Model: "gpt-5*", BillingMode: "tokens", InputPerMillion: 2.50, OutputPerMillion: 10.00, CacheReadPerMillion: 0.25, CacheWritePerMillion: 2.50},
		{Model: "gpt-4.1*", BillingMode: "tokens", InputPerMillion: 2.00, OutputPerMillion: 8.00, CacheReadPerMillion: 0.50, CacheWritePerMillion: 2.00},
		{Model: "codex*", BillingMode: "tokens", InputPerMillion: 2.50, OutputPerMillion: 10.00, CacheReadPerMillion: 0.25, CacheWritePerMillion: 2.50},
		{Model: "gpt-image*", BillingMode: "per_call", PerCallUSD: 0.08},
		{Model: "claude-opus*", BillingMode: "tokens", InputPerMillion: 15.00, OutputPerMillion: 75.00, CacheReadPerMillion: 1.50, CacheWritePerMillion: 18.75},
		{Model: "claude-sonnet*", BillingMode: "tokens", InputPerMillion: 3.00, OutputPerMillion: 15.00, CacheReadPerMillion: 0.30, CacheWritePerMillion: 3.75},
		{Model: "claude-haiku*", BillingMode: "tokens", InputPerMillion: 0.80, OutputPerMillion: 4.00, CacheReadPerMillion: 0.08, CacheWritePerMillion: 1.00},
		{Model: "gemini-2.5-pro*", BillingMode: "tokens", InputPerMillion: 1.25, OutputPerMillion: 10.00, CacheReadPerMillion: 0.3125, CacheWritePerMillion: 1.25},
		{Model: "gemini-2.5-flash*", BillingMode: "tokens", InputPerMillion: 0.30, OutputPerMillion: 2.50, CacheReadPerMillion: 0.075, CacheWritePerMillion: 0.30},
	}
}

// isCacheAdditiveModel returns true for Claude/Anthropic models where CPA reports
// input_tokens separately from cache_read_input_tokens and cache_creation_input_tokens.
// For OpenAI/Codex/Gemini models, cached_tokens is a subset already inside input_tokens.
func isCacheAdditiveModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(m, "claude") || strings.Contains(m, "anthropic")
}

// MatchModelPrice finds the best matching ModelPrice entry for a model name:
// 1. Exact case-insensitive match
// 2. Date-stripped match (e.g. claude-sonnet-4-20250514 -> claude-sonnet-4)
// 3. Longest prefix wildcard match (e.g. gpt-5.4-mini -> gpt-5*)
// 4. Catch-all "*"
func MatchModelPrice(prices []ModelPrice, model string) (ModelPrice, bool) {
	target := strings.ToLower(strings.TrimSpace(model))
	if target == "" || len(prices) == 0 {
		return ModelPrice{}, false
	}
	stripped := trailingDateRe.ReplaceAllString(target, "")

	// Pass 1: exact match
	for _, p := range prices {
		pm := strings.ToLower(strings.TrimSpace(p.Model))
		if pm == target {
			return p, true
		}
	}
	// Pass 2: date-stripped exact match
	if stripped != target {
		for _, p := range prices {
			pm := strings.ToLower(strings.TrimSpace(p.Model))
			if pm == stripped {
				return p, true
			}
		}
	}
	// Pass 3: longest wildcard prefix match
	var best ModelPrice
	bestLen := -1
	for _, p := range prices {
		pm := strings.ToLower(strings.TrimSpace(p.Model))
		if !strings.HasSuffix(pm, "*") {
			continue
		}
		prefix := strings.TrimSuffix(pm, "*")
		if strings.HasPrefix(target, prefix) && len(prefix) > bestLen {
			best = p
			bestLen = len(prefix)
		}
	}
	if bestLen >= 0 {
		return best, true
	}
	return ModelPrice{}, false
}

// ComputeUsageCostMicroUSD calculates the exact cost in micro-USD and normalized token split
// using model for both price lookup and provider cache semantics.
func ComputeUsageCostMicroUSD(prices []ModelPrice, model string, detail UsageDetail) (costMicroUSD int64, regularInput int64, output int64, cacheRead int64, cacheWrite int64) {
	return ComputeUsageCostWithSemantics(prices, model, model, detail)
}

// ComputeUsageCostWithSemantics separates price-table rule matching (priceModel) from
// provider cache-accounting semantics (semanticModel), and honors explicit $0 cache rates.
func ComputeUsageCostWithSemantics(prices []ModelPrice, priceModel, semanticModel string, detail UsageDetail) (costMicroUSD int64, regularInput int64, output int64, cacheRead int64, cacheWrite int64) {
	output = detail.OutputTokens
	if output < 0 {
		output = 0
	}
	cacheRead = detail.CacheReadTokens
	if cacheRead <= 0 {
		cacheRead = detail.CachedTokens
	}
	if cacheRead < 0 {
		cacheRead = 0
	}
	cacheWrite = detail.CacheCreationTokens
	if cacheWrite < 0 {
		cacheWrite = 0
	}
	rawInput := detail.InputTokens
	if rawInput < 0 {
		rawInput = 0
	}

	effectiveSemantic := strings.TrimSpace(semanticModel)
	if effectiveSemantic == "" {
		effectiveSemantic = priceModel
	}
	if isCacheAdditiveModel(effectiveSemantic) {
		regularInput = rawInput
	} else {
		if cacheRead > rawInput {
			cacheRead = rawInput
		}
		regularInput = rawInput - cacheRead
	}

	price, ok := MatchModelPrice(prices, priceModel)
	if !ok {
		return 0, regularInput, output, cacheRead, cacheWrite
	}

	if strings.EqualFold(price.BillingMode, "per_call") {
		if price.PerCallUSD <= 0 {
			return 0, regularInput, output, cacheRead, cacheWrite
		}
		return USDToMicroUSD(price.PerCallUSD), regularInput, output, cacheRead, cacheWrite
	}

	inPrice := math.Max(0, price.InputPerMillion)
	outPrice := math.Max(0, price.OutputPerMillion)
	cacheReadPrice := math.Max(0, price.CacheReadPerMillion)
	cacheWritePrice := math.Max(0, price.CacheWritePerMillion)

	// Micro-USD for N tokens at P USD/1M tokens is N * P (1 USD = 1e6 micro-USD).
	cost := float64(regularInput)*inPrice +
		float64(output)*outPrice +
		float64(cacheRead)*cacheReadPrice +
		float64(cacheWrite)*cacheWritePrice
	if math.IsNaN(cost) || math.IsInf(cost, 0) || cost <= 0 {
		return 0, regularInput, output, cacheRead, cacheWrite
	}
	return int64(math.Round(cost)), regularInput, output, cacheRead, cacheWrite
}
