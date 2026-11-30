// The cluster picture: every GPU as a square, grouped by machine and rack.
import type { Frame } from '../types'
import { machineName, rackName, statusText } from '../explain'

// Props for ClusterGrid. hoveredJob is shared with the other grid and the jobs
// table, so hovering a job anywhere highlights it everywhere.
interface Props {
  frame: Frame
  hoveredJob: string | null
  onHoverJob: (job: string | null) => void
}

/** What the squares mean. Shown once above one grid, or above a pair of grids. */
export function GridLegend() {
  return (
    <>
      <p className="card-help">
        Each square is one GPU. The label inside is the job using it. Hover a square or a job
        to see all of that job's parts.
      </p>
      <div className="legend" aria-label="Legend">
        <span><i className="swatch active" aria-hidden />Working</span>
        <span><i className="swatch stranded" aria-hidden />Wasted (reserved, idle)</span>
        <span><i className="swatch free" aria-hidden />Free</span>
        <span title="Free, but on a machine that is partly busy, so a big part needing a whole machine cannot use it">
          <i className="swatch fragmented" aria-hidden />Free, but scattered
        </span>
        <span title="Free, but being saved for a job that has waited too long; nothing new starts on this machine">
          <i className="swatch saved" aria-hidden />Saved for a waiting job
        </span>
      </div>
    </>
  )
}

// ClusterGrid draws racks, machines and one square per GPU, colored by what the GPU
// is doing: working, wasted, free, or free but scattered.
export function ClusterGrid({ frame, hoveredJob, onHoverJob }: Props) {
  const jobs = new Map((frame.jobs ?? []).map((j) => [j.id, j]))
  const racks = new Map<string, typeof frame.nodes>()
  for (const n of frame.nodes) racks.set(n.rack, [...(racks.get(n.rack) ?? []), n])
  const hovered = hoveredJob ? jobs.get(hoveredJob) : undefined

  return (
    <div>
      <div className="racks">
        {[...racks].map(([rack, nodes]) => (
          <div className="rack" key={rack}>
            <div className="rack-label">{rackName(rack)}</div>
            {nodes.map((n) => {
              const used = n.gpus.filter(Boolean).length
              const partlyUsed = used > 0 && used < n.gpus.length
              return (
                <div className={`node${n.heldFor ? ' held' : ''}`} key={n.name}>
                  <div className="node-head">
                    <span className="node-name">{machineName(n.name)}</span>
                    <span className="muted tnum">{n.gpus.length - used} free</span>
                  </div>
                  {n.heldFor && <div className="held-tag">Saved for "{n.heldFor}"</div>}
                  <div className="gpus">
                    {n.gpus.map((jobId, i) => {
                      const job = jobId ? jobs.get(jobId) : undefined
                      const cls = !jobId
                        ? n.heldFor ? 'gpu saved' : partlyUsed ? 'gpu fragmented' : 'gpu free'
                        : job?.state === 'running' ? `gpu active${job.speed ? ' slow' : ''}` : 'gpu stranded'
                      const label = jobId
                        ? `${machineName(n.name)}, GPU ${i + 1}: used by "${jobId}" (${job ? statusText(job) : 'unknown'})`
                        : n.heldFor
                          ? `${machineName(n.name)}, GPU ${i + 1}: free, saved for "${n.heldFor}"`
                          : `${machineName(n.name)}, GPU ${i + 1}: free${partlyUsed ? ', but this machine is partly busy' : ''}`
                      return (
                        <div
                          key={i}
                          className={`${cls}${jobId && jobId === hoveredJob ? ' hl' : ''}${hoveredJob && jobId !== hoveredJob ? ' dim' : ''}`}
                          title={label}
                          aria-label={label}
                          onMouseEnter={() => onHoverJob(jobId || null)}
                          onMouseLeave={() => onHoverJob(null)}
                        >
                          {jobId && <span className="gpu-tag">{shortId(jobId)}</span>}
                        </div>
                      )
                    })}
                  </div>
                </div>
              )
            })}
          </div>
        ))}
      </div>
      <p className="hover-line" aria-live="polite">
        {hovered ? <><b>"{hovered.id}"</b>: {statusText(hovered)}, {hovered.progress} of {hovered.duration} steps of work done.</> : ' '}
      </p>
    </div>
  )
}

// "train-a" -> "a", "job-012" -> "12", "infer-03" -> "3": enough to tell neighbors apart.
function shortId(id: string): string {
  const m = id.match(/[-_]([^-_]+)$/)
  return (m ? m[1] : id).replace(/^0+(?=\d)/, '').slice(0, 4)
}
