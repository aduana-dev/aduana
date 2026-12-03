// toYaml writes JSON the way kubectl shows it, which is how people know Kubernetes objects.
export function toYaml(v: unknown, indent = ""): string {
  if (v === null || v === undefined) return "null"
  if (Array.isArray(v)) {
    if (!v.length) return "[]"
    return v.map((x) => {
      const inner = toYaml(x, indent + "  ")
      return `\n${indent}- ${inner.startsWith("\n") ? inner.trimStart().replace(/^/, "") : inner}`
    }).join("")
  }
  if (typeof v === "object") {
    const entries = Object.entries(v as Record<string, unknown>)
    if (!entries.length) return "{}"
    return entries.map(([k, x]) => {
      const inner = toYaml(x, indent + "  ")
      return `\n${indent}${k}:${inner.startsWith("\n") ? inner : ` ${inner}`}`
    }).join("")
  }
  return typeof v === "string" && /^[\w./-]+$/.test(v) ? v : JSON.stringify(v)
}
