import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { useState, type FormEvent, type ReactNode } from "react"

import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { api, type RegistrySource } from "@/lib/api"

// What each registry type expects. Only ECR behaves differently: it takes an AWS access
// key, and aduana gets short-lived tokens itself. The rest sign in with a username and a
// password or token, so the type only sets defaults and hints.
interface Provider {
  label: string
  address: string // Default address; empty when each company has its own
  addressHint: string
  user: string
  secret: string
  hint: string
}

const registryProviders: Record<string, Provider> = {
  dockerhub: { label: "Docker Hub", address: "docker.io", addressHint: "docker.io, or docker.io/your-org for one organization", user: "Username", secret: "Access token", hint: "Create a read-only access token in Docker Hub's account settings." },
  ghcr: { label: "GitHub Container Registry", address: "ghcr.io", addressHint: "ghcr.io, or ghcr.io/your-org for one organization", user: "Username", secret: "Personal access token", hint: "A token with the read:packages scope, ideally from a machine user." },
  ecr: { label: "Amazon ECR", address: "", addressHint: "123456789012.dkr.ecr.eu-west-1.amazonaws.com", user: "Access key ID", secret: "Secret access key", hint: "An IAM user's access key with ecr:GetAuthorizationToken and read access to the repositories. aduana gets fresh registry tokens itself, and renews pull secrets every 6 hours." },
  gar: { label: "Google Artifact Registry", address: "", addressHint: "europe-docker.pkg.dev/your-project", user: "Username", secret: "Service account key (JSON)", hint: "Use _json_key as the username and paste the whole key file as the secret." },
  acr: { label: "Azure Container Registry", address: "", addressHint: "yourregistry.azurecr.io", user: "Service principal ID", secret: "Service principal password", hint: "A service principal or token with the AcrPull role." },
  gitlab: { label: "GitLab Container Registry", address: "registry.gitlab.com", addressHint: "registry.gitlab.com/your-group, or your own GitLab's registry host", user: "Username", secret: "Deploy token", hint: "A deploy token with read_registry." },
  quay: { label: "Quay", address: "quay.io", addressHint: "quay.io/your-org", user: "Robot account", secret: "Robot token", hint: "A robot account with read access." },
  nexus: { label: "Sonatype Nexus", address: "", addressHint: "nexus.example.com:8443, the host and port of the Docker connector", user: "Username", secret: "Password", hint: "A Nexus user with read access to the Docker repository." },
  harbor: { label: "Harbor", address: "", addressHint: "harbor.example.com/your-project", user: "Robot account", secret: "Robot secret", hint: "A robot account with pull permission, such as robot$ci." },
  artifactory: { label: "JFrog Artifactory", address: "", addressHint: "yourcompany.jfrog.io", user: "Username", secret: "Identity token", hint: "A user or access token with read permission." },
  generic: { label: "Other registry", address: "", addressHint: "registry.example.com", user: "Username", secret: "Password or token", hint: "Any registry that accepts a username and password." },
}

const blank = { name: "", provider: "dockerhub", address: "docker.io", username: "", secret: "", insecure: false }

