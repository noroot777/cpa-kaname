import type {
  BillingSettings,
  CpaAccountOption,
  KeyUsageSeries,
  LegacyImportResult,
  PersonalUsageResponse,
  QuotaView,
  TimeBucket,
  TokenDetailView,
  TokensSnapshot,
  UsageReportResponse,
} from "../types";
import type { CreateTokenPayload, UpdateTokenPayload } from "./client";
import { quotaLimit } from "../lib/format";
import { translate } from "../i18n";

const nowSec = () => Math.floor(Date.now() / 1000);
const weekStart = () => {
  const d = new Date();
  const day = (d.getDay() + 6) % 7;
  d.setHours(0, 0, 0, 0);
  d.setDate(d.getDate() - day);
  return Math.floor(d.getTime() / 1000);
};

let mockSettings: BillingSettings = {
  revision: 3,
  base_micro_usd: 50_000_000,
  timezone: "Asia/Shanghai",
  default_credential_group: "pro",
  global_weighted_round_robin: true,
  models: [
    { model: "gpt-5*", billing_mode: "tokens", input_per_million: 2.5, output_per_million: 10, cache_read_per_million: 0.25, cache_write_per_million: 2.5, per_call_usd: 0 },
    { model: "codex*", billing_mode: "tokens", input_per_million: 2.5, output_per_million: 10, cache_read_per_million: 0.25, cache_write_per_million: 2.5, per_call_usd: 0 },
    { model: "gpt-image*", billing_mode: "per_call", input_per_million: 0, output_per_million: 0, cache_read_per_million: 0, cache_write_per_million: 0, per_call_usd: 0.08 },
    { model: "claude-sonnet*", billing_mode: "tokens", input_per_million: 3, output_per_million: 15, cache_read_per_million: 0.3, cache_write_per_million: 3.75, per_call_usd: 0 },
    { model: "gemini-2.5-pro*", billing_mode: "tokens", input_per_million: 1.25, output_per_million: 10, cache_read_per_million: 0.3125, cache_write_per_million: 1.25, per_call_usd: 0 },
  ],
};

function recalc(t: QuotaView): QuotaView {
  const limit = quotaLimit(mockSettings.base_micro_usd, t.multiplier_units);
  const rem = limit === null ? null : Math.max(0, limit - t.used_micro_usd);
  const overage = limit !== null && t.used_micro_usd > limit ? t.used_micro_usd - limit : 0;
  return {
    ...t,
    base_micro_usd: mockSettings.base_micro_usd,
    limit_micro_usd: limit,
    remaining_micro_usd: rem,
    overage_micro_usd: overage,
  };
}

