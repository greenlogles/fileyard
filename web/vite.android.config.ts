import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The note editor for the Android app's WebView. Built into the APK's assets
// by the Gradle task in clients/android/app, never into the server's embed
// directory. Relative base: the page is served from the app's asset origin.
export default defineConfig({
  plugins: [react()],
  base: "./",
  publicDir: false,
  build: {
    outDir: "dist-android",
    emptyOutDir: true,
    assetsDir: "assets",
    rollupOptions: { input: "notes-android.html" },
  },
});
