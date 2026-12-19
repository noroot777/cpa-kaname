import type {
  BillingSettings,
  CpaAccountOption,
  LegacyImportResult,
  PersonalUsageResponse,
  QuotaView,
  TokenDetailView,
  TokensSnapshot,
  UsageReportResponse,
} from "../types";
import { detectCpaBaseUrl } from "../store/panelAuth";
import { clearSessionIfGeneration, getSession, getSessionGeneration } from "../store/session";
import { translate } from "../i18n";
import { mockApi } from "./mock";

const IS_MOCK = import.meta.env.VITE_MOCK === "1";
const PLUGIN_BASE = "/v0/management/plugins/cpa-kaname";
const DEFAULT_TIMEOUT_MS = 15_000;

function createRequestSignal(external?: AbortSignal, timeoutMs = DEFAULT_TIMEOUT_MS): {
  signal: AbortSignal;
  timedOut: () => boolean;
  cleanup: () => void;
} {
  const ac = new AbortController();
  let isTimedOut = false;

  const onExternalAbort = () => ac.abort();
  if (external) {
    if (external.aborted) {
      ac.abort();
    } else {
      external.addEventListener("abort", onExternalAbort, { once: true });
    }
  }

  const timer = globalThis.setTimeout(() => {
    isTimedOut = true;
    ac.abort();
  }, timeoutMs);

  return {
    signal: ac.signal,
    timedOut: () => isTimedOut,
    cleanup: () => {
      globalThis.clearTimeout(timer);
      if (external) external.removeEventListener("abort", onExternalAbort);
    },
  };
}

async function req<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const s = getSession();
  if (!s) throw new Error(translate("error.sessionExpired"));
  const reqGen = getSessionGeneration();
  const { signal: reqSignal, timedOut, cleanup } = createRequestSignal(signal);

  try {
    const res = await fetch(`${s.baseUrl}${path}`, {
      method,
      headers: {
        Authorization: `Bearer ${s.secretKey}`,
        ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
      },
      body: body !== undefined ? JSON.stringify(body) : undefined,
      cache: "no-store",
      signal: reqSignal,
    });
    if (res.status === 401) {
      clearSessionIfGeneration(reqGen);
      throw new Error(translate("error.managementKeyExpired"));
    }
    const text = await res.text();
    let parsed: Record<string, unknown> = {};
    if (text) {
      try {
        parsed = JSON.parse(text) as Record<string, unknown>;
      } catch {
        // Non-JSON error body
      }
    }
    if (!res.ok) {
      const errObj = parsed.error as { message?: string } | string | undefined;
      const msg =
        typeof errObj === "string"
          ? errObj
          : errObj?.message ||
            (typeof parsed.message === "string" ? parsed.message : translate("error.requestFailed", { status: res.status }));
      const err = new Error(msg) as Error & { status?: number };
      err.status = res.status;
      throw err;
    }
    return parsed as unknown as T;
  } catch (err) {
    if (timedOut()) {
      throw new Error(translate("error.requestTimeout"));
    }
    throw err;
  } finally {
    cleanup();
  }
}

export interface CreateTokenPayload {
  name: string;
  multiplier_units: number;
  rpm?: number;
  credential_group?: string;
  allowed_models?: string[];
  blocked_models?: string[];
  allowed_accounts?: string[];
  blocked_accounts?: string[];
  allow_models_endpoint?: boolean;
}

export interface UpdateTokenPayload {
  id: string;
  expected_revision?: number;
  name?: string;
  status?: "active" | "disabled";
  multiplier_units?: number;
  rpm?: number;
  credential_group?: string;
  allowed_models?: string[];
  blocked_models?: string[];
  allowed_accounts?: string[];
  blocked_accounts?: string[];
  allow_models_endpoint?: boolean;
}

