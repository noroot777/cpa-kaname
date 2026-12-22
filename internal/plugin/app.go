package plugin

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"cpa-kaname/internal/plugin/web"
	"cpa-kaname/internal/store"
)

type App struct {
	store       *store.Store
	schedulerMu sync.Mutex
	schedulerRR map[string]*smoothWeightedState
}

func NewApp() *App {
	st := store.NewStore()
	return &App{
		store:       st,
		schedulerRR: make(map[string]*smoothWeightedState),
	}
}

func (a *App) Store() *store.Store {
	return a.store
}

func (a *App) HandleMethod(method string, request []byte) ([]byte, error) {
	return safePluginCall(func() ([]byte, error) {
		return a.handleMethod(method, request)
	})
}

func (a *App) handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case MethodPluginRegister, MethodPluginReconfigure:
		if err := a.configure(request); err != nil {
			return nil, err
		}
		return OKEnvelope(a.registration())
	case MethodFrontendAuthIdentifier:
		return OKEnvelope(IdentifierResponse{Identifier: PluginID})
	case MethodFrontendAuthAuthenticate:
		return a.authenticate(request)
	case MethodModelRoute:
		return a.routeModel(request)
	case MethodSchedulerPick:
		return a.pickScheduler(request)
	case MethodResponseInterceptAfter:
		return a.interceptResponse(request)
	case MethodUsageHandle:
		return a.handleUsage(request)
	case MethodManagementRegister:
		return OKEnvelope(a.managementRegistration())
	case MethodManagementHandle:
		return a.handleManagement(request)
	default:
		return ErrorEnvelope("unknown_method", "unknown method: "+method, http.StatusNotFound), nil
	}
}

func safePluginCall(call func() ([]byte, error)) (response []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			response = nil
			err = errors.New("plugin panic recovered")
		}
	}()
	return call()
}

func (a *App) configure(raw []byte) error {
	var req LifecycleRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return err
		}
	}
	cfg, err := store.DecodePluginConfig(req.ConfigYAML)
	if err != nil {
		return err
	}
	if err := a.store.Configure(cfg); err != nil {
		return err
	}
	a.clearSchedulerState()
	a.store.StartFlusher()
	return nil
}

func (a *App) Shutdown() {
	a.store.StopFlusher()
}

func (a *App) clearSchedulerState() {
	a.schedulerMu.Lock()
	a.schedulerRR = make(map[string]*smoothWeightedState)
	a.schedulerMu.Unlock()
}

func (a *App) registration() Registration {
	return Registration{
		SchemaVersion: SchemaVersion,
		Metadata: Metadata{
			Name:             PluginName,
			Version:          Version,
			Author:           "noroot777",
			GitHubRepository: "https://github.com/noroot777/cpa-kaname",
			ConfigFields: []ConfigField{
				{Name: "enabled", Type: "boolean", Description: "Enable or disable the plugin."},
				{Name: "state_file", Type: "string", Description: "Path to the JSON state file for tokens, weekly quotas, and usage time series."},
				{Name: "base_weekly_usd", Type: "number", Description: "Default 1x weekly USD allowance on first start."},
				{Name: "global_weighted_round_robin", Type: "boolean", Description: "Enable global smooth weighted round-robin across eligible upstream credentials."},
			},
		},
		Capabilities: Capabilities{
			FrontendAuthProvider:          true,
			FrontendAuthProviderExclusive: false,
			ModelRouter:                   true,
			Scheduler:                     true,
			ResponseInterceptor:           true,
			UsagePlugin:                   true,
			ManagementAPI:                 true,
		},
	}
}

func (a *App) authenticate(raw []byte) ([]byte, error) {
	var req FrontendAuthRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	decision := a.store.Authenticate(req.Method, req.Path, req.Headers, req.Query, req.Body)
	if !decision.Known || !decision.Allowed {
		return OKEnvelope(FrontendAuthResponse{Authenticated: false})
	}
	meta := map[string]string{
		"provider":        PluginID,
		"key_id":          decision.TokenID,
		"requested_model": decision.RequestedModel,
	}
	if decision.CredentialGroup != "" {
		meta["group"] = decision.CredentialGroup
	}
	if decision.ResolvedProvider != "" {
		meta["target_provider"] = decision.ResolvedProvider
		meta["target_model"] = decision.ResolvedModel
	}
	return OKEnvelope(FrontendAuthResponse{
		Authenticated: true,
		Principal:     decision.Principal,
		Metadata:      meta,
	})
}