// One dialog for adding and editing. Editing never shows the saved secret; leaving the
// field empty keeps it.
function SourceDialog({ existing, trigger }: { existing?: RegistrySource; trigger: ReactNode }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const initial = () => (existing ? { ...blank, ...existing, secret: "" } : blank)
  const [form, setForm] = useState(initial)
  const [testImage, setTestImage] = useState("")
  const p = registryProviders[form.provider] ?? registryProviders.generic
  const body = () => ({ name: form.name, provider: form.provider, address: form.address, username: form.username, secret: form.secret, insecure: form.insecure })
  const test = useMutation({
    mutationFn: () => api.post<{ ok: boolean; message: string }>("/registry-sources/test", {
      ...body(), name: form.name || "test", image: testImage, ...(existing ? { sourceId: existing.id } : {}),
    }),
  })
  const save = useMutation({
    mutationFn: () => existing ? api.put(`/registry-sources/${existing.id}`, body()) : api.post("/registry-sources", body()),
    onSuccess: () => {
      setOpen(false)
      return queryClient.invalidateQueries({ queryKey: ["registry-sources"] })
    },
  })
  // Picking a type fills in its usual address, unless someone already typed their own.
  const pickProvider = (provider: string) => {
    const keep = form.address && form.address !== p.address
    setForm({ ...form, provider, address: keep ? form.address : registryProviders[provider].address })
    test.reset()
  }
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset(); if (v) { setForm(initial()); setTestImage(""); test.reset() } }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="max-h-[90svh] overflow-y-auto">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{existing ? `Edit ${existing.name}` : "Add a registry"}</DialogTitle>
            <DialogDescription>
              Apps whose image is under this address pull with these credentials, without developers entering them.
            </DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          <div className="grid gap-2">
            <Label htmlFor="reg-name">Name</Label>
            <Input id="reg-name" required placeholder="Nexus production" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
          </div>
          <div className="grid gap-2">
            <Label>Type</Label>
            <Select value={form.provider} onValueChange={pickProvider}>
              <SelectTrigger aria-label="Registry type"><SelectValue /></SelectTrigger>
              <SelectContent>
                {Object.entries(registryProviders).map(([k, v]) => <SelectItem key={k} value={k}>{v.label}</SelectItem>)}
              </SelectContent>
            </Select>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="reg-address">Registry address</Label>
            <Input id="reg-address" required className="font-mono text-xs" placeholder={p.addressHint} value={form.address}
              onChange={(e) => setForm({ ...form, address: e.target.value })} />
            <p className="text-muted-foreground text-xs leading-relaxed">
              Images starting with this address use this registry, such as {p.addressHint}. Add a path to limit it to part of the registry. When two registries match, the longer address wins.
            </p>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="reg-user">{p.user}</Label>
            <Input id="reg-user" required autoComplete="off" value={form.username} onChange={(e) => setForm({ ...form, username: e.target.value })} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="reg-secret">{p.secret}</Label>
            <Input id="reg-secret" type="password" autoComplete="new-password" required={!existing} value={form.secret}
              placeholder={existing ? "Leave empty to keep the saved one" : undefined}
              onChange={(e) => setForm({ ...form, secret: e.target.value })} />
            <p className="text-muted-foreground text-xs leading-relaxed">{p.hint} It's stored encrypted and never shown again.</p>
          </div>
          {form.provider !== "ecr" && (
            <div className="flex items-start gap-3 rounded-lg border p-3">
              <Switch id="reg-insecure" className="mt-0.5" checked={form.insecure} onCheckedChange={(insecure) => setForm({ ...form, insecure })} />
              <Label htmlFor="reg-insecure" className="grid gap-1 font-normal">
                <span>Plain HTTP or untrusted certificate</span>
                <span className="text-muted-foreground text-xs">
                  Lets aduana list tags from this registry. The cluster's nodes must also be set up to trust it, or they can't pull.
                </span>
              </Label>
            </div>
          )}
          <div className="grid gap-2 rounded-lg border p-3">
            <Label htmlFor="reg-test-image">Test these settings</Label>
            <div className="flex gap-2">
              <Input id="reg-test-image" aria-label="Image to test" className="font-mono text-xs" placeholder="Optional image to check it can be read"
                value={testImage} onChange={(e) => setTestImage(e.target.value)} />
              <Button type="button" variant="outline" disabled={test.isPending || !form.address || !form.username} onClick={() => test.mutate()}>
                {test.isPending ? "Testing…" : "Test"}
              </Button>
            </div>
            {test.error && <p className="text-destructive text-xs">{test.error.message}</p>}
            {test.data && (
              <p role="status" className={test.data.ok ? "text-xs text-emerald-600 dark:text-emerald-400" : "text-destructive text-xs break-words"}>{test.data.message}</p>
            )}
          </div>
          <DialogFooter><Button type="submit" disabled={save.isPending}>{existing ? "Save" : "Add registry"}</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export function RegistriesPage() {
  const queryClient = useQueryClient()
  const sources = useQuery({
    queryKey: ["registry-sources"],
    queryFn: () => api.get<{ sources: RegistrySource[] }>("/registry-sources").then((r) => r.sources),
  })
  const add = <SourceDialog trigger={<Button><Plus /> Add registry</Button>} />
  return (
    <Page title="Registries" description="Credentials for private image registries. Apps pull with them automatically when their image matches." action={add}>
      {sources.isPending && <Skeleton className="h-24" />}
      {sources.isError && <ErrorNotice error={sources.error} />}
      {sources.data?.length === 0 && (
        <EmptyState title="No registries yet" body="Add one so apps can run private images. Public images need nothing." action={add} />
      )}
      <div className="grid gap-4">
        {sources.data?.map((s) => (
          <Card key={s.id}>
            <CardHeader>
              <CardTitle className="flex items-center gap-2">
                {s.name}
                {s.insecure && <Badge variant="destructive">Certificate not checked</Badge>}
              </CardTitle>
              <CardDescription>
                {registryProviders[s.provider]?.label ?? s.provider}, <code className="font-mono text-xs">{s.address}</code>, as {s.username}
              </CardDescription>
              <CardAction className="flex gap-1">
                <SourceDialog existing={s} trigger={<Button variant="ghost" size="icon" aria-label={`Edit ${s.name}`}><Pencil /></Button>} />
                <ConfirmDialog
                  trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${s.name}`}><Trash2 /></Button>}
                  title={`Delete ${s.name}?`}
                  description="Running apps keep working, but new instances of apps on these images can't pull them unless another registry covers them."
                  confirmLabel="Delete"
                  onConfirm={() => api.delete(`/registry-sources/${s.id}`).then(() => queryClient.invalidateQueries({ queryKey: ["registry-sources"] }))}
                />
              </CardAction>
            </CardHeader>
          </Card>
        ))}
      </div>
    </Page>
  )
}
