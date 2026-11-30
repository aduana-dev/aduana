import { Info } from "lucide-react"
import type { ReactNode } from "react"

import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

// InfoTip is a small info icon that shows help text on hover or focus, so a field's
// explanation doesn't take up room under it. Put it beside a Label, not inside one:
// clicking inside a label toggles its control.
export function InfoTip({ children, label = "More info" }: { children: ReactNode; label?: string }) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <button type="button" aria-label={label} className="text-muted-foreground hover:text-foreground inline-flex shrink-0 rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring">
          <Info className="size-3.5" />
        </button>
      </TooltipTrigger>
      <TooltipContent className="block leading-relaxed">{children}</TooltipContent>
    </Tooltip>
  )
}
