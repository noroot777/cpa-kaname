import { isEmbedded } from "./panelAuth";

const THEME_ATTR = "data-theme";
const STORAGE_KEY = "cli-proxy-theme";

export type AppliedTheme = "light" | "white" | "dark";

let observer: MutationObserver | null = null;
let started = false;

function readParentTheme(): AppliedTheme | null {
  if (!isEmbedded()) return null;
  try {
    const raw = window.parent.document.documentElement.getAttribute(THEME_ATTR);
    if (raw === "white" || raw === "dark") return raw;
    return "light";
  } catch {
    return null;
  }
}

export function applyTheme(theme: AppliedTheme): void {
  const el = document.documentElement;
  if (theme === "white" || theme === "dark") {
    el.setAttribute(THEME_ATTR, theme);
  } else {
    el.removeAttribute(THEME_ATTR);
  }
}

export function initThemeSync(): void {
  if (started) return;
  started = true;
  applyTheme(readParentTheme() ?? "light");
  if (!isEmbedded()) return;
  try {
    const parentEl = window.parent.document.documentElement;
    observer = new MutationObserver(() => applyTheme(readParentTheme() ?? "light"));
    observer.observe(parentEl, { attributes: true, attributeFilter: [THEME_ATTR] });
    window.addEventListener("storage", (e) => {
      if (e.key === STORAGE_KEY) applyTheme(readParentTheme() ?? "light");
    });
  } catch {
    // Ignore cross-origin parent access failure.
  }
}
