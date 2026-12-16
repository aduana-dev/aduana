import * as React from "react"
import { ChevronDownIcon, XIcon } from "lucide-react"
import { cn } from "cn"
import type { ComboboxGroup } from "@/components/ui/combobox"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList, CommandSeparator } from "@/components/ui/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"

// MultiCombobox picks any number of values from a list that can grow: typing narrows it,
// and the list stays open while you pick. The closed trigger shows the placeholder, the
// one value picked, or how many are.
function MultiCombobox({
  value, onValueChange, options, groups, placeholder = "Select…", searchPlaceholder = "Search", emptyText = "Nothing matches.",
  disabled, size = "default", className, contentClassName, align = "start", id, "aria-label": ariaLabel,
}: {
  value: string[]
  onValueChange: (value: string[]) => void
  options?: ComboboxGroup["options"]
  groups?: ComboboxGroup[]
  placeholder?: string
  searchPlaceholder?: string
  emptyText?: string
  disabled?: boolean
  size?: "sm" | "default"
  className?: string
  contentClassName?: string
  align?: "start" | "center" | "end"
  id?: string
  "aria-label"?: string
}) {
  const [open, setOpen] = React.useState(false)
  const all = groups ?? [{ options: options ?? [] }]
  const picked = new Set(value)
  const known = all.flatMap((g) => g.options)
  const first = value.length === 1 ? known.find((o) => o.value === value[0]) : undefined
  const toggle = (v: string) => onValueChange(picked.has(v) ? value.filter((x) => x !== v) : [...value, v])
  return (
    <Popover open={open} onOpenChange={setOpen} modal>
      <div className={cn("relative w-fit", className)}>
        <PopoverTrigger asChild>
          <button
            type="button" id={id} role="combobox" aria-expanded={open} aria-label={ariaLabel} disabled={disabled}
            data-slot="combobox-trigger" data-size={size} data-placeholder={value.length ? undefined : ""}
            className={cn(
              "flex w-full items-center justify-between gap-1.5 rounded-lg border border-input bg-transparent py-2 pr-2 pl-2.5 text-sm whitespace-nowrap transition-colors outline-none select-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 disabled:cursor-not-allowed disabled:opacity-50 data-placeholder:text-muted-foreground data-[size=default]:h-8 data-[size=sm]:h-7 dark:bg-input/30 dark:hover:bg-input/50 [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
              value.length > 0 && "border-primary/40 pr-8",
            )}
          >
            <span className="flex min-w-0 items-center gap-1.5 truncate">
              {value.length === 0 && placeholder}
              {value.length === 1 && (first ? (first.display ?? first.label) : value[0])}
              {value.length > 1 && (
                <>
                  {placeholder}
                  <span className="bg-primary text-primary-foreground rounded-full px-1.5 text-xs tabular-nums">{value.length}</span>
                </>
              )}
            </span>
            {value.length === 0 && <ChevronDownIcon className="text-muted-foreground pointer-events-none size-4" />}
          </button>
        </PopoverTrigger>
        {value.length > 0 && (
          // Outside the trigger, so clearing doesn't open the list.
          <button
            type="button" aria-label={`Clear ${ariaLabel ?? placeholder}`} disabled={disabled} onClick={() => onValueChange([])}
            className="text-muted-foreground hover:text-foreground absolute top-1/2 right-1.5 -translate-y-1/2 rounded-sm p-0.5 outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
          >
            <XIcon className="size-3.5" />
          </button>
        )}
      </div>
      <PopoverContent align={align} className={cn("w-72 p-0", contentClassName)}>
        <Command>
          <CommandInput placeholder={searchPlaceholder} />
          <CommandList>
            <CommandEmpty>{emptyText}</CommandEmpty>
            {all.map((g, i) => g.options.length > 0 && (
              <React.Fragment key={g.heading ?? i}>
                {i > 0 && <CommandSeparator />}
                <CommandGroup heading={g.heading}>
                  {g.options.map((o) => (
                    <CommandItem
                      key={o.value} value={`${o.value} ${o.text ?? (typeof o.label === "string" ? o.label : "")}`}
                      disabled={o.disabled} data-checked={picked.has(o.value)}
                      className={o.className} onSelect={() => toggle(o.value)}
                    >
                      {o.label}
                    </CommandItem>
                  ))}
                </CommandGroup>
              </React.Fragment>
            ))}
          </CommandList>
          {value.length > 0 && (
            <div className="border-t p-1">
              <button type="button" className="hover:bg-muted w-full rounded-sm px-2 py-1.5 text-left text-sm" onClick={() => onValueChange([])}>
                Clear selection
              </button>
            </div>
          )}
        </Command>
      </PopoverContent>
    </Popover>
  )
}

export { MultiCombobox }
