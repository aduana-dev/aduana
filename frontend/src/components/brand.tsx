import { Boxes } from "lucide-react"

export function Brand() {
  return (
    <div className="flex items-center gap-2 font-semibold tracking-tight">
      <span className="bg-primary text-primary-foreground flex size-7 shrink-0 items-center justify-center rounded-md">
        <Boxes className="size-4" />
      </span>
      <span className="group-data-[collapsible=icon]:hidden">aduana</span>
    </div>
  )
}
