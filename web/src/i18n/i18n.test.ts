import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  _MESSAGES,
  _resetLocale,
  getLocale,
  normalizeLocale,
  setLocale,
  SUPPORTED_LOCALES,
  translate,
  type MessageKey,
} from "./index";
import { _teardownLangSync, parseStoredPanelLanguage, resolveLocale } from "./langSync";

function createMemoryStorage(): Storage {
  const store = new Map<string, string>();
  return {
    get length() {
      return store.size;
    },
    clear: () => store.clear(),
    getItem: (key: string) => (store.has(key) ? store.get(key)! : null),
    key: (index: number) => Array.from(store.keys())[index] ?? null,
    removeItem: (key: string) => {
      store.delete(key);
    },
    setItem: (key: string, value: string) => {
      store.set(key, String(value));
    },
  };
}

describe("i18n dictionary & translation", () => {
  beforeEach(() => {
    vi.stubGlobal("localStorage", createMemoryStorage());
    _resetLocale("zh-CN");
  });

  afterEach(() => {
    _teardownLangSync();
    vi.unstubAllGlobals();
    _resetLocale("zh-CN");
  });

  it("maintains full key parity and non-empty strings across all supported locales", () => {
    const baseKeys = Object.keys(_MESSAGES["zh-CN"]).sort() as MessageKey[];
    expect(baseKeys.length).toBeGreaterThan(100);

    for (const loc of SUPPORTED_LOCALES) {
      const keys = Object.keys(_MESSAGES[loc]).sort();
      expect(keys).toEqual(baseKeys);
      for (const k of baseKeys) {
        expect(_MESSAGES[loc][k].trim().length, `empty value for ${loc}.${k}`).toBeGreaterThan(0);
      }
    }
  });

  it("keeps placeholder variables consistent across all locales and forbids stray single-brace placeholders", () => {
    const baseKeys = Object.keys(_MESSAGES["zh-CN"]) as MessageKey[];
    const extractVars = (s: string) => [...s.matchAll(/\{\{(\w+)\}\}/g)].map((m) => m[1]).sort();
    const straySingleBrace = /(?<!\{)\{\w+\}(?!\})/;

    for (const k of baseKeys) {
      const expectedVars = extractVars(_MESSAGES["zh-CN"][k]);
      for (const loc of SUPPORTED_LOCALES) {
        const val = _MESSAGES[loc][k];
        expect(straySingleBrace.test(val), `unexpected single-brace placeholder in ${loc}.${k}: ${val}`).toBe(false);
        expect(extractVars(val), `placeholder mismatch for ${loc}.${k}`).toEqual(expectedVars);
      }
    }
    expect(translate("usage.overlapUncertain", { cost: "$10.00" })).toContain("$10.00");
    expect(translate("usage.overlapUncertain", { cost: "$10.00" })).not.toContain("{cost}");
  });

  it("interpolates variables and switches locale cleanly", () => {
    expect(translate("tokens.count", { count: 7 })).toBe("7 个令牌");

    setLocale("en");
    expect(getLocale()).toBe("en");
    expect(translate("tokens.count", { count: 7 })).toBe("7 tokens");
    expect(translate("drawer.weeklyRemaining", { mult: "1.5x" })).toBe("Weekly remaining / 1.5x");

    setLocale("zh-TW");
    expect(translate("tokens.count", { count: 7 })).toBe("7 個權杖");

    setLocale("ru");
    expect(translate("tokens.count", { count: 7 })).toBe("Ключей: 7");
  });

  it("normalizes BCP-47 language tags", () => {
    expect(normalizeLocale("zh-CN")).toBe("zh-CN");
    expect(normalizeLocale("zh-Hans-CN")).toBe("zh-CN");
    expect(normalizeLocale("zh-TW")).toBe("zh-TW");
    expect(normalizeLocale("zh-HK")).toBe("zh-TW");
    expect(normalizeLocale("zh-Hant")).toBe("zh-TW");
    expect(normalizeLocale("en-US")).toBe("en");
    expect(normalizeLocale("en_GB")).toBe("en");
    expect(normalizeLocale("ru-RU")).toBe("ru");
    expect(normalizeLocale("fr-FR")).toBeNull();
    expect(normalizeLocale("")).toBeNull();
  });

  it("parses CPA cli-proxy-language Zustand persist and legacy formats", () => {
    expect(parseStoredPanelLanguage(JSON.stringify({ state: { language: "en" }, version: 0 }))).toBe("en");
    expect(parseStoredPanelLanguage(JSON.stringify({ state: { language: "zh-TW" }, version: 0 }))).toBe("zh-TW");
    expect(parseStoredPanelLanguage(JSON.stringify({ language: "ru" }))).toBe("ru");
    expect(parseStoredPanelLanguage("en")).toBe("en");
    expect(parseStoredPanelLanguage('"zh-CN"')).toBe("zh-CN");
    expect(parseStoredPanelLanguage("invalid")).toBeNull();
  });

  it("resolves standalone locale from saved preference before navigator fallback", () => {
    setLocale("en", true);
    expect(resolveLocale()).toBe("en");

    localStorage.setItem("cpa-kaname-locale", "ru");
    expect(resolveLocale()).toBe("ru");
  });
});
