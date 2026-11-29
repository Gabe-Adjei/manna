// The "How this works, in 30 seconds" box at the top of the page.
import { useState } from 'react'

// Where the page remembers that this viewer closed the intro.
const KEY = 'gpusched.intro.closed'

// readClosed reports whether the viewer closed the intro before. Storage can be
// blocked, so it falls back to showing it.
function readClosed(): boolean {
  try { return localStorage.getItem(KEY) === '1' } catch { return false }
}

/** The four ideas needed to read the page. Open on the first visit, remembers if closed. */
export function Intro() {
  const [open, setOpen] = useState(() => !readClosed())
  const toggle = (e: React.SyntheticEvent<HTMLDetailsElement>) => {
    const isOpen = e.currentTarget.open
    setOpen(isOpen)
    try { localStorage.setItem(KEY, isOpen ? '0' : '1') } catch { /* storage unavailable */ }
  }
  return (
    <details className="intro" open={open} onToggle={toggle}>
      <summary>How this works, in 30 seconds</summary>
      <ol className="intro-grid">
        <li>
          <b>32 GPUs, 4 machines</b>
          <span>Each square on the grid below is one GPU. Every machine holds 8.</span>
        </li>
        <li>
          <b>Big jobs come in parts</b>
          <span>A big job is split into parts. Each part needs its GPUs on a single machine.</span>
        </li>
        <li>
          <b>All parts, or no work</b>
          <span>A job only does work once every part has GPUs. Parts placed early just sit there, wasting their GPUs. That waste shows up in <em className="orange">orange</em>.</span>
        </li>
        <li>
          <b>Time moves in steps</b>
          <span>Each step, new jobs arrive, the scheduler hands out GPUs, and running jobs do one step of work.</span>
        </li>
      </ol>
    </details>
  )
}
