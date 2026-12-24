import { useEffect, useState } from "react"

// useDebounced is value once it has stopped changing for a moment, so typing doesn't
// send a request per key.
export function useDebounced<T>(value: T, ms = 300): T {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const t = setTimeout(() => setSettled(value), ms)
    return () => clearTimeout(t)
  }, [value, ms])
  return settled
}
