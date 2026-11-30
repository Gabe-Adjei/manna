// Loads the Go simulator, compiled to WebAssembly, and wraps its JSON functions in
// typed TypeScript classes.
import type { Frame, PolicyInfo, ScenarioInfo, Summary } from './types'

// The global object registered by cmd/wasm. Every call returns a JSON string.
interface GpuSimApi {
  scenarios(): string
  policies(): string
  create(scenario: string, policy: string, seed: number, mixedJobs: number, rackPenalty?: number): string
  step(id: number): string
  summary(id: number): string
  dispose(id: number): void
}

// GoRuntime is Go's WebAssembly helper from wasm_exec.js, which starts the Go program.
interface GoRuntime {
  importObject: WebAssembly.Imports
  run(instance: WebAssembly.Instance): Promise<void>
}

declare global {
  interface Window {
    gpusim?: GpuSimApi
    Go: new () => GoRuntime
  }
}

// parse decodes a JSON reply from Go, turning an {"error": ...} reply into an exception.
function parse<T>(json: string): T {
  const v = JSON.parse(json)
  if (v && typeof v === 'object' && !Array.isArray(v) && 'error' in v && Object.keys(v).length === 1) {
    throw new Error(v.error)
  }
  return v as T
}

/** One simulation run: a scenario replayed through one policy. */
export class Run {
  private disposed = false
  constructor(private api: GpuSimApi, readonly id: number) {}
  step(): Frame {
    return parse<Frame>(this.api.step(this.id))
  }
  summary(): Summary {
    return parse<Summary>(this.api.summary(this.id))
  }
  dispose() {
    if (!this.disposed) this.api.dispose(this.id)
    this.disposed = true
  }
}

/** The simulator: lists stories and schedulers, and starts runs. */
export class Sim {
  constructor(private api: GpuSimApi) {}
  scenarios(): ScenarioInfo[] {
    return parse<ScenarioInfo[]>(this.api.scenarios())
  }
  policies(): PolicyInfo[] {
    return parse<PolicyInfo[]>(this.api.policies())
  }
  /** Starts a run. rackPenalty is how much slower a job split across racks runs (0 = no slowdown). */
  create(scenario: string, policy: string, seed: number, mixedJobs: number, rackPenalty = 0): Run {
    return new Run(this.api, parse<{ id: number }>(this.api.create(scenario, policy, seed, mixedJobs, rackPenalty)).id)
  }
}

let loading: Promise<Sim> | null = null

/** Loads the Go scheduler compiled to WebAssembly. Safe to call more than once. */
export function loadSim(): Promise<Sim> {
  loading ??= (async () => {
    const go = new window.Go()
    const url = `${import.meta.env.BASE_URL}gpusim.wasm`
    let instance: WebAssembly.Instance
    try {
      instance = (await WebAssembly.instantiateStreaming(fetch(url), go.importObject)).instance
    } catch {
      // Some static hosts serve .wasm without the application/wasm type.
      const bytes = await (await fetch(url)).arrayBuffer()
      instance = (await WebAssembly.instantiate(bytes, go.importObject)).instance
    }
    void go.run(instance) // resolves only when the Go program exits, which it never does
    if (!window.gpusim) throw new Error('gpusim did not register')
    return new Sim(window.gpusim)
  })()
  return loading
}
