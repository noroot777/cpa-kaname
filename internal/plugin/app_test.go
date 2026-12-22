package plugin

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"cpa-kaname/internal/store"
)

func setupTestApp(t *testing.T) *App {
	t.Helper()
	app := NewApp()
	stateFile := filepath.Join(t.TempDir(), "kaname-state.json")
	cfgYAML := "enabled: true\nstate_file: " + stateFile + "\n"
	reqBytes, _ := json.Marshal(LifecycleRequest{ConfigYAML: []byte(cfgYAML)})
	raw, err := app.HandleMethod(MethodPluginRegister, reqBytes)
	if err != nil {
		t.Fatalf("register failed: %v", err)
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("register envelope not ok: %s", string(raw))
	}
	t.Cleanup(func() { app.Shutdown() })
	return app
}

func callMgmt(t *testing.T, app *App, req ManagementRequest) ManagementResponse {
	t.Helper()
	reqBytes, _ := json.Marshal(req)
	raw, err := app.HandleMethod(MethodManagementHandle, reqBytes)
	if err != nil {
		t.Fatalf("management handle err: %v", err)
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("management envelope not ok: %s", string(raw))
	}
	var resp ManagementResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("unmarshal management response: %v", err)
	}
	return resp
}

func TestManagementCRUDAndPersonalUsageEndpoint(t *testing.T) {
	app := setupTestApp(t)

	// Create token
	createResp := callMgmt(t, app, ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + PluginID + "/tokens",
		Body:   []byte(`{"name":"Alice","multiplier_units":15000,"credential_group":"pro"}`),
	})
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", createResp.StatusCode, string(createResp.Body))
	}
	var created struct {
		Token struct {
			TokenID  string `json:"token_id"`
			Revision int    `json:"revision"`
		} `json:"token"`
		PlainKey string `json:"plain_key"`
	}
	if err := json.Unmarshal(createResp.Body, &created); err != nil || created.PlainKey == "" {
		t.Fatalf("unexpected create body: %s", string(createResp.Body))
	}

	// Record usage via ABI usage.handle (using Principal TokenID as CPA does)
	usageReq, _ := json.Marshal(UsageHandleRequest{
		Model:  "gpt-5.4",
		Alias:  "gpt-5.4",
		APIKey: created.Token.TokenID,
		Detail: UsageDetail{InputTokens: 500_000, CachedTokens: 400_000, OutputTokens: 50_000},
	})
	if _, err := app.HandleMethod(MethodUsageHandle, usageReq); err != nil {
		t.Fatalf("usage.handle failed: %v", err)
	}

	// Optimistic concurrency conflict returns 409
	staleRev := 999
	patchBody, _ := json.Marshal(map[string]any{
		"id":                created.Token.TokenID,
		"expected_revision": staleRev,
		"name":              "Conflict Edit",
	})
	conflictResp := callMgmt(t, app, ManagementRequest{
		Method: http.MethodPatch,
		Path:   "/v0/management/plugins/" + PluginID + "/tokens",
		Body:   patchBody,
	})
	if conflictResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on stale revision, got %d", conflictResp.StatusCode)
	}

	// Resource route must remain strictly static even when ?api=personal-usage is passed.
	staticResp := callMgmt(t, app, ManagementRequest{
		Method:  http.MethodGet,
		Path:    "/v0/resource/plugins/" + PluginID + "/index.html",
		Query:   url.Values{"api": []string{"personal-usage"}, "hours": []string{"2"}},
		Headers: http.Header{"Authorization": []string{"Bearer " + created.PlainKey}},
	})
	if staticResp.StatusCode != http.StatusOK || !strings.Contains(staticResp.Headers.Get("Content-Type"), "text/html") {
		t.Fatalf("expected static HTML on resource route, got status=%d ct=%q", staticResp.StatusCode, staticResp.Headers.Get("Content-Type"))
	}

	// Personal usage query is served strictly under /v0/management/plugins/<id>/personal-usage.
	personalReqBody, _ := json.Marshal(map[string]any{
		"token_key": created.PlainKey,
		"hours":     2,
	})
	personalResp := callMgmt(t, app, ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + PluginID + "/personal-usage",
		Body:   personalReqBody,
	})
	if personalResp.StatusCode != http.StatusOK {
		t.Fatalf("personal usage status=%d body=%s", personalResp.StatusCode, string(personalResp.Body))
	}
	var personal struct {
		Detail struct {
			Quota struct {
				Name         string `json:"name"`
				PlainKey     string `json:"plain_key"`
				UsedMicroUSD int64  `json:"used_micro_usd"`
			} `json:"quota"`
		} `json:"detail"`
	}
	if err := json.Unmarshal(personalResp.Body, &personal); err != nil {
		t.Fatalf("parse personal usage: %v", err)
	}
	if personal.Detail.Quota.Name != "Alice" || personal.Detail.Quota.PlainKey != "" || personal.Detail.Quota.UsedMicroUSD <= 0 {
		t.Fatalf("unexpected personal payload: %+v", personal)
	}

	// Invalid token_key returns 404 (not 401) so management session is not cleared.
	badPersonalBody, _ := json.Marshal(map[string]any{"token_key": "cpa_nonexistent_secret", "hours": 2})
	badPersonalResp := callMgmt(t, app, ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/" + PluginID + "/personal-usage",
		Body:   badPersonalBody,
	})
	if badPersonalResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown token_key, got %d", badPersonalResp.StatusCode)
	}
}

