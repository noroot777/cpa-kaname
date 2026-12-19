import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "./styles/tokens.css";
import "./styles/console.css";
import "./styles/components.css";
import { initThemeSync } from "./store/themeSync";
import { initLangSync } from "./i18n/langSync";
import App from "./App";

initThemeSync();
initLangSync();

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
