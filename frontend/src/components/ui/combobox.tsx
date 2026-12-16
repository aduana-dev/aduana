import * as React from "react"
import { ChevronDownIcon } from "lucide-react"
import { cn } from "cn"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList, CommandSeparator } from "@/components/ui/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"

export type ComboboxOption = {
  value: string
  // What the list and the closed trigger show.
  label: React.ReactNode
  // What typing matches. Defaults to the label when that is a string, else the value.
  text?: string
  // Shown in the trigger instead of the label, when the list's row is too busy for it.
  display?: React.ReactNode
  className?: string
  disabled?: boolean
}

export type ComboboxGroup = { heading?: string; options: ComboboxOption[] }

// Combobox is a Select for lists that can grow: typing narrows them and the list scrolls.
// Give it options for a flat list, or groups for headed ones. For lists too long to load,
// give onSearchChange: typing then asks the caller for matching options instead of
// narrowing the ones it has.
function Combobox({
  value, onValueChange, options, groups, placeholder = "Select…", searchPlaceholder = "Search", emptyText = "Nothing matches.",
  disabled, size = "default", className, contentClassName, align = "start", id, "aria-label": ariaLabel, title,
  search, onSearchChange, searching, valueDisplay, footer,
}: {
  value: string
  onValueChange: (value: string) => void
  options?: ComboboxOption[]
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
  title?: string
  // What's typed, and where it goes, when the caller finds the options.
  search?: string
  onSearchChange?: (search: string) => void
  // The caller is still finding options for what's typed.
  searching?: boolean
  // Shown in the trigger when the chosen value isn't among the options found.
  valueDisplay?: React.ReactNode
  // A note under the list, such as how much of it is shown.
  footer?: React.ReactNode
}) {
  const [open, setOpen] = React.useState(false)
  const all = groups ?? [{ options: options ?? [] }]
  const selected = all.flatMap((g) => g.options).find((o) => o.value === value)
  const pick = (v: string) => { onValueChange(v); setOpen(false) }
  return (
    // Modal, so the list scrolls with the wheel when this sits inside a dialog.
    <Popover open={open} onOpenChange={setOpen} modal>
      <PopoverTrigger asChild>
        <button
          type="button" id={id} role="combobox" aria-expanded={open} aria-label={ariaLabel} title={title} disabled={disabled}
          data-slot="combobox-trigger" data-size={size} data-placeholder={selected ? undefined : ""}
          className={cn(
            "flex w-fit items-center justify-between gap-1.5 rounded-lg border border-input bg-transparent py-2 pr-2 pl-2.5 text-sm whitespace-nowrap transition-colors outline-none select-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 disabled:cursor-not-allowed disabled:opacity-50 aria-invalid:border-destructive data-placeholder:text-muted-foreground data-[size=default]:h-8 data-[size=sm]:h-7 data-[size=sm]:rounded-[min(var(--radius-md),10px)] dark:bg-input/30 dark:hover:bg-input/50 [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
            className,
          )}
        >
          <span className="flex min-w-0 items-center gap-1.5 truncate">{selected ? (selected.display ?? selected.label) : value && valueDisplay ? valueDisplay : placeholder}</span>
          <ChevronDownIcon className="text-muted-foreground pointer-events-none size-4" />
        </button>
      </PopoverTrigger>
      <PopoverContent align={align} className={cn("w-(--radix-popover-trigger-width) min-w-56 p-0", contentClassName)}>
        <Command shouldFilter={!onSearchChange}>
          <CommandInput placeholder={searchPlaceholder} value={search} onValueChange={onSearchChange} />
          <CommandList>
            <CommandEmpty>{searching ? "Searching…" : emptyText}</CommandEmpty>
            {all.map((g, i) => (
              <React.Fragment key={i}>
                {i > 0 && <CommandSeparator />}
                <CommandGroup heading={g.heading}>
                  {g.options.map((o) => (
                    <CommandItem
                      key={o.value} value={o.text ?? (typeof o.label === "string" ? o.label : o.value)} keywords={[o.value]}
                      disabled={o.disabled} data-checked={o.value === value} className={o.className} onSelect={() => pick(o.value)}
                    >
                      {o.label}
                    </CommandItem>
                  ))}
                </CommandGroup>
              </React.Fragment>
            ))}
          </CommandList>
          {footer && <div className="text-muted-foreground border-t px-3 py-2 text-xs">{footer}</div>}
        </Command>
      </PopoverContent>
    </Popover>
  )
}

export { Combobox }
