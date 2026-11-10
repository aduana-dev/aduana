import { useEffect, useState } from "react"

type Theme = "light" | "dark"

export function initialTheme(): Theme {
  try {
    const saved = localStorage.getItem("aduana-theme")
    if (saved === "light" || saved === "dark") return saved
  } catch {
    // Storage can be blocked; the system setting still applies.
  }
  return window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light"
}

export function useTheme() {
  const [theme, setTheme] = useState<Theme>(initialTheme)
  useEffect(() => {
    document.documentElement.classList.toggle("dark", theme === "dark")
    try {
      localStorage.setItem("aduana-theme", theme)
    } catch {
      // Not remembered, which is fine.
    }
  }, [theme])
  return { theme, toggle: () => setTheme(theme === "dark" ? "light" : "dark") }
}
