import type { IncomingMessage, ServerResponse } from "node:http"
import path from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig, type ProxyOptions } from "vite"

const apiURL = process.env.ADUANA_API_URL ?? "http://127.0.0.1:8080"
const docsURL = process.env.ADUANA_DOCS_URL ?? "http://127.0.0.1:4321"

// Astro's dev server serves its scripts, styles and assets at root paths such as /@vite/client,
// /@id/..., /node_modules/... and /src/..., without the /docs base. Those paths are this dev
// server's own, so the browser would get the UI's files (or a 404) and the docs' scripts, such as
// the one that draws diagrams, would never run. Astro answers the same paths under /docs too, so
// add /docs to them in every docs response on its way through.
const docsDevPaths = /(["'`(=]\s*)\/(@vite|@id|@fs|node_modules|src)\//g

// The docs build their absolute links (canonical, llms.txt) from a placeholder site URL, the same
// one the web image's nginx fills in for production. Swap it for the address the page was opened at.
const docsSitePlaceholder = "https://aduana-public-url.invalid"

function requestOrigin(req: IncomingMessage): string {
  const proto = String(req.headers["x-forwarded-proto"] ?? "http").split(",")[0].trim()
  return `${proto}://${req.headers.host}`
}

const docsProxy: ProxyOptions = {
  target: docsURL,
  ws: true,
  selfHandleResponse: true,
  configure: (proxy) => {
    proxy.on("proxyReq", (proxyReq) => proxyReq.setHeader("accept-encoding", "identity"))
    proxy.on("proxyRes", (proxyRes: IncomingMessage, req: IncomingMessage, res: ServerResponse) => {
      const type = String(proxyRes.headers["content-type"] ?? "")
      const headers = { ...proxyRes.headers }
      const code = /text\/html|javascript|text\/css/.test(type)
      if (!code && !/text\/plain|xml/.test(type)) {
        res.writeHead(proxyRes.statusCode ?? 502, headers)
        proxyRes.pipe(res)
        return
      }
      const chunks: Buffer[] = []
      proxyRes.on("data", (c: Buffer) => chunks.push(c))
      proxyRes.on("end", () => {
        let text = Buffer.concat(chunks).toString("utf8").replaceAll(docsSitePlaceholder, requestOrigin(req))
        if (code) text = text.replace(docsDevPaths, "$1/docs/$2/")
        const body = Buffer.from(text)
        delete headers["content-length"]
        delete headers["transfer-encoding"]
        delete headers["etag"]
        res.writeHead(proxyRes.statusCode ?? 502, { ...headers, "content-length": body.length })
        res.end(body)
      })
    })
  },
}

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": path.resolve(import.meta.dirname, "./src") } },
  server: {
    port: 5173,
    strictPort: true,
    // Dev only: accept any host, such as a dev tunnel or a LAN address.
    allowedHosts: true,
    // Same origin as the UI, so the session cookie stays first-party.
    proxy: {
      // ws: agents hold a websocket open at /api/v1/agent/connect, through a dev tunnel too.
      "/api": { target: apiURL, changeOrigin: false, ws: true },
      // MCP clients such as Claude Code, and the OAuth discovery documents they read first.
      "/mcp": { target: apiURL, changeOrigin: false },
      "/.well-known": { target: apiURL, changeOrigin: false },
      // The docs site (docs/, Astro) is served at /docs by aduana itself.
      "/docs": docsProxy,
    },
  },
})
