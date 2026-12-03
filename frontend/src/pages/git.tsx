import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { useState, type FormEvent, type ReactNode } from "react"

import { CopyButton } from "@/components/copy-button"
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
import { Textarea } from "@/components/ui/textarea"
import { Checkbox } from "@/components/ui/checkbox"
import { api, type GitConnection, type GitOwner } from "@/lib/api"
import { tech } from "@/lib/utils"

const providers: Record<string, string> = { bitbucket_dc: "Bitbucket Data Center", github: "GitHub" }

type Hook = { url: string; secret: string }

const githubAPI = "https://api.github.com"

type AuthMethod = "token" | "app"

const blank = {
  name: "", provider: "bitbucket_dc", baseUrl: "", token: "", pollSeconds: 300, skipTlsVerify: false, anonymous: false, allowedOwners: [] as string[],
  authMethod: "token" as AuthMethod, appId: "", privateKey: "",
}

// The permissions a GitHub App needs: reading code, CI results and pull requests, and
// commenting on pull requests for PR environments.
const appPermissions = "Contents, Metadata, Commit statuses and Checks: read. Pull requests: read and write."

// One dialog for connecting and editing. Editing never shows the stored token or App key;
// leaving the field empty keeps it. Without signing in, only public repos can be built.
function ConnectionDialog({ existing, trigger, onWebhook }: { existing?: GitConnection; trigger: ReactNode; onWebhook: (h: Hook) => void }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const initial = () => (existing
    ? {
        ...blank, ...existing, allowedOwners: existing.allowedOwners ?? [], token: "", privateKey: "",
        authMethod: (existing.githubAppId != null ? "app" : "token") as AuthMethod, appId: existing.githubAppId != null ? String(existing.githubAppId) : "",
      }
    : blank)
  const [form, setForm] = useState(initial)
  // The interval is typed as text, so the field can be emptied and retyped.
  const [pollText, setPollText] = useState(() => String(initial().pollSeconds))
  const [rotateWebhook, setRotateWebhook] = useState(false)
  const [testRepo, setTestRepo] = useState("")
  // An edit may keep the saved token or App key, if it still signs in the same way.
  const hasToken = !!existing && !existing.anonymous && existing.githubAppId == null
  const hasKey = existing?.githubAppId != null
  const useApp = form.provider === "github" && !form.anonymous && form.authMethod === "app"
  // What the request says about signing in. Keys and tokens not in use aren't sent.
  const auth = () => ({
    anonymous: form.anonymous, authMethod: useApp ? "app" : "token",
    token: form.anonymous || useApp ? "" : form.token,
    ...(useApp ? { appId: Number(form.appId), privateKey: form.privateKey } : {}),
  })
  // github.com needs no address. Only GitHub Enterprise Server is typed in.
  const isEnterprise = () => existing?.provider === "github" && existing.baseUrl !== githubAPI
  const [enterprise, setEnterprise] = useState(isEnterprise)
  const githubCom = form.provider === "github" && !enterprise
  const baseUrl = githubCom ? "" : form.baseUrl
  const test = useMutation({
    mutationFn: () => api.post<{ ok: boolean; message: string; product?: string; version?: string; defaultBranch?: string; owners?: GitOwner[]; ownersError?: string }>("/git-connections/test", {
      name: form.name || "test", provider: form.provider, baseUrl, ...auth(), pollSeconds: form.pollSeconds,
      skipTlsVerify: form.skipTlsVerify, repo: testRepo, ...(existing ? { connectionId: existing.id } : {}),
    }),
  })
  const save = useMutation({
    mutationFn: () => {
      const body = {
        name: form.name, provider: form.provider, baseUrl, ...auth(), pollSeconds: form.pollSeconds,
        skipTlsVerify: form.skipTlsVerify, allowedOwners: form.allowedOwners,
      }
      return existing
        ? api.put<{ webhookUrl?: string; webhookSecret?: string }>(`/git-connections/${existing.id}`, { ...body, rotateWebhook })
        : api.post<{ webhookUrl: string; webhookSecret: string }>("/git-connections", body)
    },
    onSuccess: (r) => {
      setOpen(false)
      if (r.webhookUrl && r.webhookSecret) onWebhook({ url: r.webhookUrl, secret: r.webhookSecret })
      return queryClient.invalidateQueries({ queryKey: ["git-connections"] })
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset(); if (v) { setForm(initial()); setPollText(String(initial().pollSeconds)); setEnterprise(isEnterprise()); setRotateWebhook(false); test.reset() } }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="max-h-[90svh] overflow-y-auto sm:max-w-4xl">
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{existing ? `Edit ${existing.name}` : "Connect a Git server"}</DialogTitle>
            <DialogDescription>
              {existing
                ? "Apps using this connection pick up the changes at their next check."
                : "Sign in with a GitHub App, or a project or repository access token, not one tied to a person. Public repos can be built without either."}
            </DialogDescription>
          </DialogHeader>
          {save.error && <Alert variant="destructive"><AlertDescription>{save.error.message}</AlertDescription></Alert>}
          <div className="grid gap-4 md:grid-cols-2 md:gap-6">
            {/* Left: where the server is and how to sign in. Right: testing and what's allowed. */}
            <div className="grid content-start gap-4">
              <div className="grid gap-4 sm:grid-cols-2">
                <div className="grid gap-2">
                  <Label htmlFor="git-name">Name</Label>
                  <Input id="git-name" required value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} />
                </div>
                <div className="grid gap-2">
                  <Label htmlFor="git-provider">Provider</Label>
                  <Select value={form.provider} onValueChange={(provider) => { setForm({ ...form, provider }); test.reset() }}>
                    <SelectTrigger id="git-provider" className="w-full"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {Object.entries(providers).map(([k, v]) => <SelectItem key={k} value={k}>{v}</SelectItem>)}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                </div>
              </div>
              {githubCom ? (
                <p className="text-muted-foreground text-xs">
                  Connects to github.com.{" "}
                  <Button type="button" variant="link" size="sm" className="h-auto p-0 text-xs" onClick={() => { setEnterprise(true); test.reset() }}>
                    Use GitHub Enterprise Server instead
                  </Button>
                </p>
              ) : (
                <div className="grid gap-2">
                  <Label htmlFor="git-url">{form.provider === "github" ? "GitHub Enterprise Server API URL" : "Server URL"}</Label>
                  <Input id="git-url" type="url" required {...tech} placeholder={form.provider === "github" ? "https://github.example.com/api/v3" : "https://bitbucket.example.com"}
                    value={form.baseUrl} onChange={(e) => setForm({ ...form, baseUrl: e.target.value })} />
                  {form.provider === "github" && (
                    <Button type="button" variant="link" size="sm" className="h-auto justify-self-start p-0 text-xs"
                      onClick={() => { setEnterprise(false); setForm({ ...form, baseUrl: "", skipTlsVerify: false }); test.reset() }}>
                      Use github.com instead
                    </Button>
                  )}
                </div>
              )}
              {form.provider === "github" ? (
                <div className="grid gap-2">
                  <Label htmlFor="git-sign-in">Sign in with</Label>
                  <Select value={form.anonymous ? "none" : form.authMethod}
                    onValueChange={(v) => { setForm({ ...form, anonymous: v === "none", authMethod: v === "app" ? "app" : "token" }); test.reset() }}>
                    <SelectTrigger id="git-sign-in" className="w-full" aria-describedby="git-sign-in-help"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        <SelectItem value="app">GitHub App</SelectItem>
                        <SelectItem value="token">Access token</SelectItem>
                        <SelectItem value="none">Nothing: public repos only</SelectItem>
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                  <p id="git-sign-in-help" className="text-muted-foreground text-xs">
                    {form.anonymous
                      ? "Only public repos can be built, and PR environments can't comment on pull requests. Nothing secret is stored."
                      : useApp
                        ? "Recommended. The App belongs to your organization, not a person, and aduana uses tokens that expire within an hour. Each build gets one that can only read its repo."
                        : "Needed for private repos, unless you use a GitHub App."}
                  </p>
                </div>
              ) : (
                <div className="flex items-start gap-3 rounded-lg border p-3">
                  <Switch id="git-sign-in" className="mt-0.5" checked={!form.anonymous} onCheckedChange={(on) => { setForm({ ...form, anonymous: !on }); test.reset() }} />
                  <Label htmlFor="git-sign-in" className="grid gap-1 font-normal">
                    <span>Sign in with an access token</span>
                    <span className="text-muted-foreground text-xs">
                      {form.anonymous
                        ? "Off: only public repos can be built, and PR environments can't comment on pull requests. No token is stored."
                        : "Needed for private repos. Turn it off to build only public repos."}
                    </span>
                  </Label>
                </div>
              )}
              {useApp && (
                <AppFields appId={form.appId} privateKey={form.privateKey} hasKey={hasKey}
                  onChange={(v) => { setForm({ ...form, ...v }); test.reset() }} />
              )}
              {!form.anonymous && !useApp && (
                <div className="grid gap-2">
                  <Label htmlFor="git-token">Access token</Label>
                  <Input id="git-token" type="password" {...tech} required={!hasToken} value={form.token}
                    placeholder={hasToken ? "Leave empty to keep the saved token" : undefined}
                    onChange={(e) => setForm({ ...form, token: e.target.value })} />
                </div>
              )}
              <div className="grid gap-2">
                <Label htmlFor="git-poll">Check for commits every (seconds)</Label>
                <div className="flex items-center gap-3">
                  <Input id="git-poll" type="number" inputMode="numeric" min={5} required className="w-32" value={pollText} aria-describedby="git-poll-help"
                    onChange={(e) => { setPollText(e.target.value); if (e.target.value !== "") setForm({ ...form, pollSeconds: Number(e.target.value) }) }} />
                  {form.pollSeconds >= 5 && pollText !== "" && <span className="text-muted-foreground text-xs">Every {every(form.pollSeconds)}</span>}
                </div>
                <p id="git-poll-help" className="text-muted-foreground text-xs">
                  Webhooks are optional. Without them, aduana checks on this schedule.
                  {form.anonymous && form.provider === "github" && " Without a token, GitHub allows 60 requests an hour from aduana's address, about one per repo app per check, so check less often or add a webhook."}
                </p>
              </div>
              {!githubCom && (
                <div className="flex items-start gap-3 rounded-lg border p-3">
                  <Switch id="git-skip-tls" className="mt-0.5" checked={form.skipTlsVerify} onCheckedChange={(skipTlsVerify) => setForm({ ...form, skipTlsVerify })} />
                  <Label htmlFor="git-skip-tls" className="grid gap-1 font-normal">
                    <span>Skip certificate checks</span>
                    <span className="text-muted-foreground text-xs">
                      For servers with self-signed certificates. Traffic stays encrypted, but aduana can't confirm it's talking to the real server. Prefer a trusted certificate.
                    </span>
                  </Label>
                </div>
              )}
            </div>
            <div className="grid content-start gap-4">
              <div className="grid gap-2 rounded-lg border p-3">
                <Label htmlFor="git-test-repo">Test these settings</Label>
                <div className="flex gap-2">
                  <Input id="git-test-repo" aria-label="Clone URL to test" {...tech} placeholder="Optional clone URL to check access to a repo" value={testRepo} onChange={(e) => setTestRepo(e.target.value)} />
                  <Button type="button" variant="outline" disabled={test.isPending || (!githubCom && !form.baseUrl)} onClick={() => test.mutate()}>
                    {test.isPending ? "Testing…" : "Test"}
                  </Button>
                </div>
                {test.error && <p className="text-destructive text-xs">{test.error.message}</p>}
                {test.data && (
                  <p role="status" className={test.data.ok ? "text-xs text-success" : "text-destructive text-xs"}>
                    {test.data.message}
                    {test.data.version ? ` ${test.data.product} ${test.data.version}.` : ""}
                    {test.data.defaultBranch ? ` Default branch: ${test.data.defaultBranch}.` : ""}
                  </p>
                )}
              </div>
              <OwnerPicker provider={form.provider} anonymous={form.anonymous} app={useApp} owners={test.data?.owners} error={test.data?.ownersError}
                value={form.allowedOwners} onChange={(allowedOwners) => setForm({ ...form, allowedOwners })} />
              {existing && (
                <div className="flex items-start gap-3 rounded-lg border p-3">
                  <Switch id="git-rotate" className="mt-0.5" checked={rotateWebhook} onCheckedChange={setRotateWebhook} />
                  <Label htmlFor="git-rotate" className="grid gap-1 font-normal">
                    <span>Issue a new webhook secret</span>
                    <span className="text-muted-foreground text-xs">The old one stops working, so update the webhook on your Git server too.</span>
                  </Label>
                </div>
              )}
            </div>
          </div>
          <DialogFooter><Button type="submit" disabled={save.isPending}>{existing ? "Save" : "Connect"}</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// AppFields takes a GitHub App's ID and private key. The key can be pasted or loaded from
// the .pem file GitHub downloads; it's read in the browser and sent only when saving.
function AppFields({ appId, privateKey, hasKey, onChange }: {
  appId: string; privateKey: string; hasKey: boolean; onChange: (v: { appId?: string; privateKey?: string }) => void
}) {
  const [fileError, setFileError] = useState("")
  return (
    <div className="grid gap-4 rounded-lg border p-3">
      <div className="grid gap-2">
        <Label htmlFor="git-app-id">App ID</Label>
        <Input id="git-app-id" type="number" inputMode="numeric" min={1} required className="w-40" value={appId} aria-describedby="git-app-help"
          onChange={(e) => onChange({ appId: e.target.value })} />
      </div>
      <div className="grid gap-2">
        <Label htmlFor="git-app-key">Private key</Label>
        <Textarea id="git-app-key" {...tech} required={!hasKey} rows={4} className="font-mono text-xs" value={privateKey}
          placeholder={hasKey ? "Leave empty to keep the saved key" : "-----BEGIN RSA PRIVATE KEY-----"}
          onChange={(e) => onChange({ privateKey: e.target.value })} />
        <Input type="file" accept=".pem,application/x-pem-file" aria-label="Load the private key from a .pem file"
          onChange={(e) => {
            const file = e.target.files?.[0]
            if (!file) return
            setFileError("")
            file.text().then((privateKey) => onChange({ privateKey }), () => setFileError("That file couldn't be read."))
          }} />
        {fileError && <p className="text-destructive text-xs">{fileError}</p>}
      </div>
      <p id="git-app-help" className="text-muted-foreground text-xs">
        Find both on the App's settings page in GitHub. Give the App these repository permissions: {appPermissions} Install it on
        the organizations and users to build from. One connection covers all of the App's installations.
      </p>
    </div>
  )
}

// every writes a check interval the way people think of it: "5 minutes", not "300 seconds".
function every(seconds: number) {
  if (seconds >= 3600 && seconds % 3600 === 0) return `${seconds / 3600} ${seconds === 3600 ? "hour" : "hours"}`
  if (seconds >= 60 && seconds % 60 === 0) return `${seconds / 60} ${seconds === 60 ? "minute" : "minutes"}`
  return `${seconds} ${seconds === 1 ? "second" : "seconds"}`
}

const ownerWord = (provider: string) => (provider === "github" ? "users and organizations" : "projects")

// OwnerPicker limits a connection to some projects or organizations. The list appears
// once a test has shown what the token can see. Nothing chosen allows them all. Without a
// token there's no list, so the names are typed in.
function OwnerPicker({ provider, anonymous, app, owners, error, value, onChange }: {
  provider: string; anonymous: boolean; app: boolean; owners?: GitOwner[]; error?: string; value: string[]; onChange: (v: string[]) => void
}) {
  const [filter, setFilter] = useState("")
  const word = ownerWord(provider)
  // A GitHub App sees the users and organizations it's installed on.
  const reach = app ? "the App is installed on" : "this token can see"
  if (anonymous) return <TypedOwners word={word} value={value} onChange={onChange} />
  const has = (key: string) => value.some((v) => v.toLowerCase() === key.toLowerCase())
  const toggle = (key: string, on: boolean) => onChange(on ? [...value, key] : value.filter((v) => v.toLowerCase() !== key.toLowerCase()))
  // Saved choices the token no longer sees stay listed, so they can be removed.
  const missing = owners ? value.filter((v) => !owners.some((o) => o.key.toLowerCase() === v.toLowerCase())) : []
  const shown = (owners ?? []).filter((o) => !filter || `${o.key} ${o.name}`.toLowerCase().includes(filter.toLowerCase()))
  return (
    <fieldset className="grid min-w-0 gap-2 rounded-lg border p-3">
      <legend className="sr-only">Allowed {word}</legend>
      <div className="flex items-center justify-between gap-2">
        <span aria-hidden className="text-sm leading-none font-medium">Allowed {word}</span>
        {value.length > 0 && <Button type="button" variant="link" size="sm" className="h-auto p-0" onClick={() => onChange([])}>Allow all</Button>}
      </div>
      <p className="text-muted-foreground text-xs">
        {value.length === 0
          ? `Apps may build from any repo the ${app ? "App" : "token"} can read.`
          : `Apps may only build from repos in ${value.join(", ")}.`}
      </p>
      {!owners && !error && <p className="text-muted-foreground text-xs">Test the settings to choose from the {word} {reach}.</p>}
      {error && <p className="text-destructive text-xs">{error}</p>}
      {owners && owners.length === 0 && (
        <p className="text-muted-foreground text-xs">
          {app ? "The App isn't installed anywhere yet. Install it in GitHub, then test again." : `The token can't list any ${word}. Leave this empty to allow all.`}
        </p>
      )}
      {owners && owners.length > 8 && <Input aria-label={`Filter ${word}`} placeholder={`Filter ${word}`} value={filter} onChange={(e) => setFilter(e.target.value)} />}
      {owners && owners.length + missing.length > 0 && (
        <div className="grid max-h-56 gap-1 overflow-y-auto">
          {missing.map((key) => (
            <label key={key} className="flex items-center gap-2 text-sm">
              <Checkbox checked onCheckedChange={() => toggle(key, false)} />
              <span className="font-mono">{key}</span>
              <span className="text-muted-foreground text-xs">{app ? "the App isn't installed here" : "not visible to this token"}</span>
            </label>
          ))}
          {shown.map((o) => (
            <label key={o.key} className="flex items-center gap-2 text-sm">
              <Checkbox checked={has(o.key)} onCheckedChange={(on) => toggle(o.key, on === true)} />
              <span className="font-mono">{o.key}</span>
              {o.name !== o.key && <span className="text-muted-foreground truncate text-xs">{o.name}</span>}
              {o.kind === "user" && <Badge variant="outline">user</Badge>}
            </label>
          ))}
        </div>
      )}
    </fieldset>
  )
}

// TypedOwners takes comma-separated names, for connections that can't list them. At least
// one is required, so an anonymous connection never allows every public repo.
function TypedOwners({ word, value, onChange }: { word: string; value: string[]; onChange: (v: string[]) => void }) {
  const [text, setText] = useState(value.join(", "))
  const parse = (t: string) => t.split(",").map((v) => v.trim()).filter(Boolean)
  return (
    <div className="grid gap-2 rounded-lg border p-3">
      <Label htmlFor="git-owners">Allowed {word}</Label>
      <Input id="git-owners" required {...tech} placeholder="acme, another-org" value={text}
        onChange={(e) => { setText(e.target.value); onChange(parse(e.target.value)) }} />
      <p className="text-muted-foreground text-xs">
        {value.length === 0
          ? `Required without a token, so not every public repo on the server can be built. Separate names with commas.`
          : `Apps may only build from public repos in ${value.join(", ")}.`}
      </p>
    </div>
  )
}

export function GitPage() {
  const queryClient = useQueryClient()
  const [hook, setHook] = useState<Hook | null>(null)
  const connections = useQuery({
    queryKey: ["git-connections"],
    queryFn: () => api.get<{ connections: GitConnection[] }>("/git-connections").then((r) => r.connections),
  })
  const add = <ConnectionDialog trigger={<Button><Plus /> Connect Git server</Button>} onWebhook={setHook} />
  return (
    <Page title="Git" description="Servers that aduana can build apps from." action={add}>
      {hook && (
        <Alert>
          <AlertDescription className="grid gap-2">
            <span>Optional: add this webhook for instant builds and PR environments. Send push and pull request events (on Bitbucket: push, plus pull request opened, source branch updated, merged, declined and deleted). Copy the secret now: it won't be shown again.</span>
            <span className="flex items-center gap-1"><code className="min-w-0 text-xs break-all">{hook.url}</code><CopyButton text={hook.url} label="webhook URL" /></span>
            <span className="flex items-center gap-1"><code className="min-w-0 text-xs break-all">{hook.secret}</code><CopyButton text={hook.secret} label="webhook secret" /></span>
            <span><Button type="button" variant="outline" size="sm" onClick={() => setHook(null)}>I've saved the secret</Button></span>
          </AlertDescription>
        </Alert>
      )}
      {connections.isPending && <Skeleton className="h-24" />}
      {connections.isError && <ErrorNotice error={connections.error} onRetry={() => connections.refetch()} />}
      {connections.data?.length === 0 && <EmptyState title="No Git servers yet" body="Connect one so that apps can be built from a repo." action={add} />}
      <div className="grid gap-4">
        {connections.data?.map((c) => (
          <Card key={c.id}>
            <CardHeader>
              <CardTitle className="flex flex-wrap items-center gap-2" {...h2}>
                {c.name}
                {c.anonymous && <Badge variant="outline">Public repos only</Badge>}
                {c.githubAppId != null && <Badge variant="outline">GitHub App</Badge>}
                {c.skipTlsVerify && <Badge variant="destructive">Certificate not checked</Badge>}
              </CardTitle>
              <CardDescription>{providers[c.provider] ?? c.provider}</CardDescription>
              <CardAction className="flex gap-1">
                <ConnectionDialog existing={c} onWebhook={setHook}
                  trigger={<Button variant="ghost" size="icon" aria-label={`Edit ${c.name}`}><Pencil /></Button>} />
                <ConfirmDialog
                  trigger={
                    <Button variant="ghost" size="icon" disabled={c.appCount > 0}
                      aria-label={c.appCount > 0 ? `Disconnect ${c.name}, unavailable while ${c.appCount === 1 ? "an app uses" : `${c.appCount} apps use`} it` : `Disconnect ${c.name}`}>
                      <Trash2 />
                    </Button>
                  }
                  title={`Disconnect ${c.name}?`}
                  description="No app builds from it. Its webhook stops working, and apps can no longer be created from this server until it's connected again."
                  confirmLabel="Disconnect"
                  onConfirm={() => api.delete(`/git-connections/${c.id}`).then(() => queryClient.invalidateQueries({ queryKey: ["git-connections"] }))}
                />
              </CardAction>
            </CardHeader>
            <CardContent>
              <Facts items={[
                { label: "Server", value: <code className="font-mono text-xs">{c.baseUrl === githubAPI ? "github.com" : c.baseUrl}</code> },
                { label: "Signs in with", value: c.anonymous
                  ? "Nothing: public repos only"
                  : c.githubAppId != null ? <>GitHub App <code className="font-mono text-xs">{c.githubAppId}</code></> : "Access token" },
                { label: "Checks every", value: every(c.pollSeconds) },
                { label: `Allowed ${ownerWord(c.provider)}`, value: c.allowedOwners?.length
                  ? <span className="flex flex-wrap gap-1">{c.allowedOwners.map((o) => <Badge key={o} variant="outline" className="font-mono">{o}</Badge>)}</span>
                  : "All" },
                { label: "Used by", value: c.appCount > 0
                  ? `${c.appCount} ${c.appCount === 1 ? "app" : "apps"}. It can't be disconnected while they use it.`
                  : "No apps" },
                { label: "Webhook", value: (
                  <span className="flex items-center gap-1">
                    <code className="min-w-0 font-mono text-xs break-all">{c.webhookUrl}</code>
                    <CopyButton text={c.webhookUrl} label={`${c.name} webhook URL`} />
                  </span>
                ) },
              ]} />
            </CardContent>
          </Card>
        ))}
      </div>
    </Page>
  )
}
