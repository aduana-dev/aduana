import { defaultResources, type AppSpec, type TemplateDoc, type TemplateService } from "@/lib/api"

// refPattern matches ${{ service.NAME }}, as in app variables.
const refAt = (name: string) => new RegExp(`(\\$\\{\\{\\s*)${name.replace(/[-]/g, "\\-")}(\\.[A-Za-z_][A-Za-z0-9_]*\\s*\\}\\})`, "g")

export function newKey() {
  return Math.random().toString(36).slice(2, 10)
}

// newService is a service as the editor first adds it: one instance, networking off for a
// repo worker until its port is set, nothing else.
export function newService(kind: "image" | "repo", name: string, at: { x: number; y: number }, source: { image?: string; url?: string; branch?: string }): TemplateService {
  const spec: AppSpec = {
    image: "", port: kind === "image" ? 8080 : 0, instances: { min: 1, max: 1, autoscale: false }, resources: defaultResources,
    variables: {}, routes: [], network: { ingress: [], egressRestricted: true, egress: [] },
  }
  return {
    key: newKey(), name, source: kind, spec, variables: [], position: at,
    ...(kind === "image" ? { image: source.image ?? "" } : { repo: { url: source.url ?? "", branch: source.branch ?? "", dockerfile: "Dockerfile" } }),
  }
}

// renameService changes a service's name everywhere it's named: other services' references
// to its variables, and network rules that let it in or out.
export function renameService(doc: TemplateDoc, key: string, name: string): TemplateDoc {
  const old = doc.services.find((s) => s.key === key)?.name
  if (!old || old === name) return { services: doc.services.map((s) => (s.key === key ? { ...s, name } : s)) }
  const rename = (rules: NonNullable<AppSpec["network"]>["ingress"]) =>
    rules.map((r) => ({ ...r, peers: r.peers.map((p) => (p.kind === "app" && p.app === old ? { ...p, app: name } : p)) }))
  return {
    services: doc.services.map((s) => ({
      ...s,
      name: s.key === key ? name : s.name,
      variables: s.variables.map((v) => ({ ...v, value: v.value.replace(refAt(old), `$1${name}$2`) })),
      spec: s.spec.network ? { ...s.spec, network: { ...s.spec.network, ingress: rename(s.spec.network.ingress), egress: rename(s.spec.network.egress) } } : s.spec,
    })),
  }
}

// deleteService removes a service and the network rules that name it. References to its
// variables stay, and show as problems to fix.
export function deleteService(doc: TemplateDoc, key: string): TemplateDoc {
  const gone = doc.services.find((s) => s.key === key)?.name
  const drop = (rules: NonNullable<AppSpec["network"]>["ingress"]) =>
    rules.map((r) => ({ ...r, peers: r.peers.filter((p) => !(p.kind === "app" && p.app === gone)) })).filter((r) => r.peers.length > 0)
  return {
    services: doc.services.filter((s) => s.key !== key).map((s) => (s.spec.network
      ? { ...s, spec: { ...s.spec, network: { ...s.spec.network, ingress: drop(s.spec.network.ingress), egress: drop(s.spec.network.egress) } } }
      : s)),
  }
}

// systemNames are the variables the platform sets on a service once it's an app. Without
// routes, a template's services have no public domain.
export function systemNames(s: TemplateService): string[] {
  return [
    ...(s.spec.port ? ["E_PRIVATE_DOMAIN"] : []),
    "E_PROJECT_NAME", "E_PROJECT_ID", "E_ENVIRONMENT_NAME", "E_ENVIRONMENT_ID", "E_APP_NAME", "E_APP_ID", "E_APP_NAMESPACE",
  ]
}

// referencesFor lists what a service's variables can reference: other services' own
// variables that aren't references themselves, and their system variables.
export function referencesFor(doc: TemplateDoc, selfKey: string): string[] {
  const out: string[] = []
  for (const s of doc.services) {
    // A service can reference its own system variables, such as its namespace.
    if (s.key === selfKey) {
      for (const n of systemNames(s)) out.push(`${s.name}.${n}`)
      continue
    }
    for (const v of s.variables) if (!/\$\{\{\s*[a-z][a-z0-9-]*\.[A-Za-z_]/.test(v.value)) out.push(`${s.name}.${v.name}`)
    for (const n of systemNames(s)) out.push(`${s.name}.${n}`)
  }
  return out.sort()
}

// uniqueName is base, or base-2, base-3… when a service already has it.
export function uniqueName(doc: TemplateDoc, base: string): string {
  const taken = new Set(doc.services.map((s) => s.name))
  if (!taken.has(base)) return base
  for (let i = 2; ; i++) if (!taken.has(`${base}-${i}`)) return `${base}-${i}`
}

// nameFromSource guesses a service name from an image or a clone URL: rabbitmq:4 → rabbitmq.
export function nameFromSource(source: string): string {
  const last = source.trim().replace(/\.git$/, "").split("/").pop() ?? ""
  const bare = last.split(/[:@]/)[0].toLowerCase().replace(/[^a-z0-9-]+/g, "-").replace(/^-+|-+$/g, "")
  return /^[a-z]/.test(bare) ? bare.slice(0, 40) : "service"
}

// requiredCount is how many inputs people fill in when they deploy the service.
export function requiredCount(s: TemplateService): number {
  return s.variables.filter((v) => !v.value.trim() && !v.optional).length + (s.tagInput ? 1 : 0) + (s.source === "repo" && !s.repo?.branch ? 1 : 0)
}
