import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { useState, type FormEvent, type ReactNode } from "react"

import { Facts } from "@/components/facts"
import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, h2, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Textarea } from "@/components/ui/textarea"
import { api, type PackageRegistry } from "@/lib/api"
import { tech } from "@/lib/utils"

interface Kind {
  label: string
  address: string // An example, for the placeholder
  scope?: { label: string; placeholder: string; hint: string; required?: boolean }
  token?: boolean // May sign in with a token alone
  hint: string
}

const kinds: Record<PackageRegistry["kind"], Kind> = {
  npm: {
    label: "npm and Yarn", address: "https://nexus.example.com/repository/npm", token: true,
    scope: { label: "Scope", placeholder: "@acme", hint: "Only packages under this scope come from here. Leave it empty to use this registry for every package." },
    hint: "Builds use it instead of the public npm registry.",
  },
  maven: { label: "Maven", address: "https://nexus.example.com/repository/maven", hint: "Every Maven download goes through it, so it must also hold or fetch public packages." },
  nuget: { label: "NuGet", address: "https://nexus.example.com/repository/nuget/index.json", hint: "Builds use it instead of nuget.org, so it must also hold or fetch public packages." },
  pypi: { label: "Python (pip and uv)", address: "https://nexus.example.com/repository/pypi/simple", hint: "Builds use it instead of the public Python index. Poetry isn't supported." },
  go: { label: "Go modules", address: "https://nexus.example.com/repository/go", hint: "Builds use it as the Go module proxy." },
  cargo: {
    label: "Rust (Cargo)", address: "https://nexus.example.com/repository/cargo", token: true,
    scope: { label: "Registry name", placeholder: "acme", hint: "The name your repos give this registry in .cargo/config.toml or Cargo.toml.", required: true },
    hint: "Only crates whose repo names this registry come from it.",
  },
  certificate: { label: "Internal certificate authority", address: "", hint: "Builds trust servers with a certificate it signed, for packages and for images." },
}

const blank = { name: "", kind: "npm" as PackageRegistry["kind"], address: "", scope: "", username: "", secret: "", certificate: "" }

