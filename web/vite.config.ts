import { readdirSync, rmSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { defineConfig, type Plugin } from 'vite';
import react from '@vitejs/plugin-react';

const distDir = fileURLToPath(new URL('./dist', import.meta.url));

// Vite's emptyOutDir would also delete the committed dist/.gitkeep, which go:embed needs
// (web/embed.go). Clear the build output by hand and keep that one file.
function keepGitkeep(): Plugin {
  return {
    name: 'keep-gitkeep',
    apply: 'build',
    buildStart() {
      for (const entry of readdirSync(distDir)) {
        if (entry !== '.gitkeep') rmSync(`${distDir}/${entry}`, { recursive: true, force: true });
      }
    },
  };
}

// /api is proxied to the portal (or the shared mock in e2e). Dev and preview both proxy.
const target = process.env.STATUS_API_URL ?? 'http://127.0.0.1:8090';
const proxy = { '/api': { target, changeOrigin: true } };

// Headers for `vite preview`, so the e2e suite runs the page under the policy the
// portal will send. The app has no inline scripts or styles, so none of these need hashes.
const securityHeaders = {
  'Content-Security-Policy': "default-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'",
  'X-Content-Type-Options': 'nosniff',
  'Referrer-Policy': 'no-referrer',
};

export default defineConfig({
  plugins: [react(), keepGitkeep()],
  build: { emptyOutDir: false },
  server: { proxy },
  preview: { proxy, headers: securityHeaders },
});
