import { isEmbedded } from "../store/panelAuth";
import { getLocale, normalizeLocale, readStandaloneLocale, setLocale, type Locale } from "./index";

const PANEL_LANG_STORAGE_KEY = "cli-proxy-language";

let observer: MutationObserver | null = null;
let storageHandler: ((e: StorageEvent) => void) | null = null;
let started = false;

/**
 * Parse CPA Management Center's `cli-proxy-language` localStorage value.
 * Supports Zustand persist JSON envelopes (`{"state":{"language":"en"},"version":0}`),
 * flat JSON (`{"language":"en"}`), or legacy raw locale strings (`"en"`).
 */
export function parseStoredPanelLanguage(raw: string): Locale | null {
  if (!raw) return null;
  try {
    const parsed = JSON.parse(raw) as
      | { state?: { language?: unknown }; language?: unknown }
      | string
      | unknown;
    const fromState = (parsed as { state?: { language?: unknown } })?.state?.language;
    const fromTop = (parsed as { language?: unknown })?.language;
    const candidate =
      typeof fromState === "string"
        ? fromState
        : typeof fromTop === "string"
          ? fromTop
          : typeof parsed === "string"
            ? parsed
            : null;
    return normalizeLocale(candidate);
  } catch {
    return normalizeLocale(raw);
  }
}

function readParentLang(): Locale | null {
  if (!isEmbedded()) return null;
  try {
    return normalizeLocale(window.parent.document.documentElement.getAttribute("lang"));
  } catch {
    return null;
  }
}

function readStoredPanelLang(): Locale | null {
  try {
    const raw = localStorage.getItem(PANEL_LANG_STORAGE_KEY);
    if (!raw) return null;
    return parseStoredPanelLanguage(raw);
  } catch {
    return null;
  }
}

function readQueryLang(): Locale | null {
  if (typeof window === "undefined") return null;
  try {
    const params = new URLSearchParams(window.location.search);
    return normalizeLocale(params.get("lang"));
  } catch {
    return null;
  }
}

function readNavigatorLang(): Locale | null {
  if (typeof navigator === "undefined") return null;
  const candidates = Array.isArray(navigator.languages) && navigator.languages.length > 0
    ? navigator.languages
    : navigator.language
      ? [navigator.language]
      : [];
  for (const tag of candidates) {
    const norm = normalizeLocale(tag);
    if (norm) return norm;
  }
  return null;
}

export function resolveLocale(): Locale {
  if (isEmbedded()) {
    return readParentLang() ?? readStoredPanelLang() ?? readNavigatorLang() ?? "zh-CN";
  }
  return readQueryLang() ?? readStandaloneLocale() ?? readNavigatorLang() ?? "zh-CN";
}

function sync(): void {
  const next = resolveLocale();
  if (next !== getLocale()) {
    setLocale(next, false);
  } else {
    // Ensure document lang/title are applied on initial load even when matching default.
    setLocale(next, false);
  }
}

/**
 * Sync plugin language with CPA Management Center when embedded, or resolve from
 * URL / standalone preference / browser language when opened directly.
 * Idempotent; call once before React mounts.
 */
export function initLangSync(): void {
  if (started) return;
  started = true;

  sync();

  if (!isEmbedded()) return;

  storageHandler = (e: StorageEvent) => {
    if (e.key === PANEL_LANG_STORAGE_KEY) sync();
  };
  window.addEventListener("storage", storageHandler);

  try {
    const parentEl = window.parent.document.documentElement;
    observer = new MutationObserver(() => sync());
    observer.observe(parentEl, { attributes: true, attributeFilter: ["lang"] });
  } catch {
    // Cross-origin parent: rely on storage listener backstop.
  }
}

export function _teardownLangSync(): void {
  observer?.disconnect();
  observer = null;
  if (storageHandler) {
    window.removeEventListener("storage", storageHandler);
    storageHandler = null;
  }
  started = false;
}
