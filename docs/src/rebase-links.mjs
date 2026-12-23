// Content links to other pages as /docs/..., the path aduana serves the docs under. When the
// docs are built for another base, this points those links at it in the built files. Text that
// only mentions /docs, such as a path in a code span, is left alone.
import { readdir, readFile, writeFile } from "node:fs/promises"
import { fileURLToPath } from "node:url"

// `link` is what gets rewritten: HTML attributes in pages, and Markdown links in the llms.txt
// files. `leftover` is looser, to catch a link written in a way `link` doesn't expect.
const patterns = {
  html: { link: /((?:href|src)=["'])\/docs(?:\/|(?=[#?"']))/g, leftover: /(?:href|src)\s*=\s*["']?\/docs(?![\w-])[^\s>]*/ },
  txt: { link: /(\]\()\/docs(?:\/|(?=[#?)\s]))/g, leftover: /\](?:\(|:)\s*<?\/docs(?![\w-])[^\s)]*/ },
}

export default function rebaseLinks(base) {
  return {
    name: "rebase-links",
    hooks: {
      "astro:build:done": async ({ dir }) => {
        if (base === "/docs") return
        const root = fileURLToPath(dir)
        const missed = []
        for (const file of await readdir(root, { recursive: true })) {
          const pattern = patterns[file.split(".").pop()]
          if (!pattern) continue
          const text = await readFile(root + file, "utf8")
          const rebased = text.replace(pattern.link, `$1${base}/`)
          if (rebased !== text) await writeFile(root + file, rebased)
          // A base such as /docs/v2 legitimately keeps the prefix.
          const leftover = !base.startsWith("/docs/") && rebased.match(pattern.leftover)
          if (leftover) missed.push(`${file}: ${leftover[0]}`)
        }
        if (missed.length) throw new Error(`Links still point at /docs:\n${missed.join("\n")}`)
      },
    },
  }
}
