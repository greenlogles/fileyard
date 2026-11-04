import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The build output is embedded into the Go binary at compile time, so it must
// be fully self-contained: no CDN references, no external fonts.
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: "dist",
    emptyOutDir: true,
    // Content-hashed names let the server mark /assets/* immutable.
    assetsDir: "assets",
  },
  server: {
    // `npm run dev` proxies to a locally running fileyard so the UI can be
    // iterated on without rebuilding the binary.
    proxy: {
      "/api": "http://127.0.0.1:8080",
      "/healthz": "http://127.0.0.1:8080",
    },
  },
});
