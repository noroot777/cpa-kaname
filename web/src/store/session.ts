import { deobfuscateData, detectCpaBaseUrl, obfuscateDataV2, readPanelAuth } from "./panelAuth";
import { translate } from "../i18n";

export interface Session {
  baseUrl: string;
  secretKey: string;
}

const IS_MOCK = import.meta.env.VITE_MOCK === "1";
const SESSION_CACHE_KEY = "cpa-kaname-session";

let current: Session | null = IS_MOCK
  ? { baseUrl: "http://mock.local", secretKey: "mock-secret" }
  : null;

const listeners = new Set<() => void>();

function normalizeBase(url: string): string {
  let u = url.trim().replace(/\/+$/, "");
  if (!u) return detectCpaBaseUrl();
  if (!/^https?:\/\//i.test(u) && !u.startsWith("/")) {
    u = "http://" + u;
  }
  return u;
}

function saveSessionCache(s: Session | null): void {
  try {
    if (!s) {
      sessionStorage.removeItem(SESSION_CACHE_KEY);
      return;
    }
    sessionStorage.setItem(SESSION_CACHE_KEY, obfuscateDataV2(JSON.stringify(s)));
  } catch {
    // Ignore storage errors in restricted environments.
  }
}

function loadSessionCache(): Session | null {
  try {
    const raw = sessionStorage.getItem(SESSION_CACHE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(deobfuscateData(raw)) as Partial<Session>;
    if (typeof parsed.secretKey === "string" && parsed.secretKey.trim()) {
      return {
        baseUrl: normalizeBase(typeof parsed.baseUrl === "string" ? parsed.baseUrl : ""),
        secretKey: parsed.secretKey.trim(),
      };
    }
  } catch {
    // Ignore malformed cache.
  }
  return null;
}

export function setSession(baseUrl: string, secretKey: string, persistCache = true): Session {
  current = {
    baseUrl: normalizeBase(baseUrl),
    secretKey: secretKey.trim(),
  };
  if (persistCache && !IS_MOCK) saveSessionCache(current);
  emit();
  return current;
}

export function clearSession(): void {
  current = null;
  if (!IS_MOCK) saveSessionCache(null);
  emit();
}

export function getSession(): Session | null {
  return current;
}

export function isAuthed(): boolean {
  return current !== null && current.secretKey !== "";
}

export function subscribe(fn: () => void): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

function emit(): void {
  for (const fn of listeners) fn();
}

export async function verifySession(): Promise<Session> {
  if (IS_MOCK && current) return current;
  const s = current;
  if (!s) throw new Error(translate("error.notLoggedIn"));
  const res = await fetch(`${s.baseUrl}/v0/management/plugins/cpa-kaname/status`, {
    headers: { Authorization: `Bearer ${s.secretKey}` },
    cache: "no-store",
  });
  if (!res.ok) {
    throw new Error(
      res.status === 401
        ? translate("error.invalidManagementKey")
        : translate("error.connectFailed", { status: res.status }),
    );
  }
  return s;
}

export async function bootstrapFromPanel(): Promise<boolean> {
  if (IS_MOCK) return true;

  // 1. Reuse CPA Management Center's saved management key (enc::v2:: or enc::v1::).
  const panelAuth = readPanelAuth();
  if (panelAuth) {
    setSession(panelAuth.apiBase, panelAuth.managementKey, false);
    try {
      await verifySession();
      return true;
    } catch {
      clearSession();
    }
  }

  // 2. Fallback to tab-scoped sessionStorage cache (covers CPA sessions without "remember password").
  const cached = loadSessionCache();
  if (cached) {
    setSession(cached.baseUrl, cached.secretKey, false);
    try {
      await verifySession();
      return true;
    } catch {
      clearSession();
    }
  }

  return false;
}
