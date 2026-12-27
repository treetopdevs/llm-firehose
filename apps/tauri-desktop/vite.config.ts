import { defineConfig } from "vite";
import { execFile } from "node:child_process";
import { fileURLToPath } from "node:url";

// Vite options tailored for Tauri development.
export default defineConfig({
  // The local browser preview has no Tauri IPC. Use the same read-only
  // sidecar lookup, restricted to same-origin requests on the dev server.
  plugins: [
    {
      name: "firehose-local-thread",
      configureServer(server) {
        const arch = process.arch === "arm64" ? "aarch64" : "x86_64";
        const platform =
          process.platform === "darwin"
            ? "apple-darwin"
            : process.platform === "win32"
              ? "pc-windows-msvc.exe"
              : "unknown-linux-gnu";
        const binary = fileURLToPath(
          new URL(
            `./src-tauri/binaries/firehosed-${arch}-${platform}`,
            import.meta.url,
          ),
        );
        let busy = false;
        server.middlewares.use("/__firehose/thread", (req, res) => {
          const origin = "http://" + req.headers.host;
          const match = /^\/(codex|claude-code)\/([a-f0-9-]{36})$/i.exec(
            req.url ?? "",
          );
          res.setHeader("Cache-Control", "no-store");
          if (
            !match ||
            req.method !== "POST" ||
            !["http://localhost:1420", "http://127.0.0.1:1420"].includes(
              origin,
            ) ||
            req.headers.origin !== origin
          ) {
            res.writeHead(403).end();
            return;
          }
          if (busy) {
            res.writeHead(429).end();
            return;
          }
          busy = true;
          execFile(
            binary,
            ["t3-thread", match[1], match[2]],
            { timeout: 15000, maxBuffer: 4096 },
            (err, stdout) => {
              busy = false;
              res
                .writeHead(err ? 503 : 200, { "Content-Type": "text/plain" })
                .end(err ? "" : stdout.trim());
            },
          );
        });
      },
    },
  ],
  clearScreen: false,
  server: {
    port: 1420,
    strictPort: true,
  },
  envPrefix: ["VITE_", "TAURI_"],
  build: {
    target: "es2022",
    sourcemap: !!process.env.TAURI_ENV_DEBUG,
  },
});
