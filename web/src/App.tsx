import { useCallback, useEffect, useState } from "react";
import { bootstrapFromPanel, clearSession, isAuthed, subscribe } from "./store/session";
import { isEmbedded } from "./store/panelAuth";
import { applyTheme, type AppliedTheme } from "./store/themeSync";
import { LOCALE_LABELS, SUPPORTED_LOCALES, useI18n } from "./i18n";
import TokensView from "./components/TokensView";
import UsageOverview from "./components/UsageOverview";
import SettingsView from "./components/SettingsView";
import PersonalUsageView from "./components/PersonalUsageView";
import LoginView from "./components/LoginView";

type AdminTab = "tokens" | "usage" | "settings";
type RouteView = AdminTab | "personal";

function resolveRouteFromLocation(): RouteView {
  const params = new URLSearchParams(window.location.search);
  const view = (params.get("view") || params.get("page") || "").toLowerCase();
  if (view === "my-usage" || view === "personal") return "personal";

  const h = window.location.hash.toLowerCase();
  if (h.includes("my-usage") || h.includes("personal")) return "personal";
  if (h.includes("usage")) return "usage";
  if (h.includes("settings")) return "settings";
  return "tokens";
}

export default function App() {
  const [, setAuthTick] = useState(0);
  const [bootstrapped, setBootstrapped] = useState(false);
  const [view, setView] = useState<RouteView>(resolveRouteFromLocation);
  const [toastMsg, setToastMsg] = useState("");
  const [theme, setTheme] = useState<AppliedTheme>("light");
  const { locale, setLocale, t } = useI18n();

  const authed = isAuthed();
  const embedded = isEmbedded();

  useEffect(() => subscribe(() => setAuthTick((n) => n + 1)), []);

  useEffect(() => {
    const onHash = () => setView(resolveRouteFromLocation());
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, []);

  useEffect(() => {
    if (view === "personal" || authed || bootstrapped) return;
    const ac = new AbortController();
    void bootstrapFromPanel(ac.signal).finally(() => {
      if (!ac.signal.aborted) setBootstrapped(true);
    });
    return () => {
      ac.abort();
    };
  }, [view, authed, bootstrapped]);

  const toast = useCallback((msg: string) => {
    setToastMsg(msg);
  }, []);

  useEffect(() => {
    if (!toastMsg) return;
    const timer = window.setTimeout(() => setToastMsg(""), 2600);
    return () => window.clearTimeout(timer);
  }, [toastMsg]);

  const navigate = useCallback((next: AdminTab) => {
    setView(next);
    const hashMap: Record<AdminTab, string> = {
      tokens: "#/tokens",
      usage: "#/usage",
      settings: "#/settings",
    };
    window.history.replaceState(null, "", hashMap[next]);
  }, []);

  const switchTheme = (next: AppliedTheme) => {
    setTheme(next);
    applyTheme(next);
  };

  // Standalone personal usage view reachable directly via URL:
  // .../v0/resource/plugins/cpa-kaname/index.html#/my-usage
  // or .../v0/resource/plugins/cpa-kaname/index.html?view=my-usage
  if (view === "personal") {
    return (
      <div className="app-shell">
        <main className="app-main">
          <PersonalUsageView />
        </main>
      </div>
    );
  }

  if (!authed) {
    if (!bootstrapped) {
      return (
        <div style={{ minHeight: "100vh", display: "grid", placeItems: "center" }}>
          <p className="billing-note">{t("app.connecting")}</p>
        </div>
      );
    }
    return <LoginView />;
  }

  return (
    <div className="app-shell">
      <header className="app-topbar">
        <div className="app-topbar-inner">
          <nav className="app-nav-tabs" aria-label={t("nav.ariaLabel")}>
            <button type="button" className="app-nav-tab" aria-pressed={view === "tokens"} onClick={() => navigate("tokens")}>
              {t("nav.tokens")}
            </button>
            <button type="button" className="app-nav-tab" aria-pressed={view === "usage"} onClick={() => navigate("usage")}>
              {t("nav.usage")}
            </button>
            <button type="button" className="app-nav-tab" aria-pressed={view === "settings"} onClick={() => navigate("settings")}>
              {t("nav.settings")}
            </button>
          </nav>

          {!embedded && (
            <div className="app-topbar-right">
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
              <div className="console-segmented" role="group" aria-label={t("nav.themeAria")}>
                <button type="button" aria-pressed={theme === "light"} onClick={() => switchTheme("light")}>
                  {t("nav.themeLight")}
                </button>
                <button type="button" aria-pressed={theme === "white"} onClick={() => switchTheme("white")}>
                  {t("nav.themeWhite")}
                </button>
                <button type="button" aria-pressed={theme === "dark"} onClick={() => switchTheme("dark")}>
                  {t("nav.themeDark")}
                </button>
              </div>
              <button type="button" className="billing-button" onClick={() => clearSession()}>
                {t("nav.logout")}
              </button>
            </div>
          )}
        </div>
      </header>

      <main className="app-main">
        {view === "tokens" && <TokensView toast={toast} />}
        {view === "usage" && <UsageOverview />}
        {view === "settings" && <SettingsView toast={toast} />}
      </main>

      {toastMsg && (
        <div className="toast-pill" role="status" aria-live="polite">
          {toastMsg}
        </div>
      )}
    </div>
  );
}
