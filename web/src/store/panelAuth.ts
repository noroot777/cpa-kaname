// Reuses CPA management panel's saved management key when loaded as a same-origin iframe.
// Supports both CPA's current enc::v2:: (salt|host) and legacy enc::v1:: (salt|host|userAgent)
// obfuscation schemes under localStorage["cli-proxy-auth"].

const ENC_V2_PREFIX = "enc::v2::";
const ENC_V1_PREFIX = "enc::v1::";
const SECRET_SALT = "cli-proxy-api-webui::secure-storage";
const STORAGE_KEY = "cli-proxy-auth";

export interface PanelAuth {
  apiBase: string;
  managementKey: string;
}

function getKeyBytes(includeUserAgent: boolean): Uint8Array {
  try {
    const host = window.location.host;
    const raw = includeUserAgent
      ? `${SECRET_SALT}|${host}|${navigator.userAgent}`
      : `${SECRET_SALT}|${host}`;
    return new TextEncoder().encode(raw);
  } catch {
    return new TextEncoder().encode(SECRET_SALT);
  }
}

function xorBytes(data: Uint8Array, keyBytes: Uint8Array): Uint8Array {
  const out = new Uint8Array(data.length);
  for (let i = 0; i < data.length; i++) {
    out[i] = data[i] ^ keyBytes[i % keyBytes.length];
  }
  return out;
}

function toBase64(bytes: Uint8Array): string {
  let bin = "";
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
  return btoa(bin);
}

function fromBase64(b64: string): Uint8Array {
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

export function obfuscateDataV2(value: string): string {
  if (!value) return value;
  try {
    return `${ENC_V2_PREFIX}${toBase64(xorBytes(new TextEncoder().encode(value), getKeyBytes(false)))}`;
  } catch {
    return value;
  }
}

export function obfuscateDataV1(value: string): string {
  if (!value) return value;
  try {
    return `${ENC_V1_PREFIX}${toBase64(xorBytes(new TextEncoder().encode(value), getKeyBytes(true)))}`;
  } catch {
    return value;
  }
}

export function deobfuscateData(payload: string): string {
  if (!payload) return payload;
  const isV2 = payload.startsWith(ENC_V2_PREFIX);
  const isV1 = payload.startsWith(ENC_V1_PREFIX);
  if (!isV2 && !isV1) return payload;
  try {
    const encrypted = fromBase64(payload.slice(9));
    return new TextDecoder().decode(xorBytes(encrypted, getKeyBytes(isV1)));
  } catch {
    return payload;
  }
}

export function isEmbedded(): boolean {
  try {
    return window.self !== window.top;
  } catch {
    return false;
  }
}

/**
 * Detects CPA base URL including any reverse-proxy subpath (e.g. https://host/cpa)
 * by stripping /v0/resource/plugins/... from window.location.pathname.
 */
export function detectCpaBaseUrl(): string {
  const marker = "/v0/resource/plugins/";
  const idx = window.location.pathname.indexOf(marker);
  if (idx >= 0) {
    return window.location.origin + window.location.pathname.slice(0, idx);
  }
  return window.location.origin;
}

function extractAuth(parsed: unknown): PanelAuth | null {
  if (!parsed || typeof parsed !== "object") return null;
  const root = parsed as Record<string, unknown>;
  const state = (root.state as Record<string, unknown> | undefined) ?? root;
  const managementKey = typeof state.managementKey === "string" ? state.managementKey.trim() : "";
  let apiBase = typeof state.apiBase === "string" ? state.apiBase.trim().replace(/\/+$/, "") : "";
  if (!managementKey) return null;

  // Prefer subpath-detected base URL when CPA is behind a reverse proxy like /cpa/.
  const detected = detectCpaBaseUrl();
  if (!apiBase || apiBase === window.location.origin) {
    apiBase = detected;
  }
  return { apiBase, managementKey };
}

export function readPanelAuth(): PanelAuth | null {
  let raw: string | null;
  try {
    raw = localStorage.getItem(STORAGE_KEY);
  } catch {
    return null;
  }
  if (!raw) return null;
  try {
    const decoded = deobfuscateData(raw);
    return extractAuth(JSON.parse(decoded));
  } catch {
    return null;
  }
}
