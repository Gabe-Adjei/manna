// Mirrors the JSON produced by pkg/sim. Go nil slices arrive as null.

export type JobState = 'waiting' | 'pending' | 'partial' | 'running' | 'done'

export interface NodeView {
  name: string
  rack: string
  gpus: string[] // job ID per device, "" if free
}

export interface JobView {
  id: string
  queue: string
  priority: number
  state: JobState
  pods: number
  placed: number
  gpus: number
  arrival: number
  progress: number
  duration: number
  evictions: number
  racks: string[] | null
  reason?: string
}

export interface Metrics {
  totalGPUs: number
  allocatedGPUs: number
  activeGPUs: number
  strandedGPUs: number
  freeGPUs: number
  fragmentedGPUs: number
  pendingJobs: number
  partialJobs: number
  runningJobs: number
  doneJobs: number
}

export interface SimEvent {
  time: number
  kind: 'arrive' | 'bind' | 'evict' | 'start' | 'finish' | 'error'
  job?: string
  task?: string
  node?: string
  msg?: string
}

export interface Frame {
  time: number
  policy: string
  nodes: NodeView[]
  jobs: JobView[] | null
  metrics: Metrics
  events: SimEvent[] | null
  done: boolean
}

export interface Summary {
  policy: string
  ticks: number
  jobs: number
  finished: number
  neverRan: number
  evictions: number
  utilization: number
  strandedGPUTicks: number
  meanWait: number
  p50Wait: number
  p95Wait: number
}

export interface ScenarioInfo {
  name: string
  title: string
  description: string
  jobs: unknown[] | null
}

export interface PolicyInfo {
  name: string
  title: string
  available: boolean
}

export interface HistoryPoint {
  t: number
  active: number
  stranded: number
  total: number
}