// RegistryDialog adds or edits an entry. Editing never shows the saved login; leaving the
// field empty keeps it.
function RegistryDialog({ existing, trigger }: { existing?: PackageRegistry; trigger: ReactNode }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const initial = () => (existing ? { ...blank, ...existing, secret: "" } : blank)
  const [form, setForm] = useState(initial)
  const k = kinds[form.kind]
  const save = useMutation({
    mutationFn: () => {
      const { name, kind, address, scope, username, secret, certificate } = form
      const body = { name, kind, address, scope, username, secret, certificate }
      return existing ? api.put(`/package-registries/${existing.id}`, body) : api.post("/package-registries", body)
    },
    onSuccess: () => {
      setOpen(false)
      return queryClient.invalidateQueries({ queryKey: ["package-registries"] })
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset(); if (v) setForm(initial()) }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="max-h-[90svh] overflow-y-auto">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{existing ? `Edit ${existing.name}` : "Add a package registry"}</DialogTitle>
            <DialogDescription>Every app that builds with Buildpacks can install from it, without developers entering a login.</DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="pkg-name">Name</Label>
            <Input id="pkg-name" required placeholder="Nexus npm" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="pkg-kind">Packages</Label>
            <Select value={form.kind} disabled={!!existing} onValueChange={(kind) => setForm({ ...form, kind: kind as PackageRegistry["kind"], scope: "" })}>
              <SelectTrigger id="pkg-kind"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {Object.entries(kinds).map(([value, v]) => <SelectItem key={value} value={value}>{v.label}</SelectItem>)}
                </SelectGroup>
              </SelectContent>
            </Select>
            <p className="text-muted-foreground text-xs leading-relaxed">{k.hint}</p>
          </div>
          {form.kind === "certificate" ? (
            <div className="grid gap-2">
              <Label htmlFor="pkg-cert">Certificate</Label>
              <Textarea id="pkg-cert" required {...tech} rows={8} className="font-mono text-xs" placeholder="-----BEGIN CERTIFICATE-----" value={form.certificate}
                onChange={(e) => setForm({ ...form, certificate: e.target.value })} />
              <p className="text-muted-foreground text-xs leading-relaxed">In PEM. Paste several one after another if you need to.</p>
            </div>
          ) : (
            <>
              <div className="grid gap-2">
                <Label htmlFor="pkg-address">Address</Label>
                <Input id="pkg-address" required type="url" {...tech} className="font-mono text-xs" placeholder={k.address} value={form.address}
                  onChange={(e) => setForm({ ...form, address: e.target.value })} />
              </div>
              {k.scope && (
                <div className="grid gap-2">
                  <Label htmlFor="pkg-scope">{k.scope.label}</Label>
                  <Input id="pkg-scope" required={k.scope.required} {...tech} placeholder={k.scope.placeholder} value={form.scope} onChange={(e) => setForm({ ...form, scope: e.target.value })} />
                  <p className="text-muted-foreground text-xs leading-relaxed">{k.scope.hint}</p>
                </div>
              )}
              <div className="grid gap-2">
                <Label htmlFor="pkg-user">Username</Label>
                <Input id="pkg-user" required={!k.token} {...tech} value={form.username} onChange={(e) => setForm({ ...form, username: e.target.value })} />
                {k.token && <p className="text-muted-foreground text-xs leading-relaxed">Leave it empty to sign in with a token alone.</p>}
              </div>
              <div className="grid gap-2">
                <Label htmlFor="pkg-secret">Password or token</Label>
                <Input id="pkg-secret" type="password" {...tech} autoComplete="new-password" required={!existing} value={form.secret}
                  placeholder={existing ? "Leave empty to keep the saved one" : undefined} onChange={(e) => setForm({ ...form, secret: e.target.value })} />
                <p className="text-muted-foreground text-xs leading-relaxed">
                  Use a login that can only read. An app&apos;s own code runs while it builds, so its install scripts could read this one. It&apos;s stored encrypted and never shown again.
                </p>
              </div>
            </>
          )}
          <DialogFooter><Button type="submit" disabled={save.isPending}>{existing ? "Save" : "Add"}</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export function PackageRegistriesPage() {
  const queryClient = useQueryClient()
  const registries = useQuery({
    queryKey: ["package-registries"],
    queryFn: () => api.get<{ registries: PackageRegistry[] }>("/package-registries").then((r) => r.registries),
  })
  const add = <RegistryDialog trigger={<Button><Plus /> Add registry</Button>} />
  return (
    <Page title="Package registries" description="Private registries, such as npm or Maven ones, that apps built with Buildpacks install packages from. Dockerfile builds don't use them." action={add}>
      <div className="grid gap-4">
        {registries.isPending && <Skeleton className="h-24" />}
        {registries.isError && <ErrorNotice error={registries.error} onRetry={() => registries.refetch()} />}
        {registries.data?.length === 0 && <EmptyState title="No private registries" body="Builds install packages from the public ones." action={add} />}
        {registries.data?.map((r) => (
          <Card key={r.id}>
            <CardHeader>
              <CardTitle {...h2}>{r.name}</CardTitle>
              <CardDescription>{kinds[r.kind]?.label ?? r.kind}</CardDescription>
              <CardAction className="flex gap-1">
                <RegistryDialog existing={r} trigger={<Button variant="ghost" size="icon" aria-label={`Edit ${r.name}`}><Pencil /></Button>} />
                <ConfirmDialog
                  trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${r.name}`}><Trash2 /></Button>}
                  title={`Delete ${r.name}?`}
                  description={r.kind === "certificate" ? "New builds stop trusting servers it signed for. Running apps aren't affected." : "New builds can't install its private packages any more. Running apps aren't affected."}
                  confirmLabel="Delete"
                  onConfirm={() => api.delete(`/package-registries/${r.id}`).then(() => queryClient.invalidateQueries({ queryKey: ["package-registries"] }))}
                />
              </CardAction>
            </CardHeader>
            {r.kind !== "certificate" && (
              <CardContent>
                <Facts items={[
                  { label: "Address", value: <code className="font-mono text-xs">{r.address}</code> },
                  ...(r.scope ? [{ label: kinds[r.kind].scope?.label ?? "Scope", value: <code className="font-mono text-xs">{r.scope}</code> }] : []),
                  { label: "Sign-in", value: r.username ? `As ${r.username}` : "With a token" },
                ]} />
              </CardContent>
            )}
          </Card>
        ))}
      </div>
    </Page>
  )
}
