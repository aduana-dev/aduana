import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { useState, type FormEvent, type ReactNode } from "react"
import { Link } from "react-router-dom"

import { Facts } from "@/components/facts"
import { ConfirmDialog } from "@/components/name-dialog"
import { EmptyState, ErrorNotice, h2, Page } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue, SelectGroup } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { api, type RegistrySource } from "@/lib/api"
import { can, useMe } from "@/lib/auth"
import { tech } from "@/lib/utils"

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
  gcr: { label: "Google Container Registry", address: "gcr.io", addressHint: "gcr.io, or gcr.io/your-project for one project", user: "Username", secret: "Service account key (JSON)", hint: "Use _json_key as the username and paste the whole key file as the secret." },
  gar: { label: "Google Artifact Registry", address: "", addressHint: "europe-docker.pkg.dev/your-project", user: "Username", secret: "Service account key (JSON)", hint: "Use _json_key as the username and paste the whole key file as the secret." },
  mcr: { label: "Microsoft Artifact Registry", address: "mcr.microsoft.com", addressHint: "mcr.microsoft.com", user: "Username", secret: "Password or token", hint: "Microsoft's public images need no sign-in." },
  acr: { label: "Azure Container Registry", address: "", addressHint: "yourregistry.azurecr.io", user: "Service principal ID", secret: "Service principal password", hint: "A service principal or token with the AcrPull role." },
  gitlab: { label: "GitLab Container Registry", address: "registry.gitlab.com", addressHint: "registry.gitlab.com/your-group, or your own GitLab's registry host", user: "Username", secret: "Deploy token", hint: "A deploy token with read_registry." },
  quay: { label: "Quay", address: "quay.io", addressHint: "quay.io/your-org", user: "Robot account", secret: "Robot token", hint: "A robot account with read access." },
  nexus: { label: "Sonatype Nexus", address: "", addressHint: "nexus.example.com:8443, the host and port of the Docker connector", user: "Username", secret: "Password", hint: "A Nexus user with read access to the Docker repository." },
  harbor: { label: "Harbor", address: "", addressHint: "harbor.example.com/your-project", user: "Robot account", secret: "Robot secret", hint: "A robot account with pull permission, such as robot$ci." },
  artifactory: { label: "JFrog Artifactory", address: "", addressHint: "yourcompany.jfrog.io", user: "Username", secret: "Identity token", hint: "A user or access token with read permission." },
  generic: { label: "Other registry", address: "", addressHint: "registry.example.com", user: "Username", secret: "Password or token", hint: "Any registry that accepts a username and password." },
}

function refreshRegistries(queryClient: ReturnType<typeof useQueryClient>) {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: ["registry-sources"] }),
    queryClient.invalidateQueries({ queryKey: ["registry-analytics"] }),
    queryClient.invalidateQueries({ queryKey: ["registry-match"] }),
    queryClient.invalidateQueries({ queryKey: ["registries"] }), // Clusters' build registries show their address
  ])
}

const blank = { name: "", provider: "dockerhub", address: "docker.io", username: "", secret: "", insecure: false, anonymous: false }