export const dashboardApi = {
  async listTokens(signal?: AbortSignal): Promise<TokensSnapshot> {
    if (IS_MOCK) return mockApi.listTokens();
    return req<TokensSnapshot>("GET", `${PLUGIN_BASE}/tokens`, undefined, signal);
  },

  async createToken(payload: CreateTokenPayload): Promise<{ token: QuotaView; plain_key: string }> {
    if (IS_MOCK) return mockApi.createToken(payload);
    return req<{ token: QuotaView; plain_key: string }>("POST", `${PLUGIN_BASE}/tokens`, payload);
  },

  async updateToken(payload: UpdateTokenPayload): Promise<{ token: QuotaView }> {
    if (IS_MOCK) return mockApi.updateToken(payload);
    return req<{ token: QuotaView }>("PATCH", `${PLUGIN_BASE}/tokens`, payload);
  },

  async deleteToken(id: string): Promise<void> {
    if (IS_MOCK) return mockApi.deleteToken(id);
    await req("DELETE", `${PLUGIN_BASE}/tokens?id=${encodeURIComponent(id)}`);
  },

  async rotateToken(id: string): Promise<{ token: QuotaView; plain_key: string }> {
    if (IS_MOCK) return mockApi.rotateToken(id);
    return req<{ token: QuotaView; plain_key: string }>("POST", `${PLUGIN_BASE}/tokens/rotate`, { id });
  },

  async tokenDetail(id: string, signal?: AbortSignal): Promise<TokenDetailView> {
    if (IS_MOCK) return mockApi.tokenDetail(id);
    return req<TokenDetailView>("GET", `${PLUGIN_BASE}/tokens/detail?id=${encodeURIComponent(id)}`, undefined, signal);
  },

  async usage(
    params: { token_id?: string; start_ts?: number; end_ts?: number },
    signal?: AbortSignal,
  ): Promise<UsageReportResponse> {
    if (IS_MOCK) return mockApi.usage(params);
    const qs = new URLSearchParams();
    if (params.token_id) qs.set("token_id", params.token_id);
    if (params.start_ts) qs.set("start_ts", String(params.start_ts));
    if (params.end_ts) qs.set("end_ts", String(params.end_ts));
    return req<UsageReportResponse>("GET", `${PLUGIN_BASE}/usage?${qs.toString()}`, undefined, signal);
  },

  async settings(signal?: AbortSignal): Promise<BillingSettings> {
    if (IS_MOCK) return mockApi.settings();
    return req<BillingSettings>("GET", `${PLUGIN_BASE}/settings`, undefined, signal);
  },

  async saveSettings(settings: BillingSettings, expectedRevision?: number): Promise<BillingSettings> {
    if (IS_MOCK) return mockApi.saveSettings(settings);
    return req<BillingSettings>("PUT", `${PLUGIN_BASE}/settings`, {
      ...settings,
      expected_revision: expectedRevision,
    });
  },

  async importLegacy(payload: {
    state_file_path?: string;
    raw_json?: string;
    default_group?: string;
    import_aliases?: boolean;
    overwrite_existing?: boolean;
    force_import_unverified_usage?: boolean;
  }): Promise<LegacyImportResult> {
    if (IS_MOCK) return mockApi.importLegacy();
    return req<LegacyImportResult>("POST", `${PLUGIN_BASE}/import-legacy`, payload);
  },

  /** Best-effort discovery of CPA auth files (emails + tier groups) for account scope chips. */
  async fetchCpaAccounts(signal?: AbortSignal): Promise<{ accounts: CpaAccountOption[]; groups: string[] }> {
    if (IS_MOCK) return mockApi.fetchCpaAccounts();
    try {
      const data = await req<Record<string, unknown>>("GET", "/v0/management/auth-files", undefined, signal);
      const rawList = (data["auth-files"] ?? data["files"] ?? []) as Record<string, unknown>[];
      const accounts: CpaAccountOption[] = [];
      const groups = new Set<string>();
      for (const item of rawList) {
        const id = String(item.name ?? item.id ?? "").trim();
        if (!id) continue;
        const provider = String(item.provider ?? item.type ?? "").toLowerCase();
        const idToken = item.id_token as Record<string, unknown> | undefined;
        const claims = idToken?.claims as Record<string, unknown> | undefined;
        const email = String(item.email ?? idToken?.email ?? claims?.email ?? id);
        const group = String(idToken?.plan_type ?? claims?.plan_type ?? item.tier ?? "").toLowerCase();
        const status = String(item.status ?? "active");
        if (group) groups.add(group);
        accounts.push({ id, email, provider, group, status });
      }
      return { accounts, groups: [...groups].sort() };
    } catch {
      return { accounts: [], groups: [] };
    }
  },

  /** Best-effort discovery of CPA available models for model scope chips. */
  async fetchCpaModels(signal?: AbortSignal): Promise<string[]> {
    if (IS_MOCK) return mockApi.fetchCpaModels();
    const models = new Set<string>();
    try {
      const data = await req<Record<string, unknown>>("GET", "/v0/management/auth-files", undefined, signal);
      const rawList = (data["auth-files"] ?? data["files"] ?? []) as Record<string, unknown>[];
      const sampleFiles = rawList.slice(0, 6);
      await Promise.allSettled(
        sampleFiles.map(async (f) => {
          const name = String(f.name ?? f.id ?? "").trim();
          if (!name) return;
          const resp = await req<Record<string, unknown>>(
            "GET",
            `/v0/management/auth-files/models?name=${encodeURIComponent(name)}`,
            undefined,
            signal,
          );
          const list = (resp.models ?? resp.available_models ?? []) as unknown[];
          for (const entry of list) {
            if (typeof entry === "string" && entry.trim()) models.add(entry.trim());
            else if (entry && typeof entry === "object") {
              const o = entry as Record<string, unknown>;
              const m = String(o.id ?? o.model ?? o.name ?? "").trim();
              if (m) models.add(m);
            }
          }
        }),
      );
    } catch {
      // Ignore discovery errors
    }
    return [...models].sort();
  },

  /** Unauthenticated personal usage query authenticated solely by the user's downstream key. */
  async personalUsage(apiKey: string, hours: number, signal?: AbortSignal): Promise<PersonalUsageResponse> {
    if (IS_MOCK) return mockApi.personalUsage(apiKey, hours);
    const base = getSession()?.baseUrl || detectCpaBaseUrl();
    const { signal: reqSignal, timedOut, cleanup } = createRequestSignal(signal);
    try {
      const res = await fetch(
        `${base}/v0/resource/plugins/cpa-kaname/index.html?api=personal-usage&hours=${hours}`,
        {
          headers: { Authorization: `Bearer ${apiKey.trim()}` },
          cache: "no-store",
          signal: reqSignal,
        },
      );
      const parsed = (await res.json().catch(() => ({}))) as Record<string, unknown>;
      if (!res.ok) {
        const errObj = parsed.error as { code?: string; message?: string } | undefined;
        if (res.status === 401 || errObj?.code === "invalid_key" || errObj?.code === "unauthorized") {
          throw new Error(translate("error.invalidTokenKey"));
        }
        throw new Error(errObj?.message || translate("error.queryFailed", { status: res.status }));
      }
      return parsed as unknown as PersonalUsageResponse;
    } catch (err) {
      if (timedOut()) {
        throw new Error(translate("error.requestTimeout"));
      }
      throw err;
    } finally {
      cleanup();
    }
  },
};
