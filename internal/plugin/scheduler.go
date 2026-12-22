package plugin

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

const maxCandidateWeight = 1_000_000

type smoothWeightedState struct {
	current map[string]int64
}

func newSmoothWeightedState() *smoothWeightedState {
	return &smoothWeightedState{current: make(map[string]int64)}
}

func (a *App) pickSmoothWeighted(req SchedulerPickRequest, group string, priority int, candidates []SchedulerAuthCandidate) SchedulerAuthCandidate {
	if len(candidates) == 1 {
		return candidates[0]
	}
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	if provider == "" && len(req.Providers) > 0 {
		provider = strings.ToLower(strings.TrimSpace(strings.Join(req.Providers, ",")))
	}
	poolKey := fmt.Sprintf("%s|%s|%s|%d", provider, strings.ToLower(strings.TrimSpace(req.Model)), group, priority)

	a.schedulerMu.Lock()
	defer a.schedulerMu.Unlock()

	st := a.schedulerRR[poolKey]
	if st == nil {
		st = newSmoothWeightedState()
		a.schedulerRR[poolKey] = st
	}

	present := make(map[string]struct{}, len(candidates))
	var totalWeight int64
	bestIdx := 0
	var bestCurrent int64 = math.MinInt64

	for i, c := range candidates {
		present[c.ID] = struct{}{}
		w := candidateWeight(c)
		totalWeight += w
		cur := st.current[c.ID] + w
		st.current[c.ID] = cur
		if cur > bestCurrent {
			bestCurrent = cur
			bestIdx = i
		}
	}

	picked := candidates[bestIdx]
	st.current[picked.ID] -= totalWeight

	for id := range st.current {
		if _, ok := present[id]; !ok {
			delete(st.current, id)
		}
	}
	return picked
}

func pickHighestWeight(candidates []SchedulerAuthCandidate) SchedulerAuthCandidate {
	best := candidates[0]
	bestW := candidateWeight(best)
	for _, c := range candidates[1:] {
		if w := candidateWeight(c); w > bestW {
			best = c
			bestW = w
		}
	}
	return best
}

func normalizeCandidateStatus(status string) string {
	return strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(strings.TrimSpace(status)))
}

// candidateHardBlocked returns true only for permanently disabled/revoked credentials
// that must never be selected even as a recovery fallback.
func candidateHardBlocked(status string) bool {
	switch normalizeCandidateStatus(status) {
	case "disabled", "revoked":
		return true
	default:
		return false
	}
}

// candidateHealthy returns true when the candidate has no transient error/cooldown flag.
// Note: CPA keeps auth.Status == "error" after a single transient upstream 5xx until a
// subsequent request succeeds, so callers should prefer healthy candidates first and fall
// back to non-hard-blocked candidates CPA explicitly offered in req.Candidates.
func candidateHealthy(status string) bool {
	switch normalizeCandidateStatus(status) {
	case "disabled", "error", "expired", "revoked", "invalid", "unavailable",
		"cooldown", "cooling_down", "quota_exhausted", "exhausted", "blocked":
		return false
	default:
		return true
	}
}

func candidateWeight(c SchedulerAuthCandidate) int64 {
	if w, ok := parseWeight(c.Weight); ok {
		return clampWeight(w)
	}
	if c.Attributes != nil {
		if raw, exists := c.Attributes["weight"]; exists {
			if w, ok := parseWeight(raw); ok {
				return clampWeight(w)
			}
		}
	}
	if c.Metadata != nil {
		if raw, exists := c.Metadata["weight"]; exists {
			if w, ok := parseWeight(raw); ok {
				return clampWeight(w)
			}
		}
	}
	return 1
}

func clampWeight(w int64) int64 {
	if w <= 0 {
		return 0
	}
	if w > maxCandidateWeight {
		return maxCandidateWeight
	}
	return w
}

func parseWeight(raw any) (int64, bool) {
	switch v := raw.(type) {
	case nil:
		return 0, false
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return int64(math.Round(v)), true
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0, false
		}
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return int64(math.Round(f)), true
		}
		return 0, false
	default:
		return 0, false
	}
}

func candidateGroup(c SchedulerAuthCandidate) string {
	if c.Attributes != nil {
		if plan := strings.ToLower(strings.TrimSpace(c.Attributes["plan_type"])); plan != "" {
			return plan
		}
		if tier := strings.ToLower(strings.TrimSpace(c.Attributes["tier"])); tier != "" {
			return tier
		}
	}
	if c.Metadata != nil {
		if plan, ok := c.Metadata["plan_type"].(string); ok && strings.TrimSpace(plan) != "" {
			return strings.ToLower(strings.TrimSpace(plan))
		}
		if tier, ok := c.Metadata["tier"].(string); ok && strings.TrimSpace(tier) != "" {
			return strings.ToLower(strings.TrimSpace(tier))
		}
	}
	return "supported"
}

// candidateIdentifiers collects normalized exact identifiers (ID, email, label, name, filename)
// that can be matched against a token's allowed_accounts / blocked_accounts rules.
func candidateIdentifiers(c SchedulerAuthCandidate) []string {
	seen := make(map[string]struct{}, 8)
	vals := make([]string, 0, 8)
	add := func(raw string) {
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "" {
			return
		}
		if _, exists := seen[v]; exists {
			return
		}
		seen[v] = struct{}{}
		vals = append(vals, v)
	}

	add(c.ID)
	if c.Attributes != nil {
		for _, k := range []string{"email", "account", "name", "label", "filename"} {
			add(c.Attributes[k])
		}
	}
	if c.Metadata != nil {
		for _, k := range []string{"email", "account", "name", "label", "filename"} {
			if s, ok := c.Metadata[k].(string); ok {
				add(s)
			}
		}
		if idToken, ok := c.Metadata["id_token"].(map[string]any); ok {
			if s, ok := idToken["email"].(string); ok {
				add(s)
			}
			if claims, ok := idToken["claims"].(map[string]any); ok {
				if s, ok := claims["email"].(string); ok {
					add(s)
				}
			}
		}
	}
	return vals
}

// matchAccountPattern matches a normalized identifier against a rule pattern.
// Rules without '*' require exact normalized identity equality; rules containing '*'
// perform explicit wildcard matching so e.g. "alice@example.com" never matches "malice@example.com".
func matchAccountPattern(id, pattern string) bool {
	if !strings.Contains(pattern, "*") {
		return id == pattern
	}
	parts := strings.Split(pattern, "*")
	pos := 0
	for i, part := range parts {
		if part == "" {
			continue
		}
		if i == 0 {
			if !strings.HasPrefix(id, part) {
				return false
			}
			pos = len(part)
			continue
		}
		if i == len(parts)-1 && !strings.HasSuffix(pattern, "*") {
			return len(id)-pos >= len(part) && strings.HasSuffix(id[pos:], part)
		}
		idx := strings.Index(id[pos:], part)
		if idx < 0 {
			return false
		}
		pos += idx + len(part)
	}
	return true
}

func candidateMatchesAnyAccount(c SchedulerAuthCandidate, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	ids := candidateIdentifiers(c)
	for _, pat := range patterns {
		p := strings.ToLower(strings.TrimSpace(pat))
		if p == "" {
			continue
		}
		for _, id := range ids {
			if matchAccountPattern(id, p) {
				return true
			}
		}
	}
	return false
}
