import { Check, Copy } from "lucide-react"
import { useEffect, useState } from "react"
import { toast } from "@yusufceng1z/ding-react"

import { Button } from "@/components/ui/button"

// CopyButton copies a value, and shows a tick for a moment so it's clear it worked.
export function CopyButton({ text, label, className }: { text: string; label: string; className?: string }) {
  const [done, setDone] = useState(false)
  useEffect(() => {
    if (!done) return
    const t = window.setTimeout(() => setDone(false), 2000)
    return () => window.clearTimeout(t)
  }, [done])
  return (
    <Button type="button" variant="ghost" size="icon-xs" className={className} aria-label={done ? `${label} copied` : `Copy ${label}`}
      onClick={() => navigator.clipboard.writeText(text).then(() => setDone(true), () => toast.error(`Couldn't copy the ${label}`))}>
      {done ? <Check /> : <Copy />}
    </Button>
  )
}
