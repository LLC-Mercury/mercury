import { defineConfig } from "vite";

// The website widget: one self-contained script, built into the same folder as
// the console and served at /embed.js. Run after the console build, which
// empties the folder.
export default defineConfig({
  define: { "process.env.NODE_ENV": '"production"' },
  build: {
    outDir: "../internal/web/dist",
    emptyOutDir: false,
    target: "es2020",
    cssCodeSplit: false,
    reportCompressedSize: true,
    lib: { entry: "src/widget/index.tsx", name: "MercuryWidget", formats: ["iife"], fileName: () => "embed.js" },
  },
});
