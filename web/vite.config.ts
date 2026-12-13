import path from "node:path";
import { fileURLToPath } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

const root = path.dirname(fileURLToPath(import.meta.url));

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      "@": path.join(root, "src"),
      "@novnc/novnc/core/rfb": path.join(root, "node_modules/@novnc/novnc/core/rfb.js"),
      "@novnc/novnc/lib/rfb.js": path.join(root, "node_modules/@novnc/novnc/core/rfb.js"),
    },
  },
  build: {
    outDir: "../internal/server/dist",
    emptyOutDir: true,
  },
  server: {
    proxy: {
      "/api": {
        target: "http://127.0.0.1:8090",
        changeOrigin: true,
      },
      "/ws": {
        target: "ws://127.0.0.1:8090",
        ws: true,
        changeOrigin: true,
      },
    },
  },
});
