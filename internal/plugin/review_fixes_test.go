package plugin

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"cpa-kaname/internal/store"
)

func TestSchedulerHonorsGlobalWRRToggle(t *testing.T) {
	app := setupTestApp(t)

	// Disable global weighted round-robin.
	cfg := app.Store().Settings()
	cfg.GlobalWeightedRoundRobin = false
	if _, err := app.Store().UpdateSettings(cfg, &cfg.Revision); err != nil {
		t.Fatalf("disable global WRR: %v", err)
	}

	// 1. Unscoped token -> scheduler must return Handled=false so CPA native scheduler runs.
	_, unscopedKey, err := app.Store().CreateToken(store.CreateTokenInput{Name: "Unscoped"})
	if err != nil {
		t.Fatalf("create unscoped token: %v", err)
	}
	pickReq := SchedulerPickRequest{
		Provider: "codex",
		Model:    "gpt-5.4",
		Options: SchedulerPickOptions{
			Headers: map[string][]string{"Authorization": {"Bearer " + unscopedKey}},
		},
		Candidates: []SchedulerAuthCandidate{
			{ID: "a", Provider: "codex", Priority: 1, Weight: 1},
			{ID: "b", Provider: "codex", Priority: 1, Weight: 1},
		},
	}
	rawReq, _ := json.Marshal(pickReq)
	rawResp, err := app.HandleMethod(MethodSchedulerPick, rawReq)
	if err != nil {
		t.Fatalf("scheduler.pick err: %v", err)
	}
	var env Envelope
	_ = json.Unmarshal(rawResp, &env)
	var picked SchedulerPickResponse
	_ = json.Unmarshal(env.Result, &picked)
	if picked.Handled {
		t.Fatalf("expected Handled=false when global WRR disabled and token unscoped, got %+v", picked)
	}

	// 2. Scoped token -> must still enforce scope even when global WRR is disabled.
	_, scopedKey, err := app.Store().CreateToken(store.CreateTokenInput{
		Name:            "Scoped",
		AllowedAccounts: []string{"alice@example.com"},
	})
	if err != nil {
		t.Fatalf("create scoped token: %v", err)
	}
	pickReq.Options.Headers = map[string][]string{"Authorization": {"Bearer " + scopedKey}}
	pickReq.Candidates = []SchedulerAuthCandidate{
		{ID: "other", Provider: "codex", Priority: 1, Weight: 10, Attributes: map[string]string{"email": "other@example.com"}},
		{ID: "alice", Provider: "codex", Priority: 1, Weight: 1, Attributes: map[string]string{"email": "alice@example.com"}},
	}
	rawReq2, _ := json.Marshal(pickReq)
	rawResp2, _ := app.HandleMethod(MethodSchedulerPick, rawReq2)
	var env2 Envelope
	_ = json.Unmarshal(rawResp2, &env2)
	var picked2 SchedulerPickResponse
	_ = json.Unmarshal(env2.Result, &picked2)
	if !picked2.Handled || picked2.AuthID != "alice" {
		t.Fatalf("expected scoped token to enforce allowlist even with global WRR off, got %+v", picked2)
	}
}

