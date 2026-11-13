import { ArrowUp, Bot, Sparkles, X } from "lucide-react"
import { useEffect, useRef, useState, type FormEvent } from "react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { cn } from "@/lib/utils"

type Message = { id: number; from: "you" | "agent"; text: string }

const suggestions = [
  "Why is an app unhealthy?",
  "Summarize today's changes",
  "Which apps can reach the internet?",
]

// AgentPanel is where the project's agent will chat. It isn't connected to anything yet:
// it keeps the conversation in this panel and says so in its replies.
export function AgentPanel({ projectName, onClose }: { projectName: string; onClose: () => void }) {
  const [messages, setMessages] = useState<Message[]>([])
  const [draft, setDraft] = useState("")
  const nextId = useRef(0)
  const end = useRef<HTMLDivElement>(null)
  useEffect(() => { end.current?.scrollIntoView({ block: "end" }) }, [messages.length])

  function send(text: string) {
    const t = text.trim()
    if (!t) return
    setMessages((m) => [
      ...m,
      { id: nextId.current++, from: "you", text: t },
      { id: nextId.current++, from: "agent", text: `I'm not connected yet. Soon I'll be able to answer questions about ${projectName} and prepare changes for you to review before they're applied.` },
    ])
    setDraft("")
  }
  const submit = (e: FormEvent) => { e.preventDefault(); send(draft) }

  return (
    <aside aria-label="Agent" className="bg-card flex min-h-0 flex-1 flex-col overflow-hidden rounded-xl border">
      <header className="flex items-center gap-2 border-b px-4 py-3">
        <Bot className="text-muted-foreground size-4" />
        <h2 className="text-sm font-semibold">Agent</h2>
        <Badge variant="outline" className="text-[10px]">Preview</Badge>
        <Button variant="ghost" size="icon" className="ml-auto size-7" aria-label="Close agent" onClick={onClose}><X /></Button>
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto p-4">
        {messages.length === 0 ? (
          <div className="flex h-full flex-col items-center justify-center gap-4 text-center">
            <span className="bg-muted flex size-11 items-center justify-center rounded-full border"><Sparkles className="size-5" /></span>
            <div className="grid gap-1">
              <p className="text-sm font-medium">Ask about {projectName}</p>
              <p className="text-muted-foreground text-xs">The agent is coming soon. You can try the chat now.</p>
            </div>
            <div className="grid w-full gap-2">
              {suggestions.map((s) => (
                <button key={s} type="button" onClick={() => send(s)}
                  className="hover:bg-muted/60 rounded-lg border px-3 py-2 text-left text-xs transition-colors">{s}</button>
              ))}
            </div>
          </div>
        ) : (
          <div className="grid gap-3">
            {messages.map((m) => (
              <div key={m.id} className={cn("max-w-[85%] rounded-xl px-3 py-2 text-sm",
                m.from === "you" ? "bg-primary text-primary-foreground justify-self-end" : "bg-muted justify-self-start")}>
                {m.text}
              </div>
            ))}
            <div ref={end} />
          </div>
        )}
      </div>
      <form onSubmit={submit} className="border-t p-3">
        <div className="relative">
          <Textarea value={draft} onChange={(e) => setDraft(e.target.value)} placeholder="Ask the agent…" rows={2}
            className="min-h-0 resize-none pr-11"
            onKeyDown={(e) => { if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); send(draft) } }} />
          <Button type="submit" size="icon" className="absolute right-2 bottom-2 size-7" disabled={!draft.trim()} aria-label="Send"><ArrowUp /></Button>
        </div>
      </form>
    </aside>
  )
}
