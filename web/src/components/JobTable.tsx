// The jobs table: one row per job, problem jobs first.
import { useState } from 'react'
import type { JobState, JobView } from '../types'
import { needs, statusText, whyText } from '../explain'

// Sort order for the table: problem jobs first, finished jobs last.
const ORDER: Record<JobState, number> = { partial: 0, running: 1, pending: 2, waiting: 3, done: 4 }

// Props for JobTable. hoveredJob is shared with the grids.
interface Props {
  jobs: JobView[]
  hoveredJob: string | null
  onHoverJob: (job: string | null) => void
}

// JobTable lists every job with its size, status, progress and a plain-language
// reason when it is waiting.
export function JobTable({ jobs, hoveredJob, onHoverJob }: Props) {
  const [hideDone, setHideDone] = useState(false)
  const rows = jobs
    .filter((j) => !hideDone || j.state !== 'done')
    .sort((a, b) => ORDER[a.state] - ORDER[b.state] || a.arrival - b.arrival || a.id.localeCompare(b.id))

  return (
    <div>
      <p className="card-help">
        A job needs a set amount of work, counted in steps. It only makes progress while
        all of its parts have GPUs. Problem jobs are listed first.
      </p>
      <label className="check">
        <input type="checkbox" checked={hideDone} onChange={(e) => setHideDone(e.target.checked)} /> Hide finished jobs
      </label>
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>Job</th><th>Needs</th><th>Status</th><th>Work done</th><th>What is going on</th>
            </tr>
          </thead>
          <tbody>
            {rows.length === 0 && <tr><td colSpan={5} className="muted">No jobs to show.</td></tr>}
            {rows.map((j) => (
              <tr
                key={j.id}
                className={j.id === hoveredJob ? 'hl' : undefined}
                onMouseEnter={() => onHoverJob(j.id)}
                onMouseLeave={() => onHoverJob(null)}
              >
                <td>
                  <span className="mono">{j.id}</span>
                  <span className="muted small block">{j.queue}</span>
                </td>
                <td className="tnum">{needs(j)}</td>
                <td><span className={`badge ${j.state}`}>{statusText(j)}</span></td>
                <td>
                  <div className="progress" aria-label={`${j.progress} of ${j.duration} steps`}>
                    <div style={{ width: `${(100 * j.progress) / j.duration}%` }} />
                  </div>
                  <span className="muted tnum small">{j.progress} / {j.duration} steps</span>
                </td>
                <td className="reason" title={j.reason}>{whyText(j)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}
