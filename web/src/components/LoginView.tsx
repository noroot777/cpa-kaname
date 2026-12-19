import { useState } from "react";
import { detectCpaBaseUrl, isEmbedded } from "../store/panelAuth";
import { setSession, verifyCredentials } from "../store/session";
import { LOCALE_LABELS, SUPPORTED_LOCALES, useI18n } from "../i18n";

export default function LoginView() {
  const [baseUrl, setBaseUrl] = useState(() => detectCpaBaseUrl());
  const [secretKey, setSecretKey] = useState("");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const { locale, setLocale, t } = useI18n();
  const embedded = isEmbedded();

  async function onSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (loading) return;
    setLoading(true);
    setError("");
    try {
      const verified = await verifyCredentials(baseUrl, secretKey);
      setSession(verified.baseUrl, verified.secretKey, true);
    } catch (err) {
      setError(err instanceof Error ? err.message : t("login.verifyFailed"));
    } finally {
      setLoading(false);
    }
  }

  return (
    <div style={{ minHeight: "100vh", display: "grid", placeItems: "center", padding: 20 }}>
      <section className="billing-panel" style={{ width: "min(390px, 100%)" }}>
        <div className="billing-panel-header" style={{ marginBottom: 16 }}>
          <h1 style={{ fontSize: 18, fontWeight: 650, margin: 0 }}>CPA Kaname</h1>
          {!embedded && (
            <div className="console-segmented" role="group" aria-label={t("nav.langAria")}>
              {SUPPORTED_LOCALES.map((loc) => (
                <button
                  key={loc}
                  type="button"
                  aria-pressed={locale === loc}
                  onClick={() => setLocale(loc, true)}
                >
                  {LOCALE_LABELS[loc]}
                </button>
              ))}
            </div>
          )}
        </div>
        <form onSubmit={onSubmit} style={{ display: "grid", gap: 14 }}>
          <label className="billing-field" style={{ margin: 0 }}>
            {t("login.cpaUrl")}
            <input
              className="billing-input billing-mono"
              required
              value={baseUrl}
              onChange={(e) => setBaseUrl(e.target.value)}
            />
          </label>
          <label className="billing-field" style={{ margin: 0 }}>
            {t("login.managementKey")}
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
            {loading ? t("login.connecting") : t("login.submit")}
          </button>
        </form>
      </section>
    </div>
  );
}
