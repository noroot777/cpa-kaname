package store

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// AuthDecision captures the outcome of authenticating a downstream client request.
type AuthDecision struct {
	Known            bool
	Allowed          bool
	TokenID          string
	TokenName        string
	Principal        string
	RequestedModel   string
	ResolvedProvider string
	ResolvedModel    string
	CredentialGroup  string
	AllowedAccounts  []string
	BlockedAccounts  []string
	ModelList        bool
	RateLimited      bool
	QuotaExceeded    bool
	Reason           string
}

func (s *Store) backfillPlainKey(tokenID, expectedHash, plain string) {
	trimmed := strings.TrimSpace(plain)
	if trimmed == "" {
		return
	}
	s.mu.Lock()
	if tok, ok := s.tokens[tokenID]; ok && tok.KeyHash == expectedHash && tok.PlainKey == "" {
		tok.PlainKey = trimmed
		tok.KeyPreview = PreviewKey(tok.PlainKey)
		s.dirtyGen++
	}
	s.mu.Unlock()
}

// OwnsTokenID reports whether tokenID belongs to an active configured store.
func (s *Store) OwnsTokenID(tokenID string) bool {
	id := strings.TrimSpace(tokenID)
	if id == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.enabled || len(s.tokens) == 0 {
		return false
	}
	_, ok := s.tokens[id]
	return ok
}

// OwnsRequestKey reports whether the request headers carry a key managed by this plugin.
func (s *Store) OwnsRequestKey(headers http.Header) bool {
	raw := ExtractAPIKey(headers, nil)
	if raw == "" {
		return false
	}
	hash, err := HashKey(raw)
	if err != nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.enabled || len(s.tokens) == 0 {
		return false
	}
	_, ok := s.tokensByHash[hash]
	return ok
}

