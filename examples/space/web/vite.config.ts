import { defineConfig } from "vite";

export default defineConfig({
  server: {
    allowedHosts: ["localhost"],
    proxy: {
      "/ws": {
        target: "http://localhost:8080",
        ws: true,
      },
      // /auth/* HTTPS endpoints live on the Go backend; vite needs to
      // proxy them so credentials:'same-origin' fetches from the SPA
      // page (served by vite) reach the right host. Without this every
      // /auth/login etc. returns 404 from vite's static server.
      "/auth": {
        target: "http://localhost:8080",
      },
      // Operator diagnostics — heartbeat WebSocket + write-path stats, on
      // the coordinator's admin listener (not the gateway). Used by the
      // in-browser dev overlay (toggle ~) to A/B compare game frames
      // against a synthetic heartbeat. They need an admin session with the
      // admin.diagnostics grant: sign in at http://localhost:9101/admin/
      // first; the host-scoped session cookie then rides these requests.
      // Host is kept (no changeOrigin), so the WebSocket's same-origin
      // check sees the page's own origin.
      "/admin/api/diag": {
        target: "http://localhost:9101",
        ws: true,
      },
    },
    fs: {
      // Repository root. This client imports the shared TypeScript codec core
      // from pkg/quantize/ts, which is three levels up now that the example
      // lives at examples/space/web.
      allow: ["../../.."],
    },
  },
  resolve: {
    dedupe: ["@bufbuild/protobuf"],
  },
});