let seq = 6;
let mockTokens: QuotaView[] = [
  recalc({
    token_id: "tok_alice",
    seq_id: 1,
    name: "Alice",
    status: "active",
    revision: 2,
    key_preview: "cpa_dem…1001",
    plain_key: "cpa_demo_alice_example_key_00001001",
    copyable: true,
    multiplier_units: 10_000,
    base_micro_usd: 50_000_000,
    limit_micro_usd: 50_000_000,
    used_micro_usd: 42_350_000,
    remaining_micro_usd: 7_650_000,
    overage_micro_usd: 0,
    weekly_requests: 1842,
    weekly_failed: 7,
    weekly_tokens: 68_420_000,
    weekly_input_tokens: 4_820_000,
    weekly_output_tokens: 1_120_000,
    weekly_cache_read_tokens: 62_480_000,
    weekly_cache_write_tokens: 0,
    week_start: weekStart(),
    resets_at: weekStart() + 7 * 86400,
    rpm: 60,
    credential_group: "pro",
    allow_models_endpoint: true,
    created_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
  }),
  recalc({
    token_id: "tok_bob",
    seq_id: 2,
    name: "Bob",
    status: "active",
    revision: 1,
    key_preview: "cpa_dem…1002",
    plain_key: "cpa_demo_bob_example_key_0000001002",
    copyable: true,
    multiplier_units: 20_000,
    base_micro_usd: 50_000_000,
    limit_micro_usd: 100_000_000,
    used_micro_usd: 31_800_000,
    remaining_micro_usd: 68_200_000,
    overage_micro_usd: 0,
    weekly_requests: 924,
    weekly_failed: 2,
    weekly_tokens: 41_200_000,
    weekly_input_tokens: 3_100_000,
    weekly_output_tokens: 820_000,
    weekly_cache_read_tokens: 37_280_000,
    weekly_cache_write_tokens: 0,
    week_start: weekStart(),
    resets_at: weekStart() + 7 * 86400,
    rpm: 0,
    credential_group: "pro",
    allow_models_endpoint: true,
    created_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
  }),
  recalc({
    token_id: "tok_charlie",
    seq_id: 3,
    name: "Charlie",
    status: "active",
    revision: 1,
    key_preview: "cpa_dem…1003",
    plain_key: "",
    copyable: false,
    multiplier_units: 10_000,
    base_micro_usd: 50_000_000,
    limit_micro_usd: 50_000_000,
    used_micro_usd: 50_420_000,
    remaining_micro_usd: 0,
    overage_micro_usd: 420_000,
    weekly_requests: 2210,
    weekly_failed: 14,
    weekly_tokens: 88_100_000,
    weekly_input_tokens: 6_200_000,
    weekly_output_tokens: 1_500_000,
    weekly_cache_read_tokens: 80_400_000,
    weekly_cache_write_tokens: 0,
    week_start: weekStart(),
    resets_at: weekStart() + 7 * 86400,
    rpm: 30,
    credential_group: "pro",
    allowed_models: ["gpt-5.4", "claude-sonnet-4-5"],
    allow_models_endpoint: true,
    created_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
  }),
  recalc({
    token_id: "tok_diana",
    seq_id: 4,
    name: "Diana",
    status: "active",
    revision: 1,
    key_preview: "cpa_dem…1004",
    plain_key: "cpa_demo_diana_example_key_00001004",
    copyable: true,
    multiplier_units: 0,
    base_micro_usd: 50_000_000,
    limit_micro_usd: null,
    used_micro_usd: 18_900_000,
    remaining_micro_usd: null,
    overage_micro_usd: 0,
    weekly_requests: 512,
    weekly_failed: 0,
    weekly_tokens: 24_600_000,
    weekly_input_tokens: 1_900_000,
    weekly_output_tokens: 460_000,
    weekly_cache_read_tokens: 22_240_000,
    weekly_cache_write_tokens: 0,
    week_start: weekStart(),
    resets_at: weekStart() + 7 * 86400,
    rpm: 0,
    allow_models_endpoint: true,
    created_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
  }),
  recalc({
    token_id: "tok_evan",
    seq_id: 5,
    name: "Evan",
    status: "disabled",
    revision: 1,
    key_preview: "cpa_dem…1005",
    plain_key: "cpa_demo_evan_example_key_000001005",
    copyable: true,
    multiplier_units: 10_000,
    base_micro_usd: 50_000_000,
    limit_micro_usd: 50_000_000,
    used_micro_usd: 4_120_000,
    remaining_micro_usd: 45_880_000,
    overage_micro_usd: 0,
    weekly_requests: 95,
    weekly_failed: 0,
    weekly_tokens: 5_200_000,
    weekly_input_tokens: 400_000,
    weekly_output_tokens: 120_000,
    weekly_cache_read_tokens: 4_680_000,
    weekly_cache_write_tokens: 0,
    week_start: weekStart(),
    resets_at: weekStart() + 7 * 86400,
    rpm: 0,
    allow_models_endpoint: true,
    created_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
  }),
];

function synthBuckets(start: number, end: number, interval: number, seed: number): TimeBucket[] {
  const buckets: TimeBucket[] = [];
  const first = Math.floor(start / interval) * interval;
  let i = 0;
  for (let ts = first; ts <= end; ts += interval) {
    i++;
    const wave = Math.sin(i * 0.7 + seed) * 0.5 + 0.5;
    if (wave < 0.25) continue;
    const total = Math.max(1, Math.round(wave * 18));
    const failed = (i + seed) % 11 === 0 ? 1 : 0;
    buckets.push({
      start_ts: ts,
      total,
      success: total - failed,
      failed,
      input_tokens: total * 2400,
      output_tokens: total * 540,
      cache_read_tokens: total * 28000,
      cache_write_tokens: 0,
      cost_micro_usd: total * 22_000,
    });
  }
  return buckets;
}