func TestQueryKeyScopeEnforcedAcrossHooks(t *testing.T) {
	app := setupTestApp(t)

	_, secret, err := app.Store().CreateToken(store.CreateTokenInput{
		ID:              "gem-user",
		Name:            "Gemini User",
		AllowedAccounts: []string{"allowed@example.com"},
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	// 1. Authenticate using Gemini query param ?key=... with NO Authorization header.
	authReq, _ := json.Marshal(FrontendAuthRequest{
		Method:  http.MethodPost,
		Path:    "/v1beta/models/gemini-2.5-pro:generateContent",
		Headers: http.Header{},
		Query:   url.Values{"key": []string{secret}},
	})
	rawAuth, err := app.HandleMethod(MethodFrontendAuthAuthenticate, authReq)
	if err != nil {
		t.Fatalf("authenticate err: %v", err)
	}
	var authEnv Envelope
	_ = json.Unmarshal(rawAuth, &authEnv)
	var authResp FrontendAuthResponse
	_ = json.Unmarshal(authEnv.Result, &authResp)
	if !authResp.Authenticated || authResp.Metadata["provider"] != PluginID || authResp.Metadata["key_id"] != "gem-user" {
		t.Fatalf("expected query-key auth with metadata, got %+v", authResp)
	}

	// Convert metadata map[string]string -> map[string]any as host passes to downstream hooks.
	meta := make(map[string]any, len(authResp.Metadata))
	for k, v := range authResp.Metadata {
		meta[k] = v
	}

	// 2. scheduler.pick with NO headers, only authenticated Metadata -> must enforce allowed_accounts!
	pickReq, _ := json.Marshal(SchedulerPickRequest{
		Provider: "gemini",
		Model:    "gemini-2.5-pro",
		Options: SchedulerPickOptions{
			Headers:  map[string][]string{},
			Metadata: meta,
		},
		Candidates: []SchedulerAuthCandidate{
			{ID: "wrong", Provider: "gemini", Priority: 10, Weight: 10, Attributes: map[string]string{"email": "wrong@example.com"}},
			{ID: "right", Provider: "gemini", Priority: 10, Weight: 1, Attributes: map[string]string{"email": "allowed@example.com"}},
		},
	})
	rawPick, _ := app.HandleMethod(MethodSchedulerPick, pickReq)
	var pickEnv Envelope
	_ = json.Unmarshal(rawPick, &pickEnv)
	var picked SchedulerPickResponse
	_ = json.Unmarshal(pickEnv.Result, &picked)
	if !picked.Handled || picked.AuthID != "right" {
		t.Fatalf("query-key scope bypassed in scheduler.pick: %+v", picked)
	}

	// 3. response.intercept_after with NO headers, only authenticated Metadata -> must rewrite model!
	interceptReq, _ := json.Marshal(ResponseInterceptRequest{
		Model:          "gemini-2.5-pro-001",
		RequestedModel: "gemini-2.5-pro",
		RequestHeaders: http.Header{},
		Body:           []byte(`{"model":"gemini-2.5-pro-001"}`),
		Metadata:       meta,
	})
	rawIntercept, _ := app.HandleMethod(MethodResponseInterceptAfter, interceptReq)
	var intEnv Envelope
	_ = json.Unmarshal(rawIntercept, &intEnv)
	var intResp ResponseInterceptResponse
	_ = json.Unmarshal(intEnv.Result, &intResp)
	if string(intResp.Body) != `{"model":"gemini-2.5-pro"}` {
		t.Fatalf("expected model rewrite via metadata identity, got %q", string(intResp.Body))
	}
}

func TestExactAccountMatchingVsExplicitWildcard(t *testing.T) {
	malice := SchedulerAuthCandidate{
		ID:         "codex-malice@example.com-pro.json",
		Attributes: map[string]string{"email": "malice@example.com"},
	}
	alice := SchedulerAuthCandidate{
		ID:         "codex-alice@example.com-pro.json",
		Attributes: map[string]string{"email": "alice@example.com"},
	}
	corpBob := SchedulerAuthCandidate{
		ID:       "auth-bob.json",
		Metadata: map[string]any{"id_token": map[string]any{"claims": map[string]any{"email": "bob@corp.com"}}},
	}

	if candidateMatchesAnyAccount(malice, []string{"alice@example.com"}) {
		t.Fatalf("substring leak: alice@example.com must NOT match malice@example.com")
	}
	if !candidateMatchesAnyAccount(alice, []string{"alice@example.com"}) {
		t.Fatalf("exact email match failed for alice@example.com")
	}
	if !candidateMatchesAnyAccount(corpBob, []string{"*@corp.com"}) {
		t.Fatalf("explicit wildcard *@corp.com failed for bob@corp.com")
	}
	if candidateMatchesAnyAccount(malice, []string{"*@corp.com"}) {
		t.Fatalf("explicit wildcard *@corp.com falsely matched malice@example.com")
	}
}
