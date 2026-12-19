import { useEffect, useState } from "react";
import zhCN, { type MessageKey } from "./locales/zh-CN";
import zhTW from "./locales/zh-TW";
import en from "./locales/en";
import ru from "./locales/ru";

export type { MessageKey };
export type Locale = "zh-CN" | "zh-TW" | "en" | "ru";

export const SUPPORTED_LOCALES: readonly Locale[] = ["zh-CN", "zh-TW", "en", "ru"] as const;

export const LOCALE_LABELS: Record<Locale, string> = {
  "zh-CN": "简体",
  "zh-TW": "繁體",
  en: "EN",
  ru: "RU",
};

const FALLBACK: Locale = "zh-CN";
const STANDALONE_STORAGE_KEY = "cpa-kaname-locale";

const MESSAGES: Record<Locale, Record<MessageKey, string>> = {
  "zh-CN": zhCN,
  "zh-TW": zhTW,
  en,
  ru,
};

export function isSupportedLocale(value: string): value is Locale {
  return (SUPPORTED_LOCALES as readonly string[]).includes(value);
}

/** Normalize BCP-47 tags (e.g. "en-US", "zh-HK", "zh-Hant", "ru-RU") into a supported Locale. */
export function normalizeLocale(raw: string | null | undefined): Locale | null {
  if (!raw) return null;
  const trimmed = raw.trim();
  if (!trimmed) return null;
  if (isSupportedLocale(trimmed)) return trimmed;
  const lower = trimmed.toLowerCase().replace(/_/g, "-");
  if (lower === "zh-tw" || lower === "zh-hk" || lower === "zh-mo" || lower.startsWith("zh-hant")) {
    return "zh-TW";
  }
  if (lower.startsWith("zh")) return "zh-CN";
  if (lower.startsWith("ru")) return "ru";
  if (lower.startsWith("en")) return "en";
  return null;
}

let current: Locale = FALLBACK;
const listeners = new Set<() => void>();

function applyDocumentMeta(loc: Locale): void {
  if (typeof document === "undefined") return;
  document.documentElement.setAttribute("lang", loc);
  document.title = MESSAGES[loc]["app.title"] ?? MESSAGES[FALLBACK]["app.title"];
}

function emit(): void {
  for (const fn of listeners) fn();
}

export function getLocale(): Locale {
  return current;
}

export function setLocale(loc: Locale, persistStandalone = false): void {
  if (!isSupportedLocale(loc)) return;
  if (persistStandalone) {
    try {
      localStorage.setItem(STANDALONE_STORAGE_KEY, loc);
    } catch {
      // Ignore storage failures in restricted contexts.
    }
  }
  const changed = loc !== current;
  current = loc;
  applyDocumentMeta(loc);
  if (changed) emit();
}

export function readStandaloneLocale(): Locale | null {
  try {
    return normalizeLocale(localStorage.getItem(STANDALONE_STORAGE_KEY));
  } catch {
    return null;
  }
}

export function subscribe(fn: () => void): () => void {
  listeners.add(fn);
  return () => {
    listeners.delete(fn);
  };
}

function interpolate(template: string, vars?: Record<string, string | number>): string {
  if (!vars) return template;
  return template.replace(/\{\{(\w+)\}\}/g, (match, name: string) => {
    const val = vars[name];
    return val === undefined || val === null ? match : String(val);
  });
}

export function translate(key: MessageKey, vars?: Record<string, string | number>): string {
  const table = MESSAGES[current];
  const template = table[key] ?? MESSAGES[FALLBACK][key] ?? key;
  return interpolate(template, vars);
}

export function useT() {
  const [, setTick] = useState(0);
  useEffect(() => subscribe(() => setTick((n) => (n + 1) % 1_000_000)), []);
  return translate;
}

export function useI18n() {
  const [, setTick] = useState(0);
  useEffect(() => subscribe(() => setTick((n) => (n + 1) % 1_000_000)), []);
  return {
    locale: current,
    setLocale,
    t: translate,
  };
}

export function _resetLocale(loc: Locale = FALLBACK): void {
  current = loc;
  applyDocumentMeta(loc);
  emit();
}

export { MESSAGES as _MESSAGES };
