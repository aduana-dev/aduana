import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Check, Copy } from "lucide-react"
import { useState } from "react"

import { ErrorNotice } from "@/components/page"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type OAuthGrant } from "@/lib/api"

type Grants = { grants: OAuthGrant[]; enabled: boolean; url: string }

function CopyLine({ text }: { text: string }) {
  const [copied, setCopied] = useState(false)
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    } catch {
      // The text stays selectable when the clipboard isn't available.
    }
  }
  return (
    <div className="bg-muted flex w-full min-w-0 items-center gap-2 rounded-md border px-3 py-2">
      <code className="min-w-0 flex-1 text-xs break-words select-all">{text}</code>
      <Button type="button" variant="ghost" size="icon" className="size-7 shrink-0" aria-label="Copy" onClick={copy}>
        {copied ? <Check /> : <Copy />}
      </Button>
    </div>
  )
}

// ConnectClaudeDialog shows how to connect Claude Code to aduana over MCP.
export function ConnectClaudeDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const grants = useQuery({ queryKey: ["oauth-grants"], queryFn: () => api.get<Grants>("/oauth/grants"), enabled: open })
  const g = grants.data
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>Connect Claude Code</DialogTitle>
          <DialogDescription>
            Claude Code can then see your projects and, if you allow it, create apps, change settings and deploy, with your permissions.
          </DialogDescription>
        </DialogHeader>
        {grants.isError && <ErrorNotice error={grants.error} />}
        {g && !g.enabled && (
          <Alert>
            <AlertDescription>MCP is turned off on this aduana. Ask whoever runs it.</AlertDescription>
          </Alert>
        )}
        {g?.enabled && (
          <ol className="min-w-0 list-decimal space-y-3 pl-5 text-sm">
            <li>
              Add aduana to Claude Code:
              <div className="mt-2 min-w-0">
                <CopyLine text={`claude mcp add --transport http aduana ${g.url}`} />
              </div>
            </li>
            <li>In Claude Code, run <code className="text-xs">/mcp</code>, pick <strong>aduana</strong> and choose <strong>Authenticate</strong>.</li>
            <li>Your browser opens aduana. Choose <strong>Read only</strong> or <strong>Read and change</strong>, then <strong>Allow</strong>.</li>
            <li>Ask Claude about your apps, for example "why is checkout failing in staging?".</li>
          </ol>
        )}
        <p className="text-muted-foreground text-xs">
          A connection lasts a few days, then you sign in again. Deploys always show you their plan before anything ships.
          See your connections, or end one, under Profile → Connected apps. <a className="underline" href="/docs/user-guide/connect-claude-code/" target="_blank" rel="noreferrer">How it works</a>
        </p>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>Close</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// UserConnectionsDialog lets an admin see and end someone's MCP connections.
export function UserConnectionsDialog({ user, onClose }: { user: { id: string; displayName: string } | null; onClose: () => void }) {
  const qc = useQueryClient()
  const key = ["user-oauth-grants", user?.id]
  const grants = useQuery({
    queryKey: key, enabled: !!user,
    queryFn: () => api.get<{ grants: OAuthGrant[] }>(`/users/${user!.id}/oauth-grants`).then((r) => r.grants),
  })
  const revoke = useMutation({
    mutationFn: (id: string) => api.delete(`/users/${user!.id}/oauth-grants/${id}`),
    onSuccess: () => qc.invalidateQueries({ queryKey: key }),
  })
  return (
    <Dialog open={!!user} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{user?.displayName}'s connected apps</DialogTitle>
          <DialogDescription>MCP clients, such as Claude Code, this person allowed to act as them. Disconnecting one stops it at once.</DialogDescription>
        </DialogHeader>
        {grants.isError && <ErrorNotice error={grants.error} />}
        {revoke.error && <Alert variant="destructive"><AlertDescription>{revoke.error.message}</AlertDescription></Alert>}
        <div className="overflow-x-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>App</TableHead>
                <TableHead>May</TableHead>
                <TableHead>Last used</TableHead>
                <TableHead>Ends</TableHead>
                <TableHead />
              </TableRow>
            </TableHeader>
            <TableBody>
              {grants.data?.length === 0 && (
                <TableRow><TableCell colSpan={5} className="text-muted-foreground text-sm">No apps are connected.</TableCell></TableRow>
              )}
              {grants.data?.map((c) => (
                <TableRow key={c.id}>
                  <TableCell>
                    <div className="font-medium">{c.clientName}</div>
                    <div className="text-muted-foreground font-mono text-xs">{c.redirectHost}</div>
                  </TableCell>
                  <TableCell>{c.scope === "write" ? "Read and change" : "Read only"}</TableCell>
                  <TableCell className="text-sm">{c.lastUsedAt ? new Date(c.lastUsedAt).toLocaleString() : "Not yet"}</TableCell>
                  <TableCell className="text-sm">{new Date(c.expiresAt).toLocaleDateString()}</TableCell>
                  <TableCell className="text-right">
                    <Button variant="outline" size="sm" disabled={revoke.isPending} onClick={() => revoke.mutate(c.id)}>Disconnect</Button>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Close</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
