// The dashboard page. It runs the Go simulator (compiled to WebAssembly) once per
// scheduler on the same story and steps them together so they can be compared.
import { useCallback, useEffect, useRef, useState } from 'react'
import { loadSim, type Run, type Sim } from './engine'
import type { Frame, HistoryPoint, ScenarioInfo, SimEvent, Summary } from './types'
import { ClusterGrid, GridLegend } from './components/ClusterGrid'
import { UtilChart } from './components/UtilChart'
import { JobTable } from './components/JobTable'
import { EventLog } from './components/EventLog'
import { Intro } from './components/Intro'
import { Scoreboard } from './components/Scoreboard'
import { isStuck, narrate, POLICY_LABEL, SPEEDS, STORIES } from './explain'

// Keep only the newest log entries, so long runs do not slow the page down.
const MAX_EVENTS = 300
// Left to right: the baseline, then ours. Lanes for policies the build lacks are dropped.
const LANE_POLICIES = ['kube-default', 'manna']

// Deep links: ?scenario=stranding&t=20 opens a scenario fast-forwarded to step 20.
const params = new URLSearchParams(window.location.search)
// num reads a whole-number URL parameter, or returns d if it is missing or invalid.
const num = (k: string, d: number) => Math.max(0, Math.floor(Number(params.get(k)) || d))

/** One scheduler running the current story. */
interface Lane {
  policy: string
  frame: Frame
  summary: Summary
  history: HistoryPoint[]
  events: SimEvent[]
}

// laneFinished: a lane stops stepping once its run is done or deadlocked.
const laneFinished = (l: Lane) => l.frame.done || isStuck(l.frame)

// How the two schedulers are arranged: in columns, or one above the other.
type Layout = 'side' | 'stacked'
// Where the page remembers this viewer's layout choice.
const LAYOUT_KEY = 'manna.layout'
// readLayout returns the layout this viewer last chose. Storage can be blocked, so it
// falls back to side by side.
function readLayout(): Layout {
  try { return localStorage.getItem(LAYOUT_KEY) === 'stacked' ? 'stacked' : 'side' } catch { return 'side' }
}

// advance runs one step of a simulation and returns the lane with the new frame,
// summary, chart point and log entries added.
function advance(run: Run, prev: Lane | null, policy: string): Lane {
  const f = run.step()
  return {
    policy,
    frame: f,
    summary: run.summary(),
    history: [...(prev?.history ?? []), { t: f.time, active: f.metrics.activeGPUs, stranded: f.metrics.strandedGPUs, total: f.metrics.totalGPUs }],
    events: f.events?.length ? [...(prev?.events ?? []), ...f.events].slice(-MAX_EVENTS) : prev?.events ?? [],
  }
}