// TokenScopeByID looks up a token's account/group scope by authenticated token ID.
func (s *Store) TokenScopeByID(tokenID string) (id, group string, allowedAccounts, blockedAccounts []string, ok bool) {
	trimmed := strings.TrimSpace(tokenID)
	if trimmed == "" {
		return "", "", nil, nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.enabled || len(s.tokens) == 0 {
		return "", "", nil, nil, false
	}
	tok, exists := s.tokens[trimmed]
	if !exists {
		return "", "", nil, nil, false
	}
	return tok.ID, tok.CredentialGroup, cloneStrings(tok.AllowedAccounts), cloneStrings(tok.BlockedAccounts), true
}

// TokenScopeByHeader looks up a token's account/group scope from request headers.
func (s *Store) TokenScopeByHeader(headers http.Header) (tokenID, group string, allowedAccounts, blockedAccounts []string, ok bool) {
	raw := ExtractAPIKey(headers, nil)
	if raw == "" {
		return "", "", nil, nil, false
	}
	hash, err := HashKey(raw)
	if err != nil {
		return "", "", nil, nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.enabled || len(s.tokens) == 0 {
		return "", "", nil, nil, false
	}
	tok, exists := s.tokensByHash[hash]
	if !exists {
		return "", "", nil, nil, false
	}
	return tok.ID, tok.CredentialGroup, cloneStrings(tok.AllowedAccounts), cloneStrings(tok.BlockedAccounts), true
}

// Authenticate validates a downstream API request against key status, model scope, RPM, and weekly quota.
// When no tokens are configured in this plugin, or when the request carries no key or an unknown key,
// Known=false and Allowed=false are returned immediately so CPA falls through cleanly to other providers / native auth.
func (s *Store) Authenticate(method, path string, headers http.Header, query url.Values, body []byte) AuthDecision {
	rawKey := ExtractAPIKey(headers, query)
	if rawKey == "" {
		return AuthDecision{Known: false, Reason: "no_key"}
	}
	hash, err := HashKey(rawKey)
	if err != nil {
		return AuthDecision{Known: false, Reason: "invalid_key"}
	}

	now := s.now()
	s.mu.RLock()
	if !s.enabled || len(s.tokens) == 0 {
		s.mu.RUnlock()
		return AuthDecision{Known: false, Reason: "no_tokens_configured"}
	}
	tok, exists := s.tokensByHash[hash]
	if !exists {
		s.mu.RUnlock()
		return AuthDecision{Known: false, Reason: "unknown_key"}
	}
	tokCopy := cloneToken(*tok)
	quota := s.buildQuotaViewLocked(tok, now)
	s.mu.RUnlock()

	if tokCopy.PlainKey == "" {
		s.backfillPlainKey(tokCopy.ID, hash, rawKey)
	}

	if tokCopy.Status != TokenStatusActive {
		return AuthDecision{Known: true, Allowed: false, TokenID: tokCopy.ID, Reason: "token_disabled"}
	}

	if isModelsListRequest(method, path) {
		if !tokCopy.AllowModelsEndpoint {
			return AuthDecision{Known: true, Allowed: false, TokenID: tokCopy.ID, ModelList: true, Reason: "models_endpoint_denied"}
		}
		return AuthDecision{
			Known:           true,
			Allowed:         true,
			TokenID:         tokCopy.ID,
			TokenName:       tokCopy.Name,
			Principal:       tokCopy.ID,
			ModelList:       true,
			CredentialGroup: tokCopy.CredentialGroup,
		}
	}

	if quota.RemainingMicroUSD != nil && *quota.RemainingMicroUSD <= 0 {
		return AuthDecision{
			Known:         true,
			Allowed:       false,
			TokenID:       tokCopy.ID,
			QuotaExceeded: true,
			Reason:        "weekly_quota_exceeded",
		}
	}

	requestedModel := extractModelFromRequest(path, body)
	if requestedModel != "" && !isModelAllowed(tokCopy, requestedModel) {
		return AuthDecision{
			Known:          true,
			Allowed:        false,
			TokenID:        tokCopy.ID,
			RequestedModel: requestedModel,
			Reason:         "model_not_allowed",
		}
	}

	if tokCopy.RPM > 0 && !s.limiter.Allow(tokCopy.ID, tokCopy.RPM) {
		return AuthDecision{
			Known:       true,
			Allowed:     false,
			TokenID:     tokCopy.ID,
			RateLimited: true,
			Reason:      "rpm_exceeded",
		}
	}

	decision := AuthDecision{
		Known:           true,
		Allowed:         true,
		TokenID:         tokCopy.ID,
		TokenName:       tokCopy.Name,
		Principal:       tokCopy.ID,
		RequestedModel:  requestedModel,
		CredentialGroup: tokCopy.CredentialGroup,
		AllowedAccounts: tokCopy.AllowedAccounts,
		BlockedAccounts: tokCopy.BlockedAccounts,
	}

	if target, ok := s.pickAliasTarget(requestedModel, true); ok {
		decision.ResolvedProvider = target.Provider
		decision.ResolvedModel = target.TargetModel
		if decision.CredentialGroup == "" && target.Group != "" {
			decision.CredentialGroup = target.Group
		}
	}
	return decision
}

// RouteModel resolves an explicit alias mapping when configured. Returns ok=false for normal
// pass-through models so CPA's native router handles every model automatically.
func (s *Store) RouteModel(headers http.Header, query url.Values, requestedModel string) (AliasTarget, string, bool) {
	rawKey := ExtractAPIKey(headers, query)
	if rawKey == "" {
		return AliasTarget{}, "", false
	}
	hash, err := HashKey(rawKey)
	if err != nil {
		return AliasTarget{}, "", false
	}
	s.mu.RLock()
	if !s.enabled || len(s.tokens) == 0 {
		s.mu.RUnlock()
		return AliasTarget{}, "", false
	}
	tok, exists := s.tokensByHash[hash]
	if !exists {
		s.mu.RUnlock()
		return AliasTarget{}, "", false
	}
	tokID := tok.ID
	s.mu.RUnlock()

	target, ok := s.pickAliasTarget(requestedModel, true)
	if !ok {
		return AliasTarget{}, "", false
	}
	return target, tokID, true
}

func (s *Store) pickAliasTarget(requestedModel string, advanceRR bool) (AliasTarget, bool) {
	req := strings.ToLower(strings.TrimSpace(requestedModel))
	if req == "" {
		return AliasTarget{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.settings.Aliases {
		if strings.ToLower(strings.TrimSpace(a.Alias)) != req || len(a.Targets) == 0 {
			continue
		}
		if strings.EqualFold(a.Dispatch, "round-robin") && len(a.Targets) > 1 {
			idx := s.rrCounters[req] % len(a.Targets)
			if advanceRR {
				s.rrCounters[req] = (idx + 1) % len(a.Targets)
			}
			return a.Targets[idx], true
		}
		return a.Targets[0], true
	}
	return AliasTarget{}, false
}

func isModelsListRequest(method, path string) bool {
	if !strings.EqualFold(strings.TrimSpace(method), http.MethodGet) {
		return false
	}
	clean := strings.TrimRight(strings.ToLower(strings.TrimSpace(path)), "/")
	return clean == "/v1/models" || clean == "/v1beta/models" || strings.HasSuffix(clean, "/models")
}

func isModelAllowed(tok TokenRecord, requestedModel string) bool {
	for _, pat := range tok.BlockedModels {
		if MatchesModelPattern(requestedModel, pat) {
			return false
		}
	}
	if len(tok.AllowedModels) == 0 {
		return true
	}
	for _, pat := range tok.AllowedModels {
		if MatchesModelPattern(requestedModel, pat) {
			return true
		}
	}
	return false
}

func extractModelFromRequest(path string, body []byte) string {
	if len(body) > 0 && json.Valid(body) {
		var payload struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(body, &payload); err == nil && strings.TrimSpace(payload.Model) != "" {
			return strings.TrimSpace(payload.Model)
		}
	}
	lower := strings.ToLower(path)
	if idx := strings.Index(lower, "/models/"); idx >= 0 {
		rest := path[idx+len("/models/"):]
		if colon := strings.IndexByte(rest, ':'); colon > 0 {
			return strings.TrimSpace(rest[:colon])
		}
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			return strings.TrimSpace(rest[:slash])
		}
		return strings.TrimSpace(rest)
	}
	return ""
}
