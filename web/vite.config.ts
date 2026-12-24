import { readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { gzipSync } from "node:zlib";
import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

const out = new URL("../internal/web/dist/", import.meta.url);

// The machine keeps the pages in its memory, so they get there compressed, and
// it sends them like that. Go embeds the folder, which git only knows empty.
const pack: Plugin = {
  name: "pack",
  apply: "build",
  closeBundle() {
    for (const name of readdirSync(out, { recursive: true, encoding: "utf8" })) {
      if (!/\.(html|js|css|svg)$/.test(name)) continue;
      const file = new URL(name, out);
      writeFileSync(new URL(`${name}.gz`, out), gzipSync(readFileSync(file), { level: 9 }));
      rmSync(file);
    }
    writeFileSync(new URL(".gitignore", out), "*\n!.gitignore\n");
  },
};

// The address of a machine, or of the invented one of go test. See docs/kernel.md.
const machine = process.env.CAPYBARA || "https://127.0.0.1:9443";

export default defineConfig({
  plugins: [react(), tailwindcss(), pack],
  build: {
    outDir: out.pathname,
    emptyOutDir: true,
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    chunkSizeWarningLimit: 1000,
  },
  server: { proxy: Object.fromEntries(["/v1", "/download"].map((path) => [path, { target: machine, secure: false }])) },
});
