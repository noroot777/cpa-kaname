import { afterEach, describe, expect, it, vi } from "vitest";
import { deobfuscateData, detectCpaBaseUrl, obfuscateDataV1, obfuscateDataV2, readPanelAuth } from "./panelAuth";

function createMemoryStorage(): Storage {
  const map = new Map<string, string>();
  return {
    get length() {
      return map.size;
    },
    clear: () => map.clear(),
    getItem: (key: string) => map.get(key) ?? null,
    key: (index: number) => [...map.keys()][index] ?? null,
    removeItem: (key: string) => {
      map.delete(key);
    },
    setItem: (key: string, value: string) => {
      map.set(key, String(value));
    },
  };
}

describe("panelAuth", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("strips /v0/resource/plugins/... while preserving reverse-proxy subpath", () => {
    window.history.replaceState(null, "", "/cpa/v0/resource/plugins/cpa-kaname/index.html");
    expect(detectCpaBaseUrl()).toBe(`${window.location.origin}/cpa`);

    window.history.replaceState(null, "", "/v0/resource/plugins/cpa-kaname/index.html");
    expect(detectCpaBaseUrl()).toBe(window.location.origin);
  });

  it("decodes both CPA enc::v2:: and legacy enc::v1:: auth payloads", () => {
    const storage = createMemoryStorage();
    vi.stubGlobal("localStorage", storage);

    const sample = JSON.stringify({
      state: { apiBase: window.location.origin, managementKey: "secret-mgmt-key" },
      version: 1,
    });
    const v2 = obfuscateDataV2(sample);
    const v1 = obfuscateDataV1(sample);

    expect(v2.startsWith("enc::v2::")).toBe(true);
    expect(v1.startsWith("enc::v1::")).toBe(true);
    expect(deobfuscateData(v2)).toBe(sample);
    expect(deobfuscateData(v1)).toBe(sample);

    window.history.replaceState(null, "", "/cpa/v0/resource/plugins/cpa-kaname/index.html");
    storage.setItem("cli-proxy-auth", v2);
    const auth = readPanelAuth();
    expect(auth).toEqual({
      apiBase: `${window.location.origin}/cpa`,
      managementKey: "secret-mgmt-key",
    });
  });
});