func (a *App) resolveOwnedTokenScope(headers http.Header, metadata map[string]any) (tokenID, group string, allowedAccounts, blockedAccounts []string, owns bool) {
	if metadata != nil {
		if prov, _ := metadata["provider"].(string); prov == PluginID {
			if keyID, _ := metadata["key_id"].(string); strings.TrimSpace(keyID) != "" {
				return a.store.TokenScopeByID(keyID)
			}
		}
	}
	return a.store.TokenScopeByHeader(headers)
}

func (a *App) ownsRequest(headers http.Header, metadata map[string]any) bool {
	if metadata != nil {
		if prov, _ := metadata["provider"].(string); prov == PluginID {
			if keyID, _ := metadata["key_id"].(string); strings.TrimSpace(keyID) != "" {
				return a.store.OwnsTokenID(keyID)
			}
		}
	}
	return a.store.OwnsRequestKey(headers)
}

func (a *App) routeModel(raw []byte) ([]byte, error) {
	var req ModelRouteRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	// Reuse the alias target already selected during authenticate when available
	// so concurrent round-robin requests keep provider/model/group consistent.
	if req.Metadata != nil {
		if prov, _ := req.Metadata["provider"].(string); prov == PluginID {
			keyID, _ := req.Metadata["key_id"].(string)
			targetProv, _ := req.Metadata["target_provider"].(string)
			targetModel, _ := req.Metadata["target_model"].(string)
			if strings.TrimSpace(keyID) != "" && strings.TrimSpace(targetProv) != "" && strings.TrimSpace(targetModel) != "" && a.store.OwnsTokenID(keyID) {
				return OKEnvelope(ModelRouteResponse{
					Handled:     true,
					TargetKind:  "provider",
					Target:      resolveProviderKey(targetProv, req.AvailableProviders),
					TargetModel: targetModel,
					Reason:      PluginID + ":" + keyID,
				})
			}
		}
	}
	target, tokID, ok := a.store.RouteModel(req.Headers, req.Query, req.RequestedModel)
	if !ok {
		return OKEnvelope(ModelRouteResponse{Handled: false})
	}
	return OKEnvelope(ModelRouteResponse{
		Handled:     true,
		TargetKind:  "provider",
		Target:      resolveProviderKey(target.Provider, req.AvailableProviders),
		TargetModel: target.TargetModel,
		Reason:      PluginID + ":" + tokID,
	})
}

func resolveProviderKey(provider string, available []string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" || len(available) == 0 {
		return p
	}
	for _, candidate := range []string{p, "openai-compatible-" + p} {
		for _, avail := range available {
			if strings.EqualFold(candidate, avail) {
				return candidate
			}
		}
	}
	return p
}