// App is the whole page: pick a story, play it through both schedulers in lockstep,
// and compare them in the scoreboard, grids, charts, jobs table and log.
export default function App() {
  const [sim, setSim] = useState<Sim | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [scenarios, setScenarios] = useState<ScenarioInfo[]>([])
  const [lanePolicies, setLanePolicies] = useState<string[]>([])

  const [scenario, setScenario] = useState(params.get('scenario') ?? 'deadlock')
  const [seed, setSeed] = useState(num('seed', 1) || 1)
  const [mixedJobs, setMixedJobs] = useState(num('jobs', 60) || 60)
  const fastForward = useRef(num('t', 0))

  // Runs and lanes live in refs so a step never runs twice (React may call state
  // updaters twice in development); the state copy is only for rendering.
  const runsRef = useRef<Run[]>([])
  const lanesRef = useRef<Lane[]>([])
  const [lanes, setLanes] = useState<Lane[]>([])
  const [playing, setPlaying] = useState(false)
  const [speed, setSpeed] = useState(4)
  // How much slower a job runs when its parts are split across racks (0 = no slowdown).
  const [rackPenalty, setRackPenalty] = useState(0)
  const [hoveredJob, setHoveredJob] = useState<string | null>(null)
  const [detailLane, setDetailLane] = useState(LANE_POLICIES[LANE_POLICIES.length - 1])
  const [runError, setRunError] = useState<string | null>(null)
  const [layout, setLayoutState] = useState<Layout>(readLayout)
  const setLayout = (l: Layout) => {
    setLayoutState(l)
    try { localStorage.setItem(LAYOUT_KEY, l) } catch { /* storage unavailable */ }
  }

  useEffect(() => {
    loadSim()
      .then((s) => {
        setSim(s)
        setScenarios(s.scenarios())
        const available = new Set(s.policies().filter((p) => p.available).map((p) => p.name))
        setLanePolicies(LANE_POLICIES.filter((p) => available.has(p)))
      })
      .catch((e: unknown) => setLoadError(String(e)))
  }, [])

  /** Advances every scheduler that is not finished by one step, in lockstep. */
  const step = useCallback(() => {
    if (!runsRef.current.length) return
    const next = lanesRef.current.map((l, i) => (laneFinished(l) ? l : advance(runsRef.current[i], l, l.policy)))
    lanesRef.current = next
    setLanes(next)
    if (next.every(laneFinished)) setPlaying(false)
  }, [])

  const reset = useCallback(() => {
    if (!sim || !lanePolicies.length) return
    runsRef.current.forEach((r) => r.dispose())
    runsRef.current = []
    lanesRef.current = []
    setPlaying(false)
    setLanes([])
    try {
      runsRef.current = lanePolicies.map((p) => sim.create(scenario, p, seed, mixedJobs, rackPenalty))
      // Step 0: arrivals and the first scheduling decision.
      lanesRef.current = runsRef.current.map((r, i) => advance(r, null, lanePolicies[i]))
      for (let i = 0; i < fastForward.current && !lanesRef.current.every(laneFinished); i++) {
        lanesRef.current = lanesRef.current.map((l, j) => (laneFinished(l) ? l : advance(runsRef.current[j], l, l.policy)))
      }
      setLanes(lanesRef.current)
      setRunError(null)
    } catch (e) {
      setRunError(String(e))
    }
  }, [sim, lanePolicies, scenario, seed, mixedJobs, rackPenalty])

  useEffect(reset, [reset])
  useEffect(() => () => runsRef.current.forEach((r) => r.dispose()), [])

  useEffect(() => {
    if (!playing) return
    const id = window.setInterval(step, 1000 / speed)
    return () => window.clearInterval(id)
  }, [playing, speed, step])

  const finished = lanes.length > 0 && lanes.every(laneFinished)
  const restart = useCallback(() => { fastForward.current = 0; reset() }, [reset])

  // Keyboard: Space plays or pauses, the right arrow steps, R restarts.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement
      if (e.metaKey || e.ctrlKey || e.altKey || el.closest('input, select, textarea, button, summary')) return
      if (e.key === ' ') { e.preventDefault(); if (!finished) setPlaying((p) => !p) }
      else if (e.key === 'ArrowRight' && !playing && !finished) step()
      else if (e.key === 'r' || e.key === 'R') restart()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [finished, playing, step, restart])

  const pick = (name: string) => { fastForward.current = 0; setScenario(name) }
  const story = STORIES[scenario]
  const current = scenarios.find((s) => s.name === scenario)
  const now = lanes.length ? Math.max(...lanes.map((l) => l.frame.time)) : 0
  // Charts share one time axis so the two lines up step for step.
  const until = lanes.length ? Math.max(...lanes.map((l) => l.history[l.history.length - 1].t + 1)) : 0
  const detail = lanes.find((l) => l.policy === detailLane) ?? lanes[lanes.length - 1]
  const label = (p: string) => POLICY_LABEL[p] ?? p

  if (loadError) {
    return <main className="page"><p className="error">Could not load the scheduler: {loadError}</p></main>
  }

  return (
    <main className="page">
      <header className="masthead">
        <h1>Manna</h1>
        <p className="tagline">
          A GPU scheduler for Kubernetes where no team gets too much, no team goes without, and
          no GPU is hoarded.
        </p>
        <p className="lede">
          When many AI jobs share a cluster of GPUs, something has to decide which job gets which
          GPU. That is the scheduler. Watch Kubernetes' default scheduler and Manna run the same
          jobs side by side, live in your browser.
        </p>
      </header>

      <Intro />

      <section aria-labelledby="pick-h">
        <h2 className="step-h" id="pick-h"><span className="step-n">1</span>Pick a story</h2>
        <div className="stories" role="radiogroup" aria-labelledby="pick-h">
          {scenarios.map((s) => (
            <button
              key={s.name}
              role="radio"
              aria-checked={s.name === scenario}
              className={`story${s.name === scenario ? ' on' : ''}`}
              onClick={() => pick(s.name)}
              disabled={!sim}
            >
              <span className="story-title">{STORIES[s.name]?.title ?? s.title}</span>
              <span className="story-blurb">{STORIES[s.name]?.blurb ?? s.description}</span>
            </button>
          ))}
        </div>
      </section>

      <section aria-labelledby="watch-h">
        <h2 className="step-h" id="watch-h"><span className="step-n">2</span>Press Play and compare</h2>
        <div className="controls" aria-label="Playback controls">
          <div className="buttons">
            <button className="primary big" onClick={() => setPlaying((p) => !p)} disabled={!lanes.length || finished}>
              {playing ? '❚❚ Pause' : '▶ Play'}
            </button>
            <button onClick={step} disabled={!lanes.length || finished || playing} title="Move forward one step (→ key)">
              +1 step
            </button>
            <button onClick={restart} disabled={!sim} title="Start this story over (R key)">↺ Restart</button>
          </div>
          <div className="clock" aria-live="off">
            <span className="clock-label">Step</span>
            <span className="clock-value tnum">{now}</span>
          </div>
          <div className="seg" role="radiogroup" aria-label="Speed">
            {SPEEDS.map((s) => (
              <button key={s.value} role="radio" aria-checked={speed === s.value}
                className={speed === s.value ? 'on' : undefined} onClick={() => setSpeed(s.value)}>
                {s.label}
              </button>
            ))}
          </div>
          <div className="seg" role="radiogroup" aria-label="Cross-rack slowdown"
            title="When on, a job whose parts are split across racks runs at 80% speed, because its parts talk over slower links">
            <span className="seg-label">Split-rack slowdown</span>
            {([[0, 'Off'], [0.2, '20%']] as const).map(([v, text]) => (
              <button key={v} role="radio" aria-checked={rackPenalty === v}
                className={rackPenalty === v ? 'on' : undefined} onClick={() => setRackPenalty(v)}>
                {text}
              </button>
            ))}
          </div>
          {scenario === 'mixed' && (
            <div className="mixed-opts">
              <label>
                <span>Random seed</span>
                <input type="number" min={1} value={seed} onChange={(e) => setSeed(Math.max(1, Number(e.target.value) || 1))} />
              </label>
              <label>
                <span>Number of jobs</span>
                <input type="number" min={5} max={300} value={mixedJobs}
                  onChange={(e) => setMixedJobs(Math.min(300, Math.max(5, Number(e.target.value) || 60)))} />
              </label>
            </div>
          )}
        </div>
        <p className="kbd-hint muted small">
          Both schedulers get exactly the same jobs at the same times. Keyboard: Space to play or
          pause, → for one step, R to restart.
        </p>

        {runError && <p className="error">{runError}</p>}
        {!sim && !loadError && <p className="muted">Loading the scheduler…</p>}

        {story ? (
          <div className="watch">
            <b>What to watch for</b>
            <dl className="watch-list">
              <dt>{label('kube-default')}</dt><dd>{story.watch}</dd>
              {lanePolicies.includes('manna') && <><dt>{label('manna')}</dt><dd>{story.watchOurs}</dd></>}
            </dl>
          </div>
        ) : current && <p className="watch"><b>What to watch for:</b> {current.description}</p>}
      </section>

      {lanes.length > 0 && (
        <>
          <Scoreboard lanes={lanes} />

          <section className="card" aria-label="The two clusters">
            <div className="card-head">
              <h2>The cluster: {lanes[0].frame.metrics.totalGPUs} GPUs, run two ways</h2>
              {lanes.length > 1 && (
                <div className="seg" role="radiogroup" aria-label="Layout">
                  {([['side', 'Side by side'], ['stacked', 'Stacked']] as const).map(([v, text]) => (
                    <button key={v} role="radio" aria-checked={layout === v}
                      className={layout === v ? 'on' : undefined} onClick={() => setLayout(v)}>
                      {text}
                    </button>
                  ))}
                </div>
              )}
            </div>
            <GridLegend />
            <div className={`lanes n${lanes.length} ${layout}`}>
              {lanes.map((l) => {
                const n = narrate(l.frame)
                return (
                  <div className={`lane ${l.policy}`} key={l.policy}>
                    <h3 className="lane-title">{label(l.policy)}</h3>
                    <div className={`narrator compact ${n.tone}`} role="status" aria-live="polite">
                      <p className="narrator-head">{n.headline}</p>
                      {n.details.map((d) => <p key={d}>{d}</p>)}
                    </div>
                    <div className="lane-body">
                      <ClusterGrid frame={l.frame} hoveredJob={hoveredJob} onHoverJob={setHoveredJob} />
                      <div className="lane-chart">
                        <h4 className="lane-sub">GPUs working over time</h4>
                        <UtilChart history={l.history} until={until} showLegend={false} />
                      </div>
                    </div>
                  </div>
                )
              })}
            </div>
            <div className="legend lane-chart-legend">
              <span><i className="swatch active" aria-hidden />Working</span>
              <span><i className="swatch stranded" aria-hidden />Wasted</span>
              <span className="muted">In the charts, more blue is better. Across the bottom: steps.</span>
            </div>
          </section>

          {detail && (
            <section className="card">
              <div className="card-head">
                <h2>Jobs</h2>
                <LanePicker lanes={lanes} value={detail.policy} onChange={setDetailLane} label={label} />
              </div>
              <JobTable jobs={detail.frame.jobs ?? []} hoveredJob={hoveredJob} onHoverJob={setHoveredJob} />
            </section>
          )}
          {detail && (
            <details className="card log">
              <summary><h2>Step-by-step log</h2></summary>
              <LanePicker lanes={lanes} value={detail.policy} onChange={setDetailLane} label={label} />
              <EventLog events={detail.events} />
            </details>
          )}
        </>
      )}

      <footer className="foot">
        <h2>Words used on this page</h2>
        <dl className="glossary">
          <dt>GPU</dt><dd>The chip that runs AI work. This cluster has 32, in 4 machines of 8.</dd>
          <dt>Job</dt><dd>One piece of AI work, like training a model. It needs some GPUs for some number of steps.</dd>
          <dt>Part</dt><dd>Big jobs are split into parts that each run on one machine. Kubernetes calls these pods.</dd>
          <dt>Step</dt><dd>One tick of the simulation's clock. Each step, jobs arrive, the scheduler places parts, and running jobs do one step of work.</dd>
          <dt>Wasted</dt><dd>GPUs held by a job that cannot run yet because some of its parts have no GPUs. Also called stranded.</dd>
          <dt>Scattered</dt><dd>Free GPUs spread over busy machines, so a part that needs a whole machine cannot use them. Also called fragmented.</dd>
        </dl>
      </footer>
    </main>
  )
}

/** Switches the Jobs table and the log between schedulers. */
function LanePicker({ lanes, value, onChange, label }: {
  lanes: Lane[]
  value: string
  onChange: (p: string) => void
  label: (p: string) => string
}) {
  if (lanes.length < 2) return null
  return (
    <div className="seg" role="radiogroup" aria-label="Show details for">
      {lanes.map((l) => (
        <button key={l.policy} role="radio" aria-checked={value === l.policy}
          className={value === l.policy ? 'on' : undefined} onClick={() => onChange(l.policy)}>
          {label(l.policy)}
        </button>
      ))}
    </div>
  )
}
