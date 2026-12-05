import { defineConfig } from "vite";
import solid from "vite-plugin-solid";
import { resolve } from "node:path";

// Multi-entry config; each widget bundle is its own entry.
//
// `output.manualChunks` puts solid-js + solid-js/web + everything
// under widgets/shared/ into a single `shared` chunk that loads
// once across all widget entries.
export default defineConfig({
  root: __dirname,
  plugins: [solid()],
  build: {
    outDir: resolve(__dirname, "static/dist"),
    emptyOutDir: true,
    manifest: true,
    cssCodeSplit: true,
    // No dynamic-import preloading. vite's preload helper resolves a lazy
    // chunk's deps against base "/" (/chunks/...), not /static/dist/ where
    // the server mounts the bundle, so every lazy load 404'd its deps. The
    // deps a lazy chunk imports (the shared chunk) are already loaded by the
    // entry that imports it, and the page modulepreloads each entry's static
    // imports itself (ui/server assets.go modulePreloads).
    modulePreload: false,
    rollupOptions: {
      // Keep each entry's exports (e.g. action-panel's mount) — Vite app
      // builds default this to false, which tree-shakes exported-but-
      // uncalled functions. The shared bootstrap (Plan 4) imports mount,
      // so the facade must survive.
      preserveEntrySignatures: "strict",
      input: {
        bootstrap: resolve(__dirname, "widgets/shared/bootstrap.ts"),
        "action-panel": resolve(__dirname, "widgets/action-panel/index.ts"),
        "diff-viewer": resolve(__dirname, "widgets/diff-viewer/index.ts"),
        "live-patchsets": resolve(__dirname, "widgets/live-patchsets/index.ts"),
        "review-signals": resolve(__dirname, "widgets/review-signals/index.ts"),
        "review-layout": resolve(__dirname, "widgets/review-layout/index.ts"),
        "ui-tour": resolve(__dirname, "widgets/ui-tour/index.ts"),
        "home-review": resolve(__dirname, "widgets/home-review/index.ts"),
        "stack-overview": resolve(__dirname, "widgets/stack-overview/index.ts"),
        analytics: resolve(__dirname, "widgets/analytics/index.ts"),
        "site-search": resolve(__dirname, "widgets/site-search/index.ts"),
        "site-minimap": resolve(__dirname, "widgets/site-minimap/index.ts"),
        "contribution-chart": resolve(__dirname, "widgets/contribution-chart/index.ts"),
      },
      output: {
        format: "es",
        entryFileNames: "[name]-[hash].js",
        chunkFileNames: "chunks/[name]-[hash].js",
        assetFileNames: "assets/[name]-[hash][extname]",
        manualChunks(id) {
          if (id.includes("node_modules/solid-js")) {
            return "shared";
          }
          if (id.includes("/widgets/shared/")) {
            return "shared";
          }
          // The land gates model and popover: the review bar's status
          // button and the stack overview's status cards both read it.
          if (
            /\/widgets\/action-panel\/(status|StatusButton|people|icons|headerChip)\.tsx?$/.test(id)
          ) {
            return "land-gates";
          }
          return undefined;
        },
      },
    },
  },
  server: {
    port: 5173,
    strictPort: true,
  },
});