export const mockApi = {
  async listTokens(): Promise<TokensSnapshot> {
    mockTokens = mockTokens.map(recalc);
    return {
      data: [...mockTokens],
      base_micro_usd: mockSettings.base_micro_usd,
      timezone: mockSettings.timezone,
    };
  },

  async createToken(payload: CreateTokenPayload): Promise<{ token: QuotaView; plain_key: string }> {
    const plain = `cpa_demo_${Math.random().toString(36).slice(2, 14)}${Math.random().toString(36).slice(2, 8)}`;
    const item = recalc({
      token_id: `tok_${Date.now()}`,
      seq_id: seq++,
      name: payload.name,
      status: "active",
      revision: 1,
      key_preview: `${plain.slice(0, 7)}…${plain.slice(-4)}`,
      plain_key: plain,
      copyable: true,
      multiplier_units: payload.multiplier_units,
      base_micro_usd: mockSettings.base_micro_usd,
      limit_micro_usd: null,
      used_micro_usd: 0,
      remaining_micro_usd: null,
      overage_micro_usd: 0,
      weekly_requests: 0,
      weekly_failed: 0,
      weekly_tokens: 0,
      weekly_input_tokens: 0,
      weekly_output_tokens: 0,
      weekly_cache_read_tokens: 0,
      weekly_cache_write_tokens: 0,
      week_start: weekStart(),
      resets_at: weekStart() + 7 * 86400,
      rpm: payload.rpm ?? 0,
      credential_group: payload.credential_group,
      allowed_models: payload.allowed_models,
      blocked_models: payload.blocked_models,
      allowed_accounts: payload.allowed_accounts,
      blocked_accounts: payload.blocked_accounts,
      allow_models_endpoint: payload.allow_models_endpoint ?? true,
      created_at: new Date().toISOString(),
      updated_at: new Date().toISOString(),
    });
    mockTokens = [...mockTokens, item];
    return { token: item, plain_key: plain };
  },

  async updateToken(payload: UpdateTokenPayload): Promise<{ token: QuotaView }> {
    const idx = mockTokens.findIndex((t) => t.token_id === payload.id);
    if (idx < 0) throw new Error(translate("error.tokenNotFound"));
    const cur = mockTokens[idx];
    const next = recalc({
      ...cur,
      ...(payload.name !== undefined ? { name: payload.name } : {}),
      ...(payload.status !== undefined ? { status: payload.status } : {}),
      ...(payload.multiplier_units !== undefined ? { multiplier_units: payload.multiplier_units } : {}),
      ...(payload.rpm !== undefined ? { rpm: payload.rpm } : {}),
      ...(payload.credential_group !== undefined ? { credential_group: payload.credential_group } : {}),
      ...(payload.allowed_models !== undefined ? { allowed_models: payload.allowed_models } : {}),
      ...(payload.blocked_models !== undefined ? { blocked_models: payload.blocked_models } : {}),
      ...(payload.allowed_accounts !== undefined ? { allowed_accounts: payload.allowed_accounts } : {}),
      ...(payload.blocked_accounts !== undefined ? { blocked_accounts: payload.blocked_accounts } : {}),
      ...(payload.allow_models_endpoint !== undefined ? { allow_models_endpoint: payload.allow_models_endpoint } : {}),
      revision: cur.revision + 1,
      updated_at: new Date().toISOString(),
    });
    mockTokens = mockTokens.map((t, i) => (i === idx ? next : t));
    return { token: next };
  },

  async deleteToken(id: string): Promise<void> {
    mockTokens = mockTokens.filter((t) => t.token_id !== id);
  },

  async rotateToken(id: string): Promise<{ token: QuotaView; plain_key: string }> {
    const plain = `cpa_rot_${Math.random().toString(36).slice(2, 16)}`;
    const idx = mockTokens.findIndex((t) => t.token_id === id);
    if (idx < 0) throw new Error(translate("error.tokenNotFound"));
    const next = {
      ...mockTokens[idx],
      plain_key: plain,
      copyable: true,
      key_preview: `${plain.slice(0, 7)}…${plain.slice(-4)}`,
      revision: mockTokens[idx].revision + 1,
    };
    mockTokens = mockTokens.map((t, i) => (i === idx ? next : t));
    return { token: next, plain_key: plain };
  },

  async tokenDetail(id: string): Promise<TokenDetailView> {
    const tok = mockTokens.find((t) => t.token_id === id);
    if (!tok) throw new Error(translate("error.tokenNotFound"));
    return {
      quota: recalc(tok),
      model_costs: [
        { model: "gpt-5.4", requests: Math.round(tok.weekly_requests * 0.55), input_tokens: Math.round(tok.weekly_input_tokens * 0.55), output_tokens: Math.round(tok.weekly_output_tokens * 0.55), cache_read_tokens: Math.round(tok.weekly_cache_read_tokens * 0.55), cache_write_tokens: 0, cost_micro_usd: Math.round(tok.used_micro_usd * 0.62) },
        { model: "claude-sonnet-4-5", requests: Math.round(tok.weekly_requests * 0.30), input_tokens: Math.round(tok.weekly_input_tokens * 0.30), output_tokens: Math.round(tok.weekly_output_tokens * 0.30), cache_read_tokens: Math.round(tok.weekly_cache_read_tokens * 0.30), cache_write_tokens: 0, cost_micro_usd: Math.round(tok.used_micro_usd * 0.28) },
        { model: "codex-mini", requests: Math.round(tok.weekly_requests * 0.15), input_tokens: Math.round(tok.weekly_input_tokens * 0.15), output_tokens: Math.round(tok.weekly_output_tokens * 0.15), cache_read_tokens: Math.round(tok.weekly_cache_read_tokens * 0.15), cache_write_tokens: 0, cost_micro_usd: Math.round(tok.used_micro_usd * 0.10) },
      ],
    };
  },

  async usage(params: { token_id?: string; start_ts?: number; end_ts?: number }): Promise<UsageReportResponse> {
    const end = params.end_ts || nowSec();
    const start = params.start_ts || end - 7200;
    const span = end - start;
    const interval = span <= 10800 ? 300 : span <= 43200 ? 900 : span <= 172800 ? 3600 : 10800;
    const list = params.token_id ? mockTokens.filter((t) => t.token_id === params.token_id) : mockTokens.filter((t) => t.weekly_requests > 0);
    const keys: KeyUsageSeries[] = list.map((t, i) => {
      const buckets = synthBuckets(start, end, interval, i + 1);
      const totals = buckets.reduce(
        (acc, b) => ({
          total: acc.total + b.total,
          success: acc.success + b.success,
          failed: acc.failed + (b.failed || 0),
          input: acc.input + b.input_tokens,
          output: acc.output + b.output_tokens,
          cacheR: acc.cacheR + b.cache_read_tokens,
          cacheW: acc.cacheW + b.cache_write_tokens,
          cost: acc.cost + b.cost_micro_usd,
        }),
        { total: 0, success: 0, failed: 0, input: 0, output: 0, cacheR: 0, cacheW: 0, cost: 0 },
      );
      return {
        token_id: t.token_id,
        seq_id: t.seq_id,
        token_name: t.name,
        total: totals.total,
        success: totals.success,
        failed: totals.failed,
        input_tokens: totals.input,
        output_tokens: totals.output,
        cache_read_tokens: totals.cacheR,
        cache_write_tokens: totals.cacheW,
        reasoning_tokens: 0,
        cost_micro_usd: totals.cost,
        buckets,
        models: [
          { model: "gpt-5.4", requests: Math.round(totals.total * 0.6), input_tokens: Math.round(totals.input * 0.6), output_tokens: Math.round(totals.output * 0.6), cache_read_tokens: Math.round(totals.cacheR * 0.6), cache_write_tokens: 0, cost_micro_usd: Math.round(totals.cost * 0.65) },
          { model: "claude-sonnet-4-5", requests: Math.round(totals.total * 0.4), input_tokens: Math.round(totals.input * 0.4), output_tokens: Math.round(totals.output * 0.4), cache_read_tokens: Math.round(totals.cacheR * 0.4), cache_write_tokens: 0, cost_micro_usd: Math.round(totals.cost * 0.35) },
        ],
      };
    });
    return { start_ts: start, end_ts: end, interval_secs: interval, keys };
  },

  async settings(): Promise<BillingSettings> {
    return JSON.parse(JSON.stringify(mockSettings)) as BillingSettings;
  },

  async saveSettings(next: BillingSettings): Promise<BillingSettings> {
    mockSettings = { ...JSON.parse(JSON.stringify(next)), revision: mockSettings.revision + 1 } as BillingSettings;
    mockTokens = mockTokens.map(recalc);
    return mockApi.settings();
  },

  async importLegacy(): Promise<LegacyImportResult> {
    return {
      imported_keys: 5,
      skipped_keys: 0,
      imported_aliases: 0,
      imported_usage: 5,
      skipped_usage: 0,
      detected_group: "pro",
      notes: [translate("settings.migrateHint")],
    };
  },

  async fetchCpaAccounts(): Promise<{ accounts: CpaAccountOption[]; groups: string[] }> {
    return {
      accounts: [
        { id: "codex-demo-alice@example.com-pro.json", email: "alice@example.com", provider: "codex", group: "pro", status: "active" },
        { id: "codex-demo-ops@example.com-team.json", email: "ops@example.com", provider: "codex", group: "team", status: "active" },
      ],
      groups: ["pro", "team", "free"],
    };
  },

  async fetchCpaModels(): Promise<string[]> {
    return ["gpt-5.4", "gpt-5.4-mini", "codex-mini", "claude-sonnet-4-5", "gemini-2.5-pro", "gpt-image-1"];
  },

  async personalUsage(apiKey: string, hours: number): Promise<PersonalUsageResponse> {
    const found = mockTokens.find((t) => t.plain_key === apiKey.trim()) || mockTokens[0];
    if (!apiKey.trim()) throw new Error(translate("error.enterTokenKey"));
    const end = nowSec();
    const [detail, activity] = await Promise.all([
      mockApi.tokenDetail(found.token_id),
      mockApi.usage({ token_id: found.token_id, start_ts: end - hours * 3600, end_ts: end }),
    ]);
    return { detail, activity };
  },
};
