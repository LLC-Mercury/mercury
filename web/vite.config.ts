import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The build goes straight into the Go embed folder, so `go build` ships it.
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: "../internal/web/dist",
    emptyOutDir: true,
    target: "es2022",
    cssCodeSplit: true,
    reportCompressedSize: true,
  },
  server: {
    port: 5173,
    proxy: {
      // Without changeOrigin the Host header stays localhost:5173, so the API's
      // same-origin check passes in dev with no special configuration.
      "/api": { target: "http://localhost:8080" },
    },
  },
});
