import { useEffect, useRef, useState } from "react";
import { detectCpaBaseUrl, isEmbedded } from "../store/panelAuth";
import { getSessionGeneration, setSessionIfGeneration, verifyCredentials } from "../store/session";
import { LOCALE_LABELS, SUPPORTED_LOCALES, useI18n } from "../i18n";

export default function LoginView() {
  const [baseUrl, setBaseUrl] = useState(() => detectCpaBaseUrl());
  const [secretKey, setSecretKey] = useState("");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const { locale, setLocale, t } = useI18n();
  const embedded = isEmbedded();

  const submitSeqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    return () => {
      submitSeqRef.current += 1;
      abortRef.current?.abort();
    };
  }, []);

  async function onSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (loading) return;
    submitSeqRef.current += 1;
    const seq = submitSeqRef.current;
    const startGen = getSessionGeneration();
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;

    setLoading(true);
    setError("");
    try {
      const verified = await verifyCredentials(baseUrl, secretKey, undefined, ac.signal);
      if (ac.signal.aborted || seq !== submitSeqRef.current) return;
      setSessionIfGeneration(startGen, verified.baseUrl, verified.secretKey, true);
    } catch (err) {
      if (ac.signal.aborted || seq !== submitSeqRef.current) return;
      setError(err instanceof Error ? err.message : t("login.verifyFailed"));
    } finally {
      if (!ac.signal.aborted && seq === submitSeqRef.current) {
        setLoading(false);
      }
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
