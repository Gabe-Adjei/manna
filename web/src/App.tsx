import { useCallback, useEffect, useRef, useState } from 'react'
import { loadSim, type Run, type Sim } from './engine'
import type { Frame, HistoryPoint, PolicyInfo, ScenarioInfo, SimEvent, Summary } from './types'
import { ClusterGrid } from './components/ClusterGrid'
import { UtilChart } from './components/UtilChart'
import { JobTable } from './components/JobTable'
import { EventLog } from './components/EventLog'
import { StatTiles } from './components/StatTiles'
import { Intro } from './components/Intro'
import { isStuck, narrate, POLICY_LABEL, SPEEDS, STORIES } from './explain'

const MAX_EVENTS = 300

// Deep links: ?scenario=stranding&t=20 opens a scenario fast-forwarded to step 20.
const params = new URLSearchParams(window.location.search)
const num = (k: string, d: number) => Math.max(0, Math.floor(Number(params.get(k)) || d))

export default function App() {
  const [sim, setSim] = useState<Sim | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [scenarios, setScenarios] = useState<ScenarioInfo[]>([])
  const [policies, setPolicies] = useState<PolicyInfo[]>([])

  const [scenario, setScenario] = useState(params.get('scenario') ?? 'deadlock')
  const [policy, setPolicy] = useState('kube-default')
  const [seed, setSeed] = useState(num('seed', 1) || 1)
  const [mixedJobs, setMixedJobs] = useState(num('jobs', 60) || 60)
  const fastForward = useRef(num('t', 0))

  const runRef = useRef<Run | null>(null)
  const [frame, setFrame] = useState<Frame | null>(null)
  const [summary, setSummary] = useState<Summary | null>(null)
  const [history, setHistory] = useState<HistoryPoint[]>([])
  const [events, setEvents] = useState<SimEvent[]>([])
  const [playing, setPlaying] = useState(false)
  const [speed, setSpeed] = useState(4)
  const [hoveredJob, setHoveredJob] = useState<string | null>(null)
  const [runError, setRunError] = useState<string | null>(null)

  useEffect(() => {
    loadSim()
      .then((s) => {
        setSim(s)
        setScenarios(s.scenarios())
        setPolicies(s.policies())
      })
      .catch((e: unknown) => setLoadError(String(e)))
  }, [])

  const step = useCallback((): Frame | null => {
    const run = runRef.current
    if (!run) return null
    const f = run.step()
    setFrame(f)
    setSummary(run.summary())
    setHistory((h) => [...h, { t: f.time, active: f.metrics.activeGPUs, stranded: f.metrics.strandedGPUs, total: f.metrics.totalGPUs }])
    if (f.events?.length) setEvents((ev) => [...ev, ...f.events!].slice(-MAX_EVENTS))
    if (f.done || isStuck(f)) setPlaying(false)
    return f
  }, [])

  const reset = useCallback(() => {
    if (!sim) return
    runRef.current?.dispose()
    runRef.current = null
    setPlaying(false)
    setHistory([])
    setEvents([])
    setFrame(null)
    setSummary(null)
    try {
      runRef.current = sim.create(scenario, policy, seed, mixedJobs)
      setRunError(null)
      let f = step() // step 0: arrivals and the first scheduling decision
      for (let i = 0; i < fastForward.current && f && !f.done && !isStuck(f); i++) f = step()
    } catch (e) {
      setRunError(String(e))
    }
  }, [sim, scenario, policy, seed, mixedJobs, step])

  useEffect(reset, [reset])
  useEffect(() => () => runRef.current?.dispose(), [])

  useEffect(() => {
    if (!playing) return
    const id = window.setInterval(step, 1000 / speed)
    return () => window.clearInterval(id)
  }, [playing, speed, step])

  const finished = !!frame && (frame.done || isStuck(frame))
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
  const narration = frame ? narrate(frame) : null

  if (loadError) {
    return <main className="page"><p className="error">Could not load the scheduler: {loadError}</p></main>
  }

  return (
    <main className="page">
      <header className="masthead">
        <h1>GPU Scheduler Lab</h1>
        <p className="lede">
          When many AI jobs share a cluster of GPUs, something has to decide which job gets which
          GPU. That is the scheduler. Watch how Kubernetes' default scheduler wastes GPUs, then
          switch to our scheduler and see the difference, live in your browser.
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
        <h2 className="step-h" id="watch-h"><span className="step-n">2</span>Press Play and watch</h2>
        <div className="controls" aria-label="Playback controls">
          <div className="buttons">
            <button className="primary big" onClick={() => setPlaying((p) => !p)} disabled={!frame || finished}>
              {playing ? '❚❚ Pause' : '▶ Play'}
            </button>
            <button onClick={() => step()} disabled={!frame || finished || playing} title="Move forward one step (→ key)">
              +1 step
            </button>
            <button onClick={restart} disabled={!sim} title="Start this story over (R key)">↺ Restart</button>
          </div>
          <div className="clock" aria-live="off">
            <span className="clock-label">Step</span>
            <span className="clock-value tnum">{frame?.time ?? 0}</span>
          </div>
          <div className="seg" role="radiogroup" aria-label="Speed">
            {SPEEDS.map((s) => (
              <button key={s.value} role="radio" aria-checked={speed === s.value}
                className={speed === s.value ? 'on' : undefined} onClick={() => setSpeed(s.value)}>
                {s.label}
              </button>
            ))}
          </div>
          <div className="seg" role="radiogroup" aria-label="Scheduler">
            {policies.map((p) => (
              <button key={p.name} role="radio" aria-checked={policy === p.name} disabled={!p.available}
                className={policy === p.name ? 'on' : undefined} onClick={() => setPolicy(p.name)}
                title={p.available ? `Schedule with: ${POLICY_LABEL[p.name] ?? p.title}` : 'Coming soon'}>
                {POLICY_LABEL[p.name] ?? p.title}{!p.available && <span className="soon">soon</span>}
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
        <p className="kbd-hint muted small">Keyboard: Space to play or pause, → for one step, R to restart. A step is one tick of the simulation's clock.</p>

        {runError && <p className="error">{runError}</p>}
        {!sim && !loadError && <p className="muted">Loading the scheduler…</p>}

        {narration && (
          <div className={`narrator ${narration.tone}`} role="status" aria-live="polite">
            <div className="narrator-label">What is happening now</div>
            <p className="narrator-head">{narration.headline}</p>
            {narration.details.map((d) => <p key={d}>{d}</p>)}
          </div>
        )}
        {(story || current) && (
          <p className="watch"><b>What to watch for:</b> {(policy === 'gpu-scheduler' ? story?.watchOurs : story?.watch) ?? current?.description}</p>
        )}
      </section>

      {frame && (
        <>
          <StatTiles frame={frame} summary={summary} />
          <div className="two-col">
            <section className="card">
              <h2>The cluster: {frame.metrics.totalGPUs} GPUs</h2>
              <ClusterGrid frame={frame} hoveredJob={hoveredJob} onHoverJob={setHoveredJob} />
            </section>
            <section className="card">
              <h2>GPUs working over time</h2>
              <p className="card-help">More blue is better. Orange is GPUs that are reserved but doing nothing.</p>
              <UtilChart history={history} />
            </section>
          </div>
          <section className="card">
            <h2>Jobs</h2>
            <JobTable jobs={frame.jobs ?? []} hoveredJob={hoveredJob} onHoverJob={setHoveredJob} />
          </section>
          <details className="card log">
            <summary><h2>Step-by-step log</h2></summary>
            <EventLog events={events} />
          </details>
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