func (a *App) pickScheduler(raw []byte) ([]byte, error) {
	var req SchedulerPickRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	_, group, allowedAccounts, blockedAccounts, owns := a.resolveOwnedTokenScope(http.Header(req.Options.Headers), req.Options.Metadata)
	if !owns {
		// Never interfere with CPA's native api-keys or other plugins.
		return OKEnvelope(SchedulerPickResponse{Handled: false})
	}
	if len(req.Candidates) == 0 {
		return OKEnvelope(SchedulerPickResponse{Handled: false})
	}

	// If metadata carried a group (e.g. from alias target) and token didn't pin one, honor it.
	if group == "" && req.Options.Metadata != nil {
		if rawGroup, ok := req.Options.Metadata["group"].(string); ok {
			group = strings.ToLower(strings.TrimSpace(rawGroup))
		}
	}

	globalWRR := a.store.GlobalWeightedRoundRobin()
	hasScopeConstraint := group != "" || len(allowedAccounts) > 0 || len(blockedAccounts) > 0
	if !globalWRR && !hasScopeConstraint {
		// Global weighted round-robin is disabled and token has no scope restrictions:
		// defer candidate selection to CPA's native scheduler.
		return OKEnvelope(SchedulerPickResponse{Handled: false})
	}

	healthy := make([]SchedulerAuthCandidate, 0, len(req.Candidates))
	recoverable := make([]SchedulerAuthCandidate, 0, len(req.Candidates))
	scopeMatched := 0
	for _, c := range req.Candidates {
		if candidateHardBlocked(c.Status) {
			continue
		}
		if len(allowedAccounts) > 0 && !candidateMatchesAnyAccount(c, allowedAccounts) {
			continue
		}
		if len(blockedAccounts) > 0 && candidateMatchesAnyAccount(c, blockedAccounts) {
			continue
		}
		if group != "" && !strings.EqualFold(candidateGroup(c), group) {
			continue
		}
		scopeMatched++
		// Enforce positive weight BEFORE pool partitioning so a zero/negative-weight
		// healthy candidate never blocks fallback to a positive-weight recoverable candidate.
		if candidateWeight(c) <= 0 {
			continue
		}
		if candidateHealthy(c.Status) {
			healthy = append(healthy, c)
		} else {
			recoverable = append(recoverable, c)
		}
	}
	if scopeMatched == 0 {
		return ErrorEnvelope("auth_not_found", "cpa-kaname: no usable upstream account matches token scope", http.StatusServiceUnavailable), nil
	}
	matched := healthy
	if len(matched) == 0 {
		// Fall back to transient-error/non-disabled candidates that CPA itself offered
		// so a single upstream 5xx never deadlocks an account in sticky "error" status.
		matched = recoverable
	}
	if len(matched) == 0 {
		return ErrorEnvelope("auth_not_found", "cpa-kaname: matched credentials have non-positive weight", http.StatusServiceUnavailable), nil
	}

	maxPriority := 0
	prioritySet := false
	weighted := make([]SchedulerAuthCandidate, 0, len(matched))
	for _, c := range matched {
		if !prioritySet || c.Priority > maxPriority {
			maxPriority = c.Priority
			prioritySet = true
			weighted = weighted[:0]
		}
		if c.Priority == maxPriority {
			weighted = append(weighted, c)
		}
	}

	var picked SchedulerAuthCandidate
	if globalWRR {
		picked = a.pickSmoothWeighted(req, group, maxPriority, weighted)
	} else {
		// Scope-constrained token with global WRR disabled: select deterministically
		// by highest weight within the highest-priority scoped pool.
		picked = pickHighestWeight(weighted)
	}
	return OKEnvelope(SchedulerPickResponse{Handled: true, AuthID: picked.ID})
}

func (a *App) interceptResponse(raw []byte) ([]byte, error) {
	var req ResponseInterceptRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if req.Stream || len(req.Body) == 0 || req.RequestedModel == "" || strings.EqualFold(req.RequestedModel, req.Model) {
		return OKEnvelope(ResponseInterceptResponse{})
	}
	if !a.ownsRequest(req.RequestHeaders, req.Metadata) {
		return OKEnvelope(ResponseInterceptResponse{})
	}
	var payload map[string]any
	if err := json.Unmarshal(req.Body, &payload); err != nil {
		return OKEnvelope(ResponseInterceptResponse{})
	}
	if _, ok := payload["model"]; !ok {
		return OKEnvelope(ResponseInterceptResponse{})
	}
	payload["model"] = req.RequestedModel
	rewritten, err := json.Marshal(payload)
	if err != nil {
		return OKEnvelope(ResponseInterceptResponse{})
	}
	return OKEnvelope(ResponseInterceptResponse{Body: rewritten})
}

