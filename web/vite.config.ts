import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import { viteSingleFile } from "vite-plugin-singlefile";

const cpaBase = process.env.VITE_CPA_BASE ?? "http://127.0.0.1:8317";
const base = process.env.VITE_HOSTED === "1"
  ? "/v0/resource/plugins/cpa-kaname/"
  : "/";

export default defineConfig({
  base,
  plugins: [react(), viteSingleFile()],
  build: {
    assetsInlineLimit: 100000000,
    cssCodeSplit: false,
    rollupOptions: {
      output: { inlineDynamicImports: true },
    },
  },
  server: {
    port: 5175,
    proxy: {
      "/v0/management": { target: cpaBase, changeOrigin: true },
      "/v0/resource": { target: cpaBase, changeOrigin: true },
    },
  },
});
