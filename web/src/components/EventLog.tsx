// The step-by-step log, in plain sentences, newest first.
import { useState } from 'react'
import type { SimEvent } from '../types'
import { eventText } from '../explain'

/** A plain-language history of what the scheduler did, newest first. */
export function EventLog({ events }: { events: SimEvent[] }) {
  const [detailed, setDetailed] = useState(false)
  const shown = events
    .map((e) => ({ e, text: eventText(e, detailed) }))
    .filter((x): x is { e: SimEvent; text: string } => x.text !== null)
    .slice(-120)
    .reverse()
  return (
    <div>
      <label className="check">
        <input type="checkbox" checked={detailed} onChange={(e) => setDetailed(e.target.checked)} /> Also show every part being placed
      </label>
      <ol className="events">
        {shown.length === 0 && <li className="muted">Nothing has happened yet.</li>}
        {shown.map(({ e, text }, i) => (
          <li key={`${e.time}-${i}-${e.kind}-${e.task ?? e.job}`} className={`ev ${e.kind}`}>
            <span className="tnum muted ev-time">Step {e.time}</span>
            <span>{text}</span>
          </li>
        ))}
      </ol>
    </div>
  )
}