func (a *App) handleUsage(raw []byte) ([]byte, error) {
	var req UsageHandleRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return OKEnvelope(UsageHandleResponse{})
	}
	a.store.RecordUsage(req.APIKey, req.Alias, req.Model, req.Failed, store.UsageDetail{
		InputTokens:         req.Detail.InputTokens,
		OutputTokens:        req.Detail.OutputTokens,
		ReasoningTokens:     req.Detail.ReasoningTokens,
		CachedTokens:        req.Detail.CachedTokens,
		CacheReadTokens:     req.Detail.CacheReadTokens,
		CacheCreationTokens: req.Detail.CacheCreationTokens,
		TotalTokens:         req.Detail.TotalTokens,
	})
	return OKEnvelope(UsageHandleResponse{})
}

func (a *App) managementRegistration() ManagementRegistrationResponse {
	base := "/plugins/" + PluginID
	return ManagementRegistrationResponse{
		Routes: []ManagementRoute{
			{Method: http.MethodGet, Path: base + "/status", Description: "Plugin runtime status and weekly summary."},
			{Method: http.MethodGet, Path: base + "/tokens", Description: "List all managed tokens with weekly quota and usage."},
			{Method: http.MethodPost, Path: base + "/tokens", Description: "Create a managed token."},
			{Method: http.MethodPatch, Path: base + "/tokens", Description: "Update a managed token and quota multiplier."},
			{Method: http.MethodDelete, Path: base + "/tokens", Description: "Delete a managed token."},
			{Method: http.MethodPost, Path: base + "/tokens/rotate", Description: "Rotate a managed token secret key."},
			{Method: http.MethodPost, Path: base + "/tokens/reset-rpm", Description: "Reset a token's in-memory RPM counter."},
			{Method: http.MethodGet, Path: base + "/tokens/detail", Description: "Detailed weekly quota and per-model costs for one token."},
			{Method: http.MethodPost, Path: base + "/personal-usage", Description: "Look up weekly quota and usage activity for one token by its secret key."},
			{Method: http.MethodGet, Path: base + "/usage", Description: "Time-series token usage report across tokens or for one token."},
			{Method: http.MethodGet, Path: base + "/settings", Description: "Read global weekly quota base, scheduling, and model price table."},
			{Method: http.MethodPut, Path: base + "/settings", Description: "Save global weekly quota base, scheduling, and model price table."},
			{Method: http.MethodPost, Path: base + "/import-legacy", Description: "Import keys and usage from cpa-key-policy-state.json."},
		},
		Resources: []ResourceRoute{
			{Path: web.IndexPath, Menu: "Kaname", Description: "Token quota, usage analytics, and model pricing console."},
		},
	}
}

func (a *App) handleManagement(raw []byte) ([]byte, error) {
	var req ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	path := strings.TrimRight(req.Path, "/")

	// Unauthenticated resource route: strictly serves static embedded assets only.
	resourcePrefix := "/v0/resource/plugins/" + PluginID
	if req.Method == http.MethodGet && strings.HasPrefix(path, resourcePrefix) {
		rel := strings.TrimPrefix(path, resourcePrefix)
		status, headers, body := web.Serve(rel)
		return OKEnvelope(ManagementResponse{StatusCode: status, Headers: headers, Body: body})
	}

	base := "/v0/management/plugins/" + PluginID
	if strings.HasPrefix(path, "/v8/management/plugins/"+PluginID) {
		path = "/v0" + strings.TrimPrefix(path, "/v8")
	}
	switch {
	case req.Method == http.MethodGet && path == base+"/status":
		return OKEnvelope(jsonResp(http.StatusOK, a.store.StatusSummary()))
	case req.Method == http.MethodGet && path == base+"/tokens":
		tokens, settings := a.store.ListQuotas()
		return OKEnvelope(jsonResp(http.StatusOK, map[string]any{
			"data":           tokens,
			"base_micro_usd": settings.BaseMicroUSD,
			"timezone":       settings.Timezone,
		}))
	case req.Method == http.MethodPost && path == base+"/tokens":
		return OKEnvelope(a.createToken(req.Body))
	case req.Method == http.MethodPatch && path == base+"/tokens":
		return OKEnvelope(a.updateToken(req.Body))
	case req.Method == http.MethodDelete && path == base+"/tokens":
		return OKEnvelope(a.deleteToken(idFromReq(req.Query, req.Body)))
	case req.Method == http.MethodPost && path == base+"/tokens/rotate":
		return OKEnvelope(a.rotateToken(idFromReq(req.Query, req.Body)))
	case req.Method == http.MethodPost && path == base+"/tokens/reset-rpm":
		return OKEnvelope(a.resetRPM(idFromReq(req.Query, req.Body)))
	case req.Method == http.MethodGet && path == base+"/tokens/detail":
		return OKEnvelope(a.tokenDetail(idFromReq(req.Query, req.Body)))
	case req.Method == http.MethodPost && path == base+"/personal-usage":
		return OKEnvelope(a.handlePersonalUsage(req.Body, req.Query))
	case req.Method == http.MethodGet && path == base+"/usage":
		return OKEnvelope(a.queryUsage(req.Query))
	case req.Method == http.MethodGet && path == base+"/settings":
		return OKEnvelope(jsonResp(http.StatusOK, a.store.Settings()))
	case req.Method == http.MethodPut && path == base+"/settings":
		return OKEnvelope(a.updateSettings(req.Body))
	case req.Method == http.MethodPost && path == base+"/import-legacy":
		return OKEnvelope(a.importLegacy(req.Body))
	default:
		return OKEnvelope(jsonErr(http.StatusNotFound, "not_found", "unknown management route"))
	}
}

