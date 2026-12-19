import { useCallback, useEffect, useState } from "react";
import { bootstrapFromPanel, clearSession, isAuthed, subscribe } from "./store/session";
import { isEmbedded } from "./store/panelAuth";
import { applyTheme, type AppliedTheme } from "./store/themeSync";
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
    let alive = true;
    void bootstrapFromPanel().finally(() => {
      if (alive) setBootstrapped(true);
    });
    return () => {
      alive = false;
    };
  }, [view, authed, bootstrapped]);

  const toast = useCallback((msg: string) => {
    setToastMsg(msg);
  }, []);

  useEffect(() => {
    if (!toastMsg) return;
    const t = window.setTimeout(() => setToastMsg(""), 2600);
    return () => window.clearTimeout(t);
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
          <p className="billing-note">正在连接 CPA 管理面板…</p>
        </div>
      );
    }
    return <LoginView />;
  }

  return (
    <div className="app-shell">
      <header className="app-topbar">
        <div className="app-topbar-inner">
          <nav className="app-nav-tabs" aria-label="主导航">
            <button type="button" className="app-nav-tab" aria-pressed={view === "tokens"} onClick={() => navigate("tokens")}>
              令牌与额度
            </button>
            <button type="button" className="app-nav-tab" aria-pressed={view === "usage"} onClick={() => navigate("usage")}>
              用量概览
            </button>
            <button type="button" className="app-nav-tab" aria-pressed={view === "settings"} onClick={() => navigate("settings")}>
              计费设置
            </button>
          </nav>

          {!embedded && (
            <div className="app-topbar-right">
              <div className="console-segmented" role="group" aria-label="主题预览">
                <button type="button" aria-pressed={theme === "light"} onClick={() => switchTheme("light")}>
                  暖纸
                </button>
                <button type="button" aria-pressed={theme === "white"} onClick={() => switchTheme("white")}>
                  纯白
                </button>
                <button type="button" aria-pressed={theme === "dark"} onClick={() => switchTheme("dark")}>
                  深色
                </button>
              </div>
              <button type="button" className="billing-button" onClick={() => clearSession()}>
                退出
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
