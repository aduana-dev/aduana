import { useCallback, useRef, useState } from "react"

// How long after the reader's own wheel, touch, key or pointer input a scroll counts as theirs.
const inputWindow = 800

// useFollowScroll keeps a log pane on its newest line while following. Only the reader
// scrolling away stops following, and reaching the bottom again resumes it: the scrolls
// the pane makes itself as lines arrive never do, however fast the lines come.
// Spread paneProps onto the scrolling element and call onScroll from its scroll handler.
export function useFollowScroll<T extends HTMLElement = HTMLDivElement>() {
  const box = useRef<T>(null)
  const [follow, setFollowState] = useState(true)
  const followRef = useRef(true)
  const lastInput = useRef(0)

  const setFollow = useCallback((on: boolean) => {
    followRef.current = on
    setFollowState(on)
  }, [])
  const toBottom = useCallback(() => {
    const el = box.current
    if (el) el.scrollTop = el.scrollHeight
  }, [])
  const markInput = useCallback(() => { lastInput.current = Date.now() }, [])

  // onScroll returns true when following resumed, false when it stopped, and null when
  // nothing changed.
  const onScroll = useCallback((): boolean | null => {
    const el = box.current
    if (!el || Date.now() - lastInput.current > inputWindow) return null
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 16
    if (atBottom === followRef.current) return null
    setFollow(atBottom)
    return atBottom
  }, [setFollow])

  return {
    box, follow, followRef, setFollow, toBottom, onScroll,
    // Give the pane overscroll-contain too, so wheel and touch at its ends stay in it
    // instead of scrolling the page.
    paneProps: { onWheel: markInput, onTouchMove: markInput, onKeyDown: markInput, onPointerDown: markInput, tabIndex: 0 },
  }
}