func (a *App) handlePersonalUsage(body []byte, query url.Values) ManagementResponse {
	var payload struct {
		TokenKey string `json:"token_key"`
		Hours    int64  `json:"hours"`
		StartTS  int64  `json:"start_ts"`
		EndTS    int64  `json:"end_ts"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			return jsonErr(http.StatusBadRequest, "invalid_json", err.Error())
		}
	}
	secret := strings.TrimSpace(payload.TokenKey)
	if secret == "" {
		return jsonErr(http.StatusBadRequest, "invalid_key", "missing token_key")
	}
	detail, tokID, err := a.store.PersonalDetailBySecret(secret)
	if err != nil {
		return jsonErr(http.StatusNotFound, "invalid_key", "invalid or unknown token key")
	}
	hours := int64(2)
	if payload.Hours >= 1 && payload.Hours <= 168 {
		hours = payload.Hours
	} else if query != nil {
		if h, parseErr := strconv.ParseInt(strings.TrimSpace(query.Get("hours")), 10, 64); parseErr == nil && h >= 1 && h <= 168 {
			hours = h
		}
	}
	endTS := payload.EndTS
	startTS := payload.StartTS
	if query != nil {
		if endTS <= 0 {
			if v, e := strconv.ParseInt(query.Get("end_ts"), 10, 64); e == nil && v > 0 {
				endTS = v
			}
		}
		if startTS <= 0 {
			if v, e := strconv.ParseInt(query.Get("start_ts"), 10, 64); e == nil && v > 0 {
				startTS = v
			}
		}
	}
	if startTS <= 0 {
		nowRes := a.store.QueryUsage(tokID, 0, 0)
		if endTS <= 0 {
			endTS = nowRes.EndTS
		}
		startTS = endTS - hours*3600
	}
	activity := a.store.QueryUsage(tokID, startTS, endTS)
	return jsonResp(http.StatusOK, map[string]any{
		"detail":   detail,
		"activity": activity,
	})
}

func (a *App) createToken(body []byte) ManagementResponse {
	var in store.CreateTokenInput
	if err := json.Unmarshal(body, &in); err != nil {
		return jsonErr(http.StatusBadRequest, "invalid_json", err.Error())
	}
	view, plain, err := a.store.CreateToken(in)
	if err != nil {
		return mapStoreErr(err)
	}
	return jsonResp(http.StatusCreated, map[string]any{
		"token":     view,
		"plain_key": plain,
	})
}

func (a *App) updateToken(body []byte) ManagementResponse {
	var in store.UpdateTokenInput
	if err := json.Unmarshal(body, &in); err != nil {
		return jsonErr(http.StatusBadRequest, "invalid_json", err.Error())
	}
	view, err := a.store.UpdateToken(in)
	if err != nil {
		return mapStoreErr(err)
	}
	return jsonResp(http.StatusOK, map[string]any{"token": view})
}

func (a *App) deleteToken(id string) ManagementResponse {
	if err := a.store.DeleteToken(id); err != nil {
		return mapStoreErr(err)
	}
	return jsonResp(http.StatusOK, map[string]any{"deleted": true, "id": strings.TrimSpace(id)})
}

func (a *App) rotateToken(id string) ManagementResponse {
	view, plain, err := a.store.RotateToken(id)
	if err != nil {
		return mapStoreErr(err)
	}
	return jsonResp(http.StatusOK, map[string]any{
		"token":     view,
		"plain_key": plain,
	})
}

func (a *App) resetRPM(id string) ManagementResponse {
	if err := a.store.ResetRPM(id); err != nil {
		return mapStoreErr(err)
	}
	return jsonResp(http.StatusOK, map[string]any{"reset": true, "id": strings.TrimSpace(id)})
}

func (a *App) tokenDetail(id string) ManagementResponse {
	detail, err := a.store.TokenDetail(id)
	if err != nil {
		return mapStoreErr(err)
	}
	return jsonResp(http.StatusOK, detail)
}

func (a *App) queryUsage(query url.Values) ManagementResponse {
	var tokenID string
	var startTS, endTS int64
	if query != nil {
		tokenID = strings.TrimSpace(query.Get("token_id"))
		if v, err := strconv.ParseInt(strings.TrimSpace(query.Get("start_ts")), 10, 64); err == nil {
			startTS = v
		}
		if v, err := strconv.ParseInt(strings.TrimSpace(query.Get("end_ts")), 10, 64); err == nil {
			endTS = v
		}
	}
	return jsonResp(http.StatusOK, a.store.QueryUsage(tokenID, startTS, endTS))
}

func (a *App) updateSettings(body []byte) ManagementResponse {
	var payload struct {
		store.BillingSettings
		ExpectedRevision *int `json:"expected_revision,omitempty"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return jsonErr(http.StatusBadRequest, "invalid_json", err.Error())
	}
	saved, err := a.store.UpdateSettings(payload.BillingSettings, payload.ExpectedRevision)
	if err != nil {
		return mapStoreErr(err)
	}
	a.clearSchedulerState()
	return jsonResp(http.StatusOK, saved)
}

