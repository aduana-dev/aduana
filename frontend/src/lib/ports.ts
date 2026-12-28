import type { PolicyPort } from "@/lib/api"

// Text forms for the ports of a connection, so people can type what they'd write in YAML.

// formatPorts writes ports as "8080, 9000-9100, 53/UDP". TCP is the default.
export function formatPorts(ports: PolicyPort[]): string {
  return ports.map((p) => `${p.port}${p.endPort && p.endPort > p.port ? `-${p.endPort}` : ""}${p.protocol !== "TCP" ? `/${p.protocol}` : ""}`).join(", ")
}

// parsePorts reads them back, or says what isn't a port. No ports means every port.
export function parsePorts(text: string): PolicyPort[] | string {
  const out: PolicyPort[] = []
  for (const part of text.split(",").map((p) => p.trim()).filter(Boolean)) {
    const m = /^(\d+)(?:\s*-\s*(\d+))?(?:\s*\/\s*(tcp|udp|sctp))?$/i.exec(part)
    if (!m) return `"${part}" isn't a port. Use 8080, 9000-9100, or 53/UDP`
    const port = Number(m[1]), end = m[2] ? Number(m[2]) : undefined
    if (port < 1 || port > 65535 || (end !== undefined && (end < port || end > 65535))) return `"${part}" is outside 1-65535, or ends before it starts`
    out.push({ protocol: (m[3]?.toUpperCase() ?? "TCP") as PolicyPort["protocol"], port, ...(end && end > port ? { endPort: end } : {}) })
  }
  return out
}

// joinPorts is every port either side of a connection allows. A side that allows every port
// has an empty list, and then so does the result; one that doesn't let the traffic through is null.
export function joinPorts(...sides: (PolicyPort[] | null | undefined)[]): PolicyPort[] {
  const allowed = sides.filter((s): s is PolicyPort[] => !!s)
  if (allowed.some((s) => s.length === 0)) return []
  const seen = new Set<string>()
  return allowed.flat().filter((p) => {
    const key = formatPorts([p])
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
}
