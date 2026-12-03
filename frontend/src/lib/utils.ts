export { cn } from "cn"

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" })
const units: [number, Intl.RelativeTimeFormatUnit][] = [[60, "second"], [60, "minute"], [24, "hour"], [7, "day"], [4.345, "week"], [12, "month"], [Infinity, "year"]]

// timeAgo says how long ago a time was, such as "5 minutes ago".
export function timeAgo(iso: string) {
  let v = (new Date(iso).getTime() - Date.now()) / 1000
  for (const [n, unit] of units) {
    if (Math.abs(v) < n) return rtf.format(Math.round(v), unit)
    v /= n
  }
  return ""
}

// tech is for technical values (addresses, tokens, names): no autofill, auto-capitalising or spell-checking.
export const tech = { autoComplete: "off", autoCapitalize: "none", spellCheck: false } as const
