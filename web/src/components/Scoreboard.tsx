// The scoreboard: key numbers for each scheduler side by side, better value marked.
import type { Frame, Summary } from '../types'
import { isStuck, POLICY_LABEL } from '../explain'

// LaneScore is what the scoreboard needs from one scheduler: its latest frame and summary.
export interface LaneScore {
  policy: string
  frame: Frame
  summary: Summary | null
}

// Row is one line of the scoreboard: how to read the number from a lane, how to
// show it, and whether higher or lower is better.
interface Row {
  label: string
  help: string
  /** The number used to pick a winner, or null when there is nothing to compare yet. */
  value: (l: LaneScore) => number | null
  show: (l: LaneScore) => string
  better: 'higher' | 'lower'
}

// total is how many jobs are in the story.
const total = (l: LaneScore) => (l.frame.jobs ?? []).length
// splitNow counts running multi-machine jobs with parts in more than one rack.
const splitNow = (l: LaneScore) =>
  (l.frame.jobs ?? []).filter((j) => j.state === 'running' && j.pods > 1 && (j.racks?.length ?? 0) > 1).length
// Summary.neverRan counts jobs not yet started, including ones still to arrive.
const started = (l: LaneScore) => !!l.summary && l.summary.jobs - l.summary.neverRan > 0

// The numbers compared, top to bottom.
const ROWS: Row[] = [
  {
    label: 'GPUs working now',
    help: 'GPUs running a job that is making progress',
    value: (l) => l.frame.metrics.activeGPUs,
    show: (l) => `${l.frame.metrics.activeGPUs} of ${l.frame.metrics.totalGPUs}`,
    better: 'higher',
  },
  {
    label: 'GPUs wasted now',
    help: 'GPUs reserved by a job that cannot run yet',
    value: (l) => l.frame.metrics.strandedGPUs,
    show: (l) => String(l.frame.metrics.strandedGPUs),
    better: 'lower',
  },
  {
    label: 'Jobs split across racks now',
    help: 'running multi-machine jobs whose parts are in more than one rack (slower when the slowdown is on)',
    value: (l) => splitNow(l),
    show: (l) => String(splitNow(l)),
    better: 'lower',
  },
  {
    label: 'Jobs finished',
    help: 'out of all jobs in this story',
    value: (l) => l.frame.metrics.doneJobs,
    show: (l) => `${l.frame.metrics.doneJobs} of ${total(l)}`,
    better: 'higher',
  },
  {
    label: 'Average GPU use so far',
    help: 'share of all GPU time spent doing useful work',
    value: (l) => (l.summary ? Math.round(l.summary.utilization * 100) : null),
    show: (l) => (l.summary ? `${Math.round(l.summary.utilization * 100)}%` : '—'),
    better: 'higher',
  },
  {
    label: 'Average wait to start',
    help: 'steps from arriving to having all parts placed, for jobs that have started',
    value: (l) => (started(l) ? Math.round(l.summary!.meanWait * 10) / 10 : null),
    show: (l) => (started(l) ? `${l.summary!.meanWait.toFixed(1)} steps` : 'none started'),
    better: 'lower',
  },
  {
    label: 'Everything finished at',
    help: 'the step the last job finished',
    value: (l) => (l.frame.done ? l.frame.time : isStuck(l.frame) ? Infinity : null),
    show: (l) => (l.frame.done ? `step ${l.frame.time}` : isStuck(l.frame) ? 'never (stuck)' : 'still running'),
    better: 'lower',
  },
]

/** One row per number, one column per scheduler. The better value gets a check mark. */
export function Scoreboard({ lanes }: { lanes: LaneScore[] }) {
  return (
    <section className="card scoreboard" aria-label="Scoreboard">
      <h2>Scoreboard</h2>
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th />
              {lanes.map((l) => (
                <th key={l.policy} className={`num lane-head ${l.policy}`}>{POLICY_LABEL[l.policy] ?? l.policy}</th>
              ))}
            </tr>
          </thead>
          <tbody>
            {ROWS.map((r) => {
              const vals = lanes.map(r.value)
              const known = vals.filter((v): v is number => v !== null)
              const best = known.length === lanes.length && new Set(known).size > 1
                ? (r.better === 'higher' ? Math.max(...known) : Math.min(...known))
                : null
              return (
                <tr key={r.label}>
                  <th scope="row">
                    {r.label}
                    <span className="muted small block">{r.help}</span>
                  </th>
                  {lanes.map((l, i) => (
                    <td key={l.policy} className={`num tnum${best !== null && vals[i] === best ? ' win' : ''}`}>
                      {best !== null && vals[i] === best && <span className="check" aria-label="better">✓ </span>}
                      {r.show(l)}
                    </td>
                  ))}
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </section>
  )
}
