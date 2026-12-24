import { cn } from "@/lib/utils"

// The clearance stamp: a blue ring and dotted inner ring around an "a" in the text colour, tilted like a
// hand-pressed stamp. Drawn inline so it follows the app's light/dark theme rather than the OS one.
export function BrandMark({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 48 48" aria-hidden="true" className={cn("shrink-0", className)}>
      <g transform="rotate(-10 24 24)" fill="none" stroke="currentColor" strokeLinecap="round">
        <g className="text-brand">
          <circle cx="24" cy="24" r="20.5" strokeWidth="3" />
          <circle cx="24" cy="24" r="15.5" strokeWidth="1.8" strokeDasharray="0.01 3.735" />
        </g>
        <g className="text-foreground" strokeWidth="3.2">
          <circle cx="24" cy="24" r="6" />
          <path d="M30 18V30" />
        </g>
      </g>
    </svg>
  )
}

// Flex centring puts the mark's centre on the middle of the line box, which in Geist sits 0.05em above
// the middle of the lowercase letters. The nudge lines the stamp's "a" up with the "a"s of "aduana".
// Collapsed to icons, the sidebar is 3rem wide, so the mark drops back to size-7 there.
export function Brand({ className, markClassName }: { className?: string; markClassName?: string }) {
  return (
    <div className={cn("flex items-center gap-2.5 text-xl font-semibold tracking-tight", className)}>
      <BrandMark className={cn("size-9 translate-y-[0.05em] group-data-[collapsible=icon]:size-7", markClassName)} />
      <span className="group-data-[collapsible=icon]:hidden">aduana</span>
    </div>
  )
}
