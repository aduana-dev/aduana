import { Toaster as Ding } from "@yusufceng1z/ding-react"
import { useEffect, useState } from "react"

// The app picks its theme with the `dark` class on <html> (see theme.ts), not only the system setting,
// so the toaster follows that class.
function useHtmlTheme() {
  const [dark, setDark] = useState(() => document.documentElement.classList.contains("dark"))
  useEffect(() => {
    const el = document.documentElement
    const obs = new MutationObserver(() => setDark(el.classList.contains("dark")))
    obs.observe(el, { attributes: true, attributeFilter: ["class"] })
    return () => obs.disconnect()
  }, [])
  return dark ? "dark" : "light"
}

// Bottom-right keeps toasts clear of the floating Apply bar at the top of the canvas.
export function Toaster() {
  return <Ding position="bottom-right" theme={useHtmlTheme()} />
}
