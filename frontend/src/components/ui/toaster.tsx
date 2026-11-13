import { Toaster as Ding, toast } from "@yusufceng1z/ding-react"
import { useEffect, useState } from "react"

// Sound is off by default in Ding. Browsers keep audio locked until the first click or key press,
// which always comes before a toast here. Springs make the toast arrive with a small bounce.
toast.configure({
  sound: true,
  volume: 0.4,
  springs: { enter: { stiffness: 260, damping: 16 } },
})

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

// Every notification shows at the top center. While the floating Apply bar is there, toasts
// sit just below it instead of on top of it (see index.css).
export function Toaster() {
  return <Ding position="top-center" theme={useHtmlTheme()} />
}