func (a *App) importLegacy(body []byte) ManagementResponse {
	var opts store.LegacyImportOptions
	if err := json.Unmarshal(body, &opts); err != nil {
		return jsonErr(http.StatusBadRequest, "invalid_json", err.Error())
	}
	res, err := a.store.ImportLegacyPolicyState(opts)
	if err != nil {
		return mapStoreErr(err)
	}
	return jsonResp(http.StatusOK, res)
}

func idFromReq(query url.Values, body []byte) string {
	if query != nil {
		if id := strings.TrimSpace(query.Get("id")); id != "" {
			return id
		}
	}
	if len(body) > 0 {
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &p); err == nil {
			return strings.TrimSpace(p.ID)
		}
	}
	return ""
}

func mapStoreErr(err error) ManagementResponse {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return jsonErr(http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, store.ErrRevisionConflict):
		return jsonErr(http.StatusConflict, "revision_conflict", err.Error())
	case errors.Is(err, store.ErrDuplicateKey):
		return jsonErr(http.StatusConflict, "duplicate_key", err.Error())
	case errors.Is(err, store.ErrInvalidInput):
		return jsonErr(http.StatusBadRequest, "invalid_input", err.Error())
	default:
		return jsonErr(http.StatusInternalServerError, "internal_error", err.Error())
	}
}

func jsonResp(status int, v any) ManagementResponse {
	raw, _ := json.Marshal(v)
	return ManagementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json; charset=utf-8"}, "Cache-Control": []string{"no-store"}},
		Body:       raw,
	}
}

func jsonErr(status int, code, message string) ManagementResponse {
	return jsonResp(status, map[string]any{
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}
