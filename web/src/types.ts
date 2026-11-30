// The shapes of the JSON the Go simulator sends to the page (see pkg/sim/frame.go).
// Go sends empty lists as null, so list fields can be null.

/** Where a job is in its life. */
export type JobState =
  | 'waiting' // has not arrived yet
  | 'pending' // arrived, no parts placed
  | 'partial' // some parts placed: holding GPUs but doing no work (the default scheduler's "stranded")
  | 'running' // every part placed, making progress
  | 'done' // finished, GPUs released

/** One machine and who holds each of its GPUs. */
export interface NodeView {
  name: string // e.g. "dgx-a1"
  rack: string // e.g. "rack-a"
  gpus: string[] // job ID per GPU, "" if free
  heldFor?: string // job this machine is being saved for (starvation protection); nothing new starts here
}

/** One job, as of the latest step. */
export interface JobView {
  id: string
  queue: string // the team that submitted it
  priority: number
  state: JobState
  pods: number // how many parts the job is split into
  placed: number // how many of those parts have GPUs
  gpus: number // total GPUs across all parts
  arrival: number // step it arrived
  progress: number // whole steps of work done
  duration: number // steps of work needed
  evictions: number // times a part was kicked off
  racks: string[] | null // racks its placed parts are on
  reason?: string // the scheduler's explanation of why it is waiting
  speed?: number // share of full speed when slowed by being split across racks; absent at full speed
}

/** Cluster-wide counts for one step. */
export interface Metrics {
  totalGPUs: number
  allocatedGPUs: number // held by any job
  activeGPUs: number // held by running jobs, so doing useful work
  strandedGPUs: number // held by half-placed jobs, so wasted
  freeGPUs: number
  fragmentedGPUs: number // free, but on machines that are partly busy
  pendingJobs: number
  partialJobs: number
  runningJobs: number
  doneJobs: number
}

/** Something that happened during a step, for the log. */
export interface SimEvent {
  time: number
  kind: 'arrive' | 'bind' | 'evict' | 'start' | 'finish' | 'error'
  job?: string
  task?: string // the part (pod), for bind and evict
  node?: string
  msg?: string
}

/** Everything the page needs to draw one step. */
export interface Frame {
  time: number
  policy: string // which scheduler produced it
  nodes: NodeView[]
  jobs: JobView[] | null
  metrics: Metrics
  events: SimEvent[] | null // what happened during this step
  done: boolean // every job has finished
}

/** Totals for a whole run so far. Wait times cover only jobs that have started. */
export interface Summary {
  policy: string
  ticks: number
  jobs: number
  finished: number
  neverRan: number // jobs not started yet, including ones still to arrive
  evictions: number
  utilization: number // share of GPU time spent on useful work, 0..1
  strandedGPUTicks: number
  meanWait: number
  p50Wait: number
  p95Wait: number
  stuck: boolean // the run deadlocked
}

/** A built-in story, as listed by the simulator. */
export interface ScenarioInfo {
  name: string
  title: string
  description: string
  jobs: unknown[] | null
}

/** A scheduler the simulator offers. */
export interface PolicyInfo {
  name: string
  title: string
  available: boolean // false if this build of the simulator does not include it
}

/** One point on a "GPUs working over time" chart. Built by the page, not the simulator. */
export interface HistoryPoint {
  t: number
  active: number
  stranded: number
  total: number
}
