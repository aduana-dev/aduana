import path from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vite"

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": path.resolve(import.meta.dirname, "./src") } },
  server: {
    port: 5173,
    strictPort: true,
    // Same origin as the UI, so the session cookie stays first-party.
    proxy: {
      "/api": { target: process.env.ADUANA_API_URL ?? "http://127.0.0.1:8080", changeOrigin: false },
      // MCP clients such as Claude Code, and the OAuth discovery documents they read first.
      "/mcp": { target: process.env.ADUANA_API_URL ?? "http://127.0.0.1:8080", changeOrigin: false },
      "/.well-known": { target: process.env.ADUANA_API_URL ?? "http://127.0.0.1:8080", changeOrigin: false },
      // The docs site (docs/, Astro) is served at /docs by aduana itself.
      "/docs": { target: process.env.ADUANA_DOCS_URL ?? "http://127.0.0.1:4321", ws: true },
    },
  },
})
