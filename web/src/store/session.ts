import { deobfuscateData, detectCpaBaseUrl, obfuscateDataV2, readPanelAuth } from "./panelAuth";
import { translate } from "../i18n";

export interface Session {
  baseUrl: string;
  secretKey: string;
}

const IS_MOCK = import.meta.env.VITE_MOCK === "1";
const SESSION_CACHE_KEY = "cpa-kaname-session";
const VERIFY_TIMEOUT_MS = 12_000;

let current: Session | null = IS_MOCK
  ? { baseUrl: "http://mock.local", secretKey: "mock-secret" }
  : null;
let sessionGeneration = 1;

const listeners = new Set<() => void>();

export function normalizeBaseUrl(url: string): string {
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
        baseUrl: normalizeBaseUrl(typeof parsed.baseUrl === "string" ? parsed.baseUrl : ""),
        secretKey: parsed.secretKey.trim(),
      };
    }
  } catch {
    // Ignore malformed cache.
  }
  return null;
}

export function getSessionGeneration(): number {
  return sessionGeneration;
}

export function setSession(baseUrl: string, secretKey: string, persistCache = true): Session {
  sessionGeneration++;
  current = {
    baseUrl: normalizeBaseUrl(baseUrl),
    secretKey: secretKey.trim(),
  };
  if (persistCache && !IS_MOCK) saveSessionCache(current);
  emit();
  return current;
}

/** Publish a session only if no newer session change occurred since expectedGen. */
export function setSessionIfGeneration(
  expectedGen: number,
  baseUrl: string,
  secretKey: string,
  persistCache = true,
): boolean {
  if (sessionGeneration !== expectedGen) return false;
  setSession(baseUrl, secretKey, persistCache);
  return true;
}

export function clearSession(): void {
  sessionGeneration++;
  current = null;
  if (!IS_MOCK) saveSessionCache(null);
  emit();
}

/** Clear session only if no newer session has been established since expectedGen. */
export function clearSessionIfGeneration(expectedGen: number): void {
  if (sessionGeneration !== expectedGen) return;
  clearSession();
}

/** Clear stored session cache only if no newer session change occurred since expectedGen. */
export function clearSessionCacheIfGeneration(expectedGen: number): void {
  if (sessionGeneration !== expectedGen) return;
  if (!IS_MOCK) saveSessionCache(null);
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

/**
 * Verify candidate credentials BEFORE publishing them to live session state so
 * LoginView stays mounted on error and displays the failure reason cleanly.
 */
export async function verifyCredentials(
  baseUrl: string,
  secretKey: string,
  timeoutMs = VERIFY_TIMEOUT_MS,
  externalSignal?: AbortSignal,
): Promise<Session> {
  const candidate: Session = {
    baseUrl: normalizeBaseUrl(baseUrl),
    secretKey: secretKey.trim(),
  };
  if (IS_MOCK) return candidate;
  if (!candidate.secretKey) throw new Error(translate("error.notLoggedIn"));

  const ac = new AbortController();
  let timedOut = false;
  const onExternalAbort = () => ac.abort();
  if (externalSignal) {
    if (externalSignal.aborted) {
      ac.abort();
    } else {
      externalSignal.addEventListener("abort", onExternalAbort, { once: true });
    }
  }
  const timer = globalThis.setTimeout(() => {
    timedOut = true;
    ac.abort();
  }, timeoutMs);

  try {
    const res = await fetch(`${candidate.baseUrl}/v0/management/plugins/cpa-kaname/status`, {
      headers: { Authorization: `Bearer ${candidate.secretKey}` },
      cache: "no-store",
      signal: ac.signal,
    });
    if (!res.ok) {
      throw new Error(
        res.status === 401
          ? translate("error.invalidManagementKey")
          : translate("error.connectFailed", { status: res.status }),
      );
    }
    return candidate;
  } catch (err) {
    if (timedOut) {
      throw new Error(translate("error.requestTimeout"));
    }
    throw err;
  } finally {
    globalThis.clearTimeout(timer);
    if (externalSignal) externalSignal.removeEventListener("abort", onExternalAbort);
  }
}

export async function verifySession(signal?: AbortSignal): Promise<Session> {
  if (IS_MOCK && current) return current;
  const s = current;
  if (!s) throw new Error(translate("error.notLoggedIn"));
  return verifyCredentials(s.baseUrl, s.secretKey, VERIFY_TIMEOUT_MS, signal);
}

/**
 * Attempt automatic panel-key authentication guarded by AbortSignal and session generation
 * so overlapping/superseded bootstraps (e.g. StrictMode double-mount or manual login/logout)
 * can never overwrite or clear a newer session.
 */
export async function bootstrapFromPanel(signal?: AbortSignal): Promise<boolean> {
  if (IS_MOCK) return true;
  const startGen = getSessionGeneration();

  const isStale = () => Boolean(signal?.aborted) || getSessionGeneration() !== startGen;

  // 1. Reuse CPA Management Center's saved management key (enc::v2:: or enc::v1::).
  const panelAuth = readPanelAuth();
  if (panelAuth) {
    try {
      const verified = await verifyCredentials(panelAuth.apiBase, panelAuth.managementKey, VERIFY_TIMEOUT_MS, signal);
      if (isStale()) return false;
      return setSessionIfGeneration(startGen, verified.baseUrl, verified.secretKey, false);
    } catch {
      if (isStale()) return false;
    }
  }

  // 2. Fallback to tab-scoped sessionStorage cache (covers CPA sessions without "remember password").
  const cached = loadSessionCache();
  if (cached) {
    try {
      const verified = await verifyCredentials(cached.baseUrl, cached.secretKey, VERIFY_TIMEOUT_MS, signal);
      if (isStale()) return false;
      return setSessionIfGeneration(startGen, verified.baseUrl, verified.secretKey, false);
    } catch {
      if (isStale()) return false;
      clearSessionCacheIfGeneration(startGen);
    }
  }

  return false;
}
