import type { Frame, Summary } from '../types'

const pct = (n: number, d: number) => (d ? Math.round((100 * n) / d) : 0)

/** Three numbers that tell the story: work being done, waste, and jobs finished. */
export function StatTiles({ frame, summary }: { frame: Frame; summary: Summary | null }) {
  const m = frame.metrics
  const total = (frame.jobs ?? []).length
  return (
    <section className="tiles" aria-label="Key numbers">
      <div className="tile">
        <span className="tile-label"><i className="swatch active" aria-hidden />GPUs working</span>
        <span className="tile-value">{m.activeGPUs}<small> of {m.totalGPUs}</small></span>
        <span className="tile-sub">
          {summary ? `${Math.round(summary.utilization * 100)}% on average so far` : `${pct(m.activeGPUs, m.totalGPUs)}% right now`}
        </span>
      </div>
      <div className={`tile${m.strandedGPUs ? ' tile-bad' : ''}`}>
        <span className="tile-label"><i className="swatch stranded" aria-hidden />GPUs wasted</span>
        <span className="tile-value">{m.strandedGPUs}</span>
        <span className="tile-sub">reserved by a job that cannot run yet</span>
      </div>
      <div className="tile">
        <span className="tile-label">Jobs finished</span>
        <span className="tile-value">{m.doneJobs}<small> of {total}</small></span>
        <span className="tile-sub">
          {summary && summary.finished > 0 ? `average wait ${summary.meanWait.toFixed(1)} steps` : 'none finished yet'}
        </span>
      </div>
    </section>
  )
}
