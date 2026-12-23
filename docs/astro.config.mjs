// @ts-check
import starlight from "@astrojs/starlight"
import starlightCatppuccin from "@catppuccin/starlight"
import mermaid from "astro-mermaid"
import { defineConfig } from "astro/config"
import starlightLlmsTxt from "starlight-llms-txt"
import rebaseLinks from "./src/rebase-links.mjs"

const repo = process.env.ADUANA_REPO_URL?.replace(/\/$/, "")

// aduana serves these docs at /docs, and the content links there. The public site has its own
// domain and sets ADUANA_DOCS_BASE=/, which also rewrites those links at build time.
const docsBase = process.env.ADUANA_DOCS_BASE || "/docs"
if (!docsBase.startsWith("/")) throw new Error(`ADUANA_DOCS_BASE must start with "/", got "${docsBase}"`)
const base = docsBase.replace(/\/+$/, "")

const description =
  "aduana is an internal developer platform. Developers ship apps from a visual canvas without needing to know Kubernetes runs them."

// aduana serves these docs itself, at /docs on the same origin as the UI.
// Set ADUANA_DOCS_SITE to the platform's public URL when building for a real install.
export default defineConfig({
  site: process.env.ADUANA_DOCS_SITE ?? "http://localhost:5173",
  base: base || "/",
  // The UI's dev server proxies /docs here with the browser's Host header, so accept any host
  // (a dev tunnel, a LAN address) rather than only localhost.
  server: { port: 4321, host: true, allowedHosts: true },
  // Live reload through the UI's dev server, which forwards only /docs here.
  vite: { server: { hmr: { path: `${base}/__vite_hmr` } } },
  integrations: [
    // Must come before Starlight so it sees ```mermaid blocks first.
    mermaid({ autoTheme: true, enableLog: false }),
    rebaseLinks(base),
    starlight({
      title: "aduana",
      description,
      logo: { light: "./src/assets/brand/logo-light.svg", dark: "./src/assets/brand/logo-dark.svg" },
      customCss: ["./src/styles/brand.css"],
      // Click a diagram or screenshot to open it full screen and zoom. Served from public/ under the docs base.
      head: [
        { tag: "script", attrs: { src: `${base}/diagram-zoom.js`, defer: true } },
        { tag: "script", attrs: { src: `${base}/ask-claude.js`, defer: true } },
      ],
      // The repository the docs link to, if any; CI passes the one it builds from.
      ...(repo && {
        social: [{ icon: "github", label: "GitHub", href: repo }],
        editLink: { baseUrl: `${repo}/edit/${process.env.ADUANA_REPO_BRANCH || "master"}/docs/` },
      }),
      lastUpdated: true,
      // Every group starts collapsed; Starlight opens the groups that hold the current page.
      sidebar: [
        { label: "Overview", collapsed: true, items: [{ autogenerate: { directory: "overview", collapsed: true } }] },
        { label: "User guides", collapsed: true, items: [{ autogenerate: { directory: "user-guide", collapsed: true } }] },
        {
          label: "Operator guides",
          collapsed: true,
          items: [
            { label: "Prerequisites", collapsed: true, items: [{ autogenerate: { directory: "operator/prerequisites", collapsed: true } }] },
            { label: "Architecture", collapsed: true, items: [{ autogenerate: { directory: "operator/architecture", collapsed: true } }] },
            { label: "Deployment", collapsed: true, items: [{ autogenerate: { directory: "operator/deployment", collapsed: true } }] },
            { label: "Security", collapsed: true, items: [{ autogenerate: { directory: "operator/security", collapsed: true } }] },
            { slug: "operator/configuration" },
          ],
        },
        { label: "Contributing", collapsed: true, items: [{ autogenerate: { directory: "contributing", collapsed: true } }] },
        { slug: "faq" },
        { label: "Troubleshooting", collapsed: true, items: [{ autogenerate: { directory: "troubleshooting", collapsed: true } }] },
      ],
      plugins: [
        // Same flavours and accent as the UI theme (frontend/src/index.css), so the docs match the app.
        starlightCatppuccin({
          dark: { flavor: "mocha", accent: "blue" },
          light: { flavor: "latte", accent: "blue" },
        }),
        starlightLlmsTxt({
          projectName: "aduana",
          description,
          promote: ["index*", "overview/**"],
          demote: ["contributing/**"],
          customSets: [
            { label: "User guides", paths: ["user-guide/**"], description: "How developers ship and run apps on aduana." },
            { label: "Operator guides", paths: ["operator/**"], description: "Prerequisites, architecture, deployment and configuration of an aduana install." },
            { label: "Contributing", paths: ["contributing/**"], description: "How to develop aduana itself." },
          ],
        }),
      ],
    }),
  ],
})