func TestSchedulerAccountAndGroupScoping(t *testing.T) {
	app := setupTestApp(t)
	_, plain, err := app.Store().CreateToken(store.CreateTokenInput{
		Name:            "Scoped Member",
		CredentialGroup: "pro",
		BlockedAccounts: []string{"blocked@example.com"},
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	pickReq := SchedulerPickRequest{
		Provider: "codex",
		Model:    "gpt-5.4",
		Options: SchedulerPickOptions{
			Headers: map[string][]string{"Authorization": {"Bearer " + plain}},
		},
		Candidates: []SchedulerAuthCandidate{
			{ID: "free-acc.json", Provider: "codex", Priority: 10, Weight: 10, Attributes: map[string]string{"plan_type": "free", "email": "free@example.com"}},
			{ID: "blocked-pro.json", Provider: "codex", Priority: 10, Weight: 10, Attributes: map[string]string{"plan_type": "pro", "email": "blocked@example.com"}},
			{ID: "good-pro.json", Provider: "codex", Priority: 10, Weight: 5, Attributes: map[string]string{"plan_type": "pro", "email": "good@example.com"}},
		},
	}
	rawReq, _ := json.Marshal(pickReq)
	rawResp, err := app.HandleMethod(MethodSchedulerPick, rawReq)
	if err != nil {
		t.Fatalf("scheduler pick err: %v", err)
	}
	var env Envelope
	_ = json.Unmarshal(rawResp, &env)
	var picked SchedulerPickResponse
	_ = json.Unmarshal(env.Result, &picked)
	if !picked.Handled || picked.AuthID != "good-pro.json" {
		t.Fatalf("expected good-pro.json, got %+v", picked)
	}

	// Native CPA key (not managed by this plugin) must return Handled=false
	pickReq.Options.Headers = map[string][]string{"Authorization": {"Bearer sk-native-cpa-key"}}
	rawNative, _ := json.Marshal(pickReq)
	rawResp2, _ := app.HandleMethod(MethodSchedulerPick, rawNative)
	var env2 Envelope
	_ = json.Unmarshal(rawResp2, &env2)
	var picked2 SchedulerPickResponse
	_ = json.Unmarshal(env2.Result, &picked2)
	if picked2.Handled {
		t.Fatalf("expected native key unhandled by plugin scheduler")
	}

	// Request with no key at all must never authenticate or be handled by scheduler/router
	noKeyAuthReq, _ := json.Marshal(FrontendAuthRequest{
		Method:  http.MethodPost,
		Path:    "/v1/responses",
		Headers: http.Header{},
		Body:    []byte(`{"model":"gpt-5.4"}`),
	})
	rawAuth, err := app.HandleMethod(MethodFrontendAuthAuthenticate, noKeyAuthReq)
	if err != nil {
		t.Fatalf("auth err: %v", err)
	}
	var authEnv Envelope
	_ = json.Unmarshal(rawAuth, &authEnv)
	var authResp FrontendAuthResponse
	_ = json.Unmarshal(authEnv.Result, &authResp)
	if authResp.Authenticated {
		t.Fatalf("no-key request must never authenticate via plugin")
	}
}

func TestSchedulerRecoversTransientErrorCandidateInsteadOfDeadlocking(t *testing.T) {
	app := setupTestApp(t)
	_, plain, err := app.Store().CreateToken(store.CreateTokenInput{
		Name:            "Pro Member",
		CredentialGroup: "pro",
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	// 1. When both active and error candidates exist in scope, prefer the active one.
	pickBoth := SchedulerPickRequest{
		Provider: "codex",
		Model:    "gpt-5.4",
		Options: SchedulerPickOptions{
			Headers: map[string][]string{"Authorization": {"Bearer " + plain}},
		},
		Candidates: []SchedulerAuthCandidate{
			{ID: "err-pro.json", Provider: "codex", Status: "error", Priority: 10, Attributes: map[string]string{"plan_type": "pro"}},
			{ID: "ok-pro.json", Provider: "codex", Status: "active", Priority: 1, Attributes: map[string]string{"plan_type": "pro"}},
		},
	}
	rawBoth, _ := json.Marshal(pickBoth)
	respBoth, err := app.HandleMethod(MethodSchedulerPick, rawBoth)
	if err != nil {
		t.Fatalf("pick both: %v", err)
	}
	var envBoth Envelope
	_ = json.Unmarshal(respBoth, &envBoth)
	var pickedBoth SchedulerPickResponse
	_ = json.Unmarshal(envBoth.Result, &pickedBoth)
	if !pickedBoth.Handled || pickedBoth.AuthID != "ok-pro.json" {
		t.Fatalf("expected active candidate preferred over error, got %+v", pickedBoth)
	}

	// 2. When ONLY a transient "error" candidate is offered by CPA (e.g. after a single 502),
	// fall back to it so CPA can execute and clear sticky "error" status instead of deadlocking 503.
	pickErrOnly := pickBoth
	pickErrOnly.Candidates = []SchedulerAuthCandidate{
		{ID: "err-pro.json", Provider: "codex", Status: "error", Priority: 1, Attributes: map[string]string{"plan_type": "pro"}},
	}
	rawErrOnly, _ := json.Marshal(pickErrOnly)
	respErrOnly, err := app.HandleMethod(MethodSchedulerPick, rawErrOnly)
	if err != nil {
		t.Fatalf("pick error-only: %v", err)
	}
	var envErrOnly Envelope
	_ = json.Unmarshal(respErrOnly, &envErrOnly)
	if envErrOnly.Error != nil {
		t.Fatalf("expected fallback selection of transient error candidate, got error=%+v", envErrOnly.Error)
	}
	var pickedErrOnly SchedulerPickResponse
	_ = json.Unmarshal(envErrOnly.Result, &pickedErrOnly)
	if !pickedErrOnly.Handled || pickedErrOnly.AuthID != "err-pro.json" {
		t.Fatalf("expected err-pro.json selected for recovery, got %+v", pickedErrOnly)
	}

	// 3. Zero/negative-weight healthy candidates (via top-level Weight, Attributes.weight, or
	// Metadata.weight) must NOT block fallback to a positive-weight recoverable candidate,
	// under both globalWRR=true and globalWRR=false.
	zeroHealthyCases := []struct {
		name string
		cand SchedulerAuthCandidate
	}{
		{
			name: "top_level_zero",
			cand: SchedulerAuthCandidate{ID: "zero-pro.json", Provider: "codex", Status: "active", Weight: 0, Priority: 10, Attributes: map[string]string{"plan_type": "pro"}},
		},
		{
			name: "top_level_negative",
			cand: SchedulerAuthCandidate{ID: "neg-pro.json", Provider: "codex", Status: "active", Weight: -2, Priority: 10, Attributes: map[string]string{"plan_type": "pro"}},
		},
		{
			name: "attr_zero",
			cand: SchedulerAuthCandidate{ID: "attr-zero.json", Provider: "codex", Status: "active", Priority: 10, Attributes: map[string]string{"plan_type": "pro", "weight": "0"}},
		},
		{
			name: "meta_zero",
			cand: SchedulerAuthCandidate{ID: "meta-zero.json", Provider: "codex", Status: "active", Priority: 10, Attributes: map[string]string{"plan_type": "pro"}, Metadata: map[string]any{"weight": 0}},
		},
	}
	for _, wrr := range []bool{true, false} {
		curSettings := app.Store().Settings()
		curSettings.GlobalWeightedRoundRobin = wrr
		if _, err := app.Store().UpdateSettings(curSettings, nil); err != nil {
			t.Fatalf("update wrr=%v: %v", wrr, err)
		}
		for _, tc := range zeroHealthyCases {
			reqZero := pickBoth
			reqZero.Candidates = []SchedulerAuthCandidate{
				tc.cand,
				{ID: "err-pro.json", Provider: "codex", Status: "error", Weight: 1, Priority: 1, Attributes: map[string]string{"plan_type": "pro"}},
			}
			rawZ, _ := json.Marshal(reqZero)
			respZ, err := app.HandleMethod(MethodSchedulerPick, rawZ)
			if err != nil {
				t.Fatalf("wrr=%v %s err: %v", wrr, tc.name, err)
			}
			var envZ Envelope
			_ = json.Unmarshal(respZ, &envZ)
			if envZ.Error != nil {
				t.Fatalf("wrr=%v %s must fall back to err-pro.json, got error=%+v", wrr, tc.name, envZ.Error)
			}
			var pickedZ SchedulerPickResponse
			_ = json.Unmarshal(envZ.Result, &pickedZ)
			if !pickedZ.Handled || pickedZ.AuthID != "err-pro.json" {
				t.Fatalf("wrr=%v %s expected err-pro.json, got %+v", wrr, tc.name, pickedZ)
			}
		}
	}

	// 4. All in-scope candidates having non-positive weight still returns 503.
	pickAllZero := pickBoth
	pickAllZero.Candidates = []SchedulerAuthCandidate{
		{ID: "zero-pro.json", Provider: "codex", Status: "active", Weight: 0, Priority: 1, Attributes: map[string]string{"plan_type": "pro"}},
		{ID: "err-zero.json", Provider: "codex", Status: "error", Weight: 0, Priority: 1, Attributes: map[string]string{"plan_type": "pro"}},
	}
	rawAllZero, _ := json.Marshal(pickAllZero)
	respAllZero, _ := app.HandleMethod(MethodSchedulerPick, rawAllZero)
	var envAllZero Envelope
	_ = json.Unmarshal(respAllZero, &envAllZero)
	if envAllZero.Error == nil || envAllZero.Error.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when all in-scope candidates have weight<=0, got %+v", envAllZero)
	}

	// 5. Permanently disabled or revoked candidates remain hard-blocked (503).
	pickDisabled := pickBoth
	pickDisabled.Candidates = []SchedulerAuthCandidate{
		{ID: "disabled-pro.json", Provider: "codex", Status: "disabled", Priority: 1, Attributes: map[string]string{"plan_type": "pro"}},
	}
	rawDisabled, _ := json.Marshal(pickDisabled)
	respDisabled, err := app.HandleMethod(MethodSchedulerPick, rawDisabled)
	if err != nil {
		t.Fatalf("pick disabled: %v", err)
	}
	var envDisabled Envelope
	_ = json.Unmarshal(respDisabled, &envDisabled)
	if envDisabled.Error == nil || envDisabled.Error.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when only disabled candidate exists, got %+v", envDisabled)
	}
}
