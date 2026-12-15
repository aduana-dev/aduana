// @ts-check
import starlight from "@astrojs/starlight"
import starlightCatppuccin from "@catppuccin/starlight"
import mermaid from "astro-mermaid"
import { defineConfig } from "astro/config"
import starlightLlmsTxt from "starlight-llms-txt"

const repo = process.env.ADUANA_REPO_URL?.replace(/\/$/, "")

const description =
  "aduana is an internal developer platform. Developers ship apps from a visual canvas without needing to know Kubernetes runs them."

// aduana serves these docs itself, at /docs on the same origin as the UI.
// Set ADUANA_DOCS_SITE to the platform's public URL when building for a real install.
export default defineConfig({
  site: process.env.ADUANA_DOCS_SITE ?? "http://localhost:5173",
  base: "/docs",
  server: { port: 4321, host: true },
  integrations: [
    // Must come before Starlight so it sees ```mermaid blocks first.
    mermaid({ autoTheme: true, enableLog: false }),
    starlight({
      title: "aduana",
      description,
      logo: { light: "./src/assets/brand/logo-light.svg", dark: "./src/assets/brand/logo-dark.svg" },
      customCss: ["./src/styles/brand.css"],
      // Click a diagram or screenshot to open it full screen and zoom. Served from public/ under the docs base.
      head: [
        { tag: "script", attrs: { src: "/docs/diagram-zoom.js", defer: true } },
        { tag: "script", attrs: { src: "/docs/page-actions.js", defer: true } },
      ],
      // The repository the docs link to, if any; CI passes the one it builds from.
      ...(repo && {
        social: [{ icon: "github", label: "GitHub", href: repo }],
        editLink: { baseUrl: `${repo}/edit/${process.env.ADUANA_REPO_BRANCH || "master"}/docs/` },
      }),
      lastUpdated: true,
      sidebar: [
        { label: "Overview", items: [{ autogenerate: { directory: "overview" } }] },
        { label: "User guides", items: [{ autogenerate: { directory: "user-guide" } }] },
        {
          label: "Operator guides",
          items: [
            { label: "Prerequisites", items: [{ autogenerate: { directory: "operator/prerequisites" } }] },
            { label: "Architecture", items: [{ autogenerate: { directory: "operator/architecture" } }] },
            { label: "Deployment", items: [{ autogenerate: { directory: "operator/deployment" } }] },
            { slug: "operator/configuration" },
          ],
        },
        { label: "Contributing", collapsed: true, items: [{ autogenerate: { directory: "contributing" } }] },
        { slug: "faq" },
        { label: "Troubleshooting", items: [{ autogenerate: { directory: "troubleshooting" } }] },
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
