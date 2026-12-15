// Writes .br and .gz siblings for text assets, so the Go server can send them
// precompressed without spending CPU per request.
import { readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join, extname } from "node:path";
import { fileURLToPath } from "node:url";
import { brotliCompressSync, gzipSync, constants } from "node:zlib";

const root = new URL("../../internal/web/dist/", import.meta.url);
const exts = new Set([".js", ".css", ".html", ".svg", ".json", ".txt"]);

function walk(dir) {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) {
      walk(p);
      continue;
    }
    if (!exts.has(extname(p)) || name === "index.html") continue; // index.html is served from memory
    const data = readFileSync(p);
    if (data.length < 1024) continue;
    writeFileSync(p + ".br", brotliCompressSync(data, { params: { [constants.BROTLI_PARAM_QUALITY]: 11 } }));
    writeFileSync(p + ".gz", gzipSync(data, { level: 9 }));
  }
}

walk(fileURLToPath(root));

// Vite empties the folder; keep the placeholder so a fresh clone still builds without Node.
writeFileSync(join(fileURLToPath(root), ".gitkeep"), "");
