import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  clearSession,
  clearSessionIfGeneration,
  getSession,
  getSessionGeneration,
  isAuthed,
  setSession,
  verifyCredentials,
} from "./session";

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

describe("session generation & credential verification", () => {
  beforeEach(() => {
    vi.stubGlobal("sessionStorage", createMemoryStorage());
    clearSession();
  });

  afterEach(() => {
    clearSession();
    vi.unstubAllGlobals();
  });

  it("does not publish session when verifyCredentials fails with 401", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(new Response(null, { status: 401 })),
    );

    await expect(verifyCredentials("https://example.test", "wrong-key")).rejects.toThrow();
    expect(isAuthed()).toBe(false);
    expect(getSession()).toBeNull();
  });

  it("ignores stale clearSessionIfGeneration after a newer session is established", () => {
    setSession("https://example.test", "old-key", false);
    const oldGen = getSessionGeneration();

    setSession("https://example.test", "new-key", false);
    const newGen = getSessionGeneration();
    expect(newGen).toBeGreaterThan(oldGen);

    // Late 401 from old session must NOT clear the new session.
    clearSessionIfGeneration(oldGen);
    expect(isAuthed()).toBe(true);
    expect(getSession()?.secretKey).toBe("new-key");

    // Matching generation DOES clear the session.
    clearSessionIfGeneration(newGen);
    expect(isAuthed()).toBe(false);
  });

  it("aborts hung verifyCredentials requests on timeout", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(
        (_url: string, init?: RequestInit) =>
          new Promise((_resolve, reject) => {
            init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
          }),
      ),
    );

    await expect(verifyCredentials("https://example.test", "slow-key", 25)).rejects.toThrow();
  });
});