// One dialog for adding and editing. Editing never shows the saved secret; leaving the
// field empty keeps it.
function SourceDialog({ existing, trigger }: { existing?: RegistrySource; trigger: ReactNode }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const initial = () => (existing ? { ...blank, ...existing, secret: "" } : blank)
  const [form, setForm] = useState(initial)
  const [testImage, setTestImage] = useState("")
  const p = registryProviders[form.provider] ?? registryProviders.generic
  const hasSecret = !!existing && !existing.anonymous // An edit may keep the saved secret
  const testBlocked = !form.address ? "Enter the registry address to test." : !form.anonymous && !form.username ? `Enter the ${p.user.toLowerCase()} to test.` : ""
  const body = () => ({
    name: form.name, provider: form.provider, address: form.address, insecure: form.insecure, anonymous: form.anonymous,
    username: form.anonymous ? "" : form.username, secret: form.anonymous ? "" : form.secret,
  })
  const test = useMutation({
    mutationFn: () => api.post<{ ok: boolean; message: string }>("/registry-sources/test", {
      ...body(), name: form.name || "test", image: testImage, ...(existing ? { sourceId: existing.id } : {}),
    }),
  })
  const save = useMutation({
    mutationFn: () => existing ? api.put(`/registry-sources/${existing.id}`, body()) : api.post("/registry-sources", body()),
    onSuccess: () => {
      setOpen(false)
      return refreshRegistries(queryClient)
    },
  })
  // Picking a type fills in its usual address, unless someone already typed their own.
  const pickProvider = (provider: string) => {
    const keep = form.address && form.address !== p.address
    setForm({ ...form, provider, address: keep ? form.address : registryProviders[provider].address, anonymous: provider === "ecr" ? false : form.anonymous })
    test.reset()
  }
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset(); if (v) { setForm(initial()); setTestImage(""); test.reset() } }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      {/* The heading and the buttons stay put; only the fields scroll, on screens too short for them. */}
      <DialogContent className="max-h-[90dvh] overflow-hidden sm:max-w-3xl">
        <form onSubmit={submit} className="flex min-h-0 max-h-[calc(90dvh-2rem)] flex-col gap-4">
          <DialogHeader>
            <DialogTitle>{existing ? `Edit ${existing.name}` : "Add a registry"}</DialogTitle>
            <DialogDescription>
              Apps may run images under this address. With a sign-in, they also pull its private images, without developers entering credentials.
            </DialogDescription>
          </DialogHeader>
          <div className="-mx-4 grid min-h-0 content-start items-start gap-4 overflow-y-auto px-4 py-1 sm:grid-cols-2">
            {save.error && <Alert variant="destructive" className="sm:col-span-2"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
            <div className="grid gap-2">
              <Label htmlFor="reg-type">Type</Label>
              <Select value={form.provider} onValueChange={pickProvider}>
                <SelectTrigger id="reg-type" className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    {Object.entries(registryProviders).map(([k, v]) => <SelectItem key={k} value={k}>{v.label}</SelectItem>)}
                  </SelectGroup>
                </SelectContent>
              </Select>
            </div>
            <div className="grid gap-2">
              <Label htmlFor="reg-name">Name</Label>
              <Input id="reg-name" required placeholder="Nexus production" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
            </div>
            <div className="grid gap-2 sm:col-span-2">
              <Label htmlFor="reg-address">Registry address</Label>
              <Input id="reg-address" required {...tech} className="font-mono text-xs" placeholder={p.address || "registry.example.com"} value={form.address}
                onChange={(e) => setForm({ ...form, address: e.target.value })} />
              <p className="text-muted-foreground text-xs leading-relaxed">
                Images starting with this address are allowed, such as {p.addressHint}. Add a path to allow only part of the registry. When two registries match, the longer address wins.
              </p>
            </div>
            {form.provider !== "ecr" && (
              <>
                <Option id="reg-sign-in" checked={!form.anonymous} onChange={(on) => { setForm({ ...form, anonymous: !on }); test.reset() }}
                  title="Sign in to this registry"
                  hint={form.anonymous
                    ? "Off: only its public images can be pulled. No credentials are stored."
                    : "Needed for private images. Turn it off to allow only the registry's public images."} />
                <Option id="reg-insecure" checked={form.insecure} onChange={(insecure) => setForm({ ...form, insecure })}
                  title="Plain HTTP or untrusted certificate"
                  hint="Lets aduana list tags from it. The cluster's nodes must also be set up to trust it, or they can't pull." />
              </>
            )}
            {!form.anonymous && (
              <>
                <div className="grid gap-2">
                  <Label htmlFor="reg-user">{p.user}</Label>
                  <Input id="reg-user" required {...tech} value={form.username} onChange={(e) => setForm({ ...form, username: e.target.value })} />
                </div>
                <div className="grid gap-2">
                  <Label htmlFor="reg-secret">{p.secret}</Label>
                  <Input id="reg-secret" type="password" {...tech} autoComplete="new-password" required={!hasSecret} value={form.secret} aria-describedby="reg-secret-hint"
                    placeholder={hasSecret ? "Leave empty to keep the saved one" : undefined}
                    onChange={(e) => setForm({ ...form, secret: e.target.value })} />
                </div>
                <p id="reg-secret-hint" className="text-muted-foreground -mt-2 text-xs leading-relaxed sm:col-span-2">{p.hint} It's stored encrypted and never shown again.</p>
              </>
            )}
            <div className="grid gap-2 rounded-lg border p-3 sm:col-span-2">
              <Label htmlFor="reg-test-image">Test these settings</Label>
              <div className="flex gap-2">
                <Input id="reg-test-image" aria-label="Image to test" {...tech} className="font-mono text-xs" aria-describedby={testBlocked ? "reg-test-why" : undefined} placeholder="Optional image to check it can be read"
                  value={testImage} onChange={(e) => setTestImage(e.target.value)} />
                <Button type="button" variant="outline" disabled={test.isPending || !!testBlocked} onClick={() => test.mutate()}>
                  {test.isPending ? "Testing…" : "Test"}
                </Button>
              </div>
              {testBlocked && <p id="reg-test-why" className="text-muted-foreground text-xs">{testBlocked}</p>}
              {test.error && <p className="text-destructive text-xs">{test.error.message}</p>}
              {test.data && (
                <p role="status" className={test.data.ok ? "text-xs text-success" : "text-destructive text-xs break-words"}>{test.data.message}</p>
              )}
            </div>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setOpen(false)}>Cancel</Button>
            <Button type="submit" disabled={save.isPending}>{existing ? "Save" : "Add registry"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// Option is a switch with what it does, in a box.
function Option({ id, checked, onChange, title, hint }: { id: string; checked: boolean; onChange: (on: boolean) => void; title: string; hint: string }) {
  return (
    <div className="flex h-full items-start gap-3 rounded-lg border p-3">
      <Switch id={id} className="mt-0.5" checked={checked} onCheckedChange={onChange} />
      <Label htmlFor={id} className="grid gap-1 font-normal">
        <span>{title}</span>
        <span className="text-muted-foreground text-xs">{hint}</span>
      </Label>
    </div>
  )
}

function RegistriesTab({ add }: { add: ReactNode }) {
  const queryClient = useQueryClient()
  const seeImages = can(useMe().data, "analytics:images")
  const sources = useQuery({
    queryKey: ["registry-sources"],
    queryFn: () => api.get<{ sources: RegistrySource[] }>("/registry-sources").then((r) => r.sources),
  })
  return (
    <div className="grid gap-4">
      {sources.isPending && <Skeleton className="h-24" />}
      {sources.isError && <ErrorNotice error={sources.error} onRetry={() => sources.refetch()} />}
      {sources.data?.length === 0 && (
        <EmptyState title="No registries are allowed" body="Until one is added, only apps built from a repo can be deployed." action={add} />
      )}
      {sources.data?.map((s) => (
        <Card key={s.id}>
          <CardHeader>
            <CardTitle className="flex flex-wrap items-center gap-2" {...h2}>
              {s.name}
              {s.anonymous && <Badge variant="outline">Public images only</Badge>}
              {s.insecure && <Badge variant="destructive">Certificate not checked</Badge>}
            </CardTitle>
            <CardDescription>{registryProviders[s.provider]?.label ?? s.provider}</CardDescription>
            <CardAction className="flex gap-1">
              <SourceDialog existing={s} trigger={<Button variant="ghost" size="icon" aria-label={`Edit ${s.name}`}><Pencil /></Button>} />
              <ConfirmDialog
                trigger={<Button variant="ghost" size="icon" aria-label={`Delete ${s.name}`}><Trash2 /></Button>}
                title={`Delete ${s.name}?`}
                description={`Unless another registry covers them, images under ${s.address} can no longer be deployed. Apps already running them keep running, but can't be deployed or rolled back until their image moves.${s.anonymous ? "" : " New instances also lose the credentials to pull them."}`}
                confirmLabel="Delete"
                onConfirm={() => api.delete(`/registry-sources/${s.id}`).then(() => refreshRegistries(queryClient))}
              />
            </CardAction>
          </CardHeader>
          <CardContent>
            <Facts items={[
              { label: "Address", value: <code className="font-mono text-xs">{s.address}</code> },
              { label: "Sign-in", value: s.anonymous ? "None, public images only" : `As ${s.username}` },
              ...(seeImages ? [{ label: "Images", value: <Link className="underline underline-offset-4" to={`/analytics/images?registry=${s.id}`}>See which images apps run from it</Link> }] : []),
            ]} />
          </CardContent>
        </Card>
      ))}
    </div>
  )
}

export function RegistriesPage() {
  const add = <SourceDialog trigger={<Button><Plus /> Add registry</Button>} />
  return (
    <Page title="Image registries" description="The registries apps may run images from, and the credentials for private ones. An image from anywhere else can't be deployed."
      action={add}>
      <RegistriesTab add={add} />
    </Page>
  )
}
