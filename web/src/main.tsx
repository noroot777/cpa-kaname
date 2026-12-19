import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "./styles/console.css";
import { initThemeSync } from "./store/themeSync";
import App from "./App";

initThemeSync();

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
