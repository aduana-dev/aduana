import { useMutation } from "@tanstack/react-query"
import { useState, type FormEvent, type ReactNode } from "react"

import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger,
} from "@/components/ui/dialog"
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"

// A one-field create dialog, shared by projects and groups.
export function NameDialog({
  trigger, title, description, label, submitLabel, onSubmit,
}: {
  trigger: ReactNode
  title: string
  description: string
  label: string
  submitLabel: string
  onSubmit: (name: string) => Promise<unknown>
}) {
  const [open, setOpen] = useState(false)
  const [name, setName] = useState("")
  const save = useMutation({
    mutationFn: () => onSubmit(name),
    onSuccess: () => {
      setOpen(false)
      setName("")
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    save.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); save.reset() }}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent>
        <form onSubmit={submit} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>{description}</DialogDescription>
          </DialogHeader>
          {save.error && (
            <Alert variant="destructive">
              <AlertDescription>{save.error.message}</AlertDescription>
            </Alert>
          )}
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="name">{label}</FieldLabel>
              <Input id="name" autoFocus required maxLength={64} value={name} onChange={(e) => setName(e.target.value)} />
            </Field>
          </FieldGroup>
          <DialogFooter>
            <Button type="submit" disabled={save.isPending}>{submitLabel}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// ConfirmDialog asks before something destructive. It opens from its trigger, or from the
// parent when open and onOpenChange are given.
export function ConfirmDialog({
  trigger, title, description, confirmLabel, onConfirm, open: controlled, onOpenChange,
}: {
  trigger?: ReactNode
  title: string
  description: string
  confirmLabel: string
  onConfirm: () => Promise<unknown>
  open?: boolean
  onOpenChange?: (open: boolean) => void
}) {
  const [own, setOwn] = useState(false)
  const open = controlled ?? own
  const setOpen = (v: boolean) => { setOwn(v); onOpenChange?.(v) }
  const run = useMutation({ mutationFn: onConfirm, onSuccess: () => setOpen(false) })
  return (
    <Dialog open={open} onOpenChange={(v) => { setOpen(v); run.reset() }}>
      {trigger && <DialogTrigger asChild>{trigger}</DialogTrigger>}
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        {run.error && (
          <Alert variant="destructive">
            <AlertDescription>{run.error.message}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <Button variant="outline" onClick={() => setOpen(false)}>Cancel</Button>
          <Button variant="destructive" disabled={run.isPending} onClick={() => run.mutate()}>{confirmLabel}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
