import { useState } from "react";
import { detectCpaBaseUrl } from "../store/panelAuth";
import { clearSession, setSession, verifySession } from "../store/session";

export default function LoginView() {
  const [baseUrl, setBaseUrl] = useState(() => detectCpaBaseUrl());
  const [secretKey, setSecretKey] = useState("");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  async function onSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (loading) return;
    setLoading(true);
    setError("");
    setSession(baseUrl, secretKey, true);
    try {
      await verifySession();
    } catch (err) {
      clearSession();
      setError(err instanceof Error ? err.message : "验证失败");
    } finally {
      setLoading(false);
    }
  }

  return (
    <div style={{ minHeight: "100vh", display: "grid", placeItems: "center", padding: 20 }}>
      <section className="billing-panel" style={{ width: "min(390px, 100%)" }}>
        <h1 style={{ fontSize: 18, fontWeight: 650, margin: "0 0 16px" }}>CPA Kaname</h1>
        <form onSubmit={onSubmit} style={{ display: "grid", gap: 14 }}>
          <label className="billing-field" style={{ margin: 0 }}>
            CPA 地址
            <input
              className="billing-input billing-mono"
              required
              value={baseUrl}
              onChange={(e) => setBaseUrl(e.target.value)}
            />
          </label>
          <label className="billing-field" style={{ margin: 0 }}>
            管理密钥
            <input
              className="billing-input billing-mono"
              type="password"
              required
              autoFocus
              value={secretKey}
              onChange={(e) => setSecretKey(e.target.value)}
            />
          </label>
          {error && <div className="billing-error" role="alert">{error}</div>}
          <button type="submit" className="billing-button primary" disabled={loading}>
            {loading ? "连接中…" : "进入管理"}
          </button>
        </form>
      </section>
    </div>
  );
}
