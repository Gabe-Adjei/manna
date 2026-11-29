// Plain-language copy for the dashboard. Everything a first-time visitor reads
// that is not raw data lives here, so the wording stays consistent.
import type { Frame, JobView, SimEvent } from './types'

export interface StoryCopy {
  title: string
  blurb: string
  watch: string
}

/** Friendly copy per scenario, keyed by the scenario name from pkg/sim. */
export const STORIES: Record<string, StoryCopy> = {
  deadlock: {
    title: 'Two jobs block each other',
    blurb: 'Two big jobs each grab half the GPUs. Neither can start, so both wait forever.',
    watch:
      'Press Play. Within a few steps every GPU turns orange: both jobs have reserved GPUs, ' +
      'but neither has all the parts it needs. Nothing ever moves again.',
  },
  stranding: {
    title: 'A half-placed job wastes GPUs',
    blurb: 'A big job reserves 24 GPUs it cannot use yet, and blocks a smaller job that would have fit.',
    watch:
      'Watch the orange squares from step 1 until about step 30. Those 24 GPUs do nothing, ' +
      'while the small "sweep" job waits even though it would have fit.',
  },
  fragmentation: {
    title: 'Small jobs scatter, big job cannot fit',
    blurb: 'Twelve tiny jobs spread over every machine, so a big job finds no machine with room.',
    watch:
      'At step 5 the "train" job arrives. Plenty of squares are free, but they are scattered ' +
      'and no machine has 8 free. It waits until the tiny jobs finish around step 60.',
  },
  mixed: {
    title: 'A realistic busy day',
    blurb: 'Dozens of jobs of all sizes arrive at random times from two teams.',
    watch:
      'Turn the speed up and watch the chart. Every orange bump is GPUs wasted by jobs ' +
      'that only got some of their parts placed.',
  },
}

export const POLICY_LABEL: Record<string, string> = {
  'kube-default': 'Kubernetes default',
  'gpu-scheduler': 'Our GPU scheduler',
}

export const SPEEDS = [
  { value: 1, label: 'Slow' },
  { value: 4, label: 'Normal' },
  { value: 10, label: 'Fast' },
  { value: 30, label: 'Very fast' },
]

const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`

function list(ids: string[]): string {
  const q = ids.map((id) => `"${id}"`)
  if (q.length <= 2) return q.join(' and ')
  if (q.length <= 4) return `${q.slice(0, -1).join(', ')} and ${q[q.length - 1]}`
  return `${q.slice(0, 3).join(', ')} and ${q.length - 3} more`
}

export const perPart = (j: JobView) => Math.round(j.gpus / j.pods)

/** "3 parts × 8 GPUs" or "1 GPU". */
export function needs(j: JobView): string {
  return j.pods > 1 ? `${j.pods} parts × ${perPart(j)} GPUs` : plural(j.gpus, 'GPU')
}

/** "dgx-a1" -> "Machine A1". */
export const machineName = (node: string) => `Machine ${node.replace(/^dgx-/, '').toUpperCase()}`
/** "rack-a" -> "Rack A". */
export const rackName = (rack: string) => `Rack ${rack.replace(/^rack-/, '').toUpperCase()}`

export function statusText(j: JobView): string {
  switch (j.state) {
    case 'waiting': return `Arrives at step ${j.arrival}`
    case 'pending': return 'Waiting for GPUs'
    case 'partial': return `Stuck: ${j.placed} of ${j.pods} parts placed`
    case 'running': return 'Running'
    case 'done': return 'Finished'
  }
}

/** Turns the scheduler's kube-style reason into a sentence anyone can read. */
export function whyText(j: JobView): string {
  if (j.state === 'partial') {
    const left = j.pods - j.placed
    return `Its ${plural(j.placed, 'placed part')} ${j.placed === 1 ? 'holds' : 'hold'} GPUs but ${j.placed === 1 ? 'does' : 'do'} no work ` +
      `until the ${left === 1 ? 'last part finds' : `remaining ${left} parts find`} room.`
  }
  if (j.state !== 'pending' || !j.reason) return ''
  const r = j.reason
  const out: string[] = []
  if (r.includes('nvidia.com/gpu')) {
    out.push(j.pods > 1 || perPart(j) > 1
      ? `No machine has ${perPart(j)} free GPUs for a part.`
      : 'Every GPU is taken.')
  } else if (r.includes('Insufficient cpu') || r.includes('Insufficient memory')) {
    out.push('No machine has enough CPU or memory left.')
  } else if (r.includes('unschedulable')) {
    out.push('The machines with room are switched off for new work.')
  } else {
    out.push(r)
  }
  if (r.includes('Preempting')) out.push('Kicking out lower-priority work to make room.')
  return out.join(' ')
}

export type Tone = 'start' | 'good' | 'bad' | 'stuck' | 'done' | 'neutral'

export interface Narration {
  tone: Tone
  headline: string
  details: string[]
}

/**
 * The run can never progress again: nothing is running (so nothing will free GPUs),
 * no more jobs are coming, and the scheduler placed nothing this step.
 */
export function isStuck(frame: Frame): boolean {
  const jobs = frame.jobs ?? []
  if (frame.done || frame.time === 0) return false
  if (jobs.some((j) => j.state === 'running' || j.state === 'waiting')) return false
  if (!jobs.some((j) => j.state === 'pending' || j.state === 'partial')) return false
  return !(frame.events ?? []).some((e) => e.kind === 'bind' || e.kind === 'evict' || e.kind === 'start')
}

/** One headline and a few sentences describing the cluster right now. */
export function narrate(frame: Frame): Narration {
  const jobs = frame.jobs ?? []
  const m = frame.metrics
  const by = (s: JobView['state']) => jobs.filter((j) => j.state === s)
  const partial = by('partial')
  const running = by('running')
  const pending = by('pending')
  const finished = by('done')

  if (frame.done) {
    return {
      tone: 'done',
      headline: `All ${jobs.length} jobs finished after ${frame.time} steps.`,
      details: ['Press Restart to watch it again, or pick another story above.'],
    }
  }

  if (isStuck(frame)) {
    const holders = partial.length ? partial : pending
    return {
      tone: 'stuck',
      headline: 'Stuck forever. Nothing can ever run again.',
      details: [
        partial.length
          ? `${list(holders.map((j) => j.id))} each hold some GPUs and wait for the rest, which the other job is holding.`
          : `${list(holders.map((j) => j.id))} cannot fit anywhere, and nothing running will ever free space.`,
        `${plural(m.strandedGPUs, 'GPU')} are reserved but idle, and ${finished.length} of ${jobs.length} jobs finished. The playback has stopped.`,
        'A smarter scheduler would only place a job once all of its parts fit at the same time.',
      ],
    }
  }

  const details: string[] = []
  let tone: Tone = 'neutral'
  let headline: string
  // A pending job that would fit by count but not by shape is the fragmentation story.
  const squeezed = pending.find((j) => perPart(j) > 1 && m.freeGPUs >= j.gpus)

  if (m.strandedGPUs > 0) {
    tone = 'bad'
    headline = `${plural(m.strandedGPUs, 'GPU is', 'GPUs are')} wasted right now.`
    details.push(
      `${list(partial.map((j) => j.id))} ${partial.length === 1 ? 'has' : 'have'} only some parts placed. ` +
        'A job cannot run until every part has GPUs, so the placed parts sit idle.',
    )
  } else if (squeezed) {
    tone = 'bad'
    headline = `"${squeezed.id}" cannot fit, even though ${m.freeGPUs} GPUs are free.`
  } else if (running.length > 0) {
    tone = 'good'
    headline = `${plural(running.length, 'job is', 'jobs are')} running, using ${m.activeGPUs} of ${m.totalGPUs} GPUs.`
  } else if (frame.time === 0 && pending.length === 0) {
    tone = 'start'
    headline = 'Ready. Press Play to start.'
  } else {
    headline = pending.length ? `${plural(pending.length, 'job is', 'jobs are')} waiting for GPUs.` : 'Waiting for jobs to arrive.'
  }

  if (squeezed) {
    details.push(
      `"${squeezed.id}" needs ${squeezed.gpus} GPUs, but the free ones are scattered. Each of its parts needs ` +
        `${perPart(squeezed)} GPUs on one machine, and no machine has that many free.`,
    )
  } else if (pending.length && tone !== 'neutral') {
    details.push(`${list(pending.map((j) => j.id))} ${pending.length === 1 ? 'is' : 'are'} waiting for GPUs to free up.`)
  }

  if (tone === 'bad' && running.length) {
    details.push(`Meanwhile ${plural(running.length, 'job is', 'jobs are')} running on ${m.activeGPUs} GPUs.`)
  }
  if (tone === 'start') details.push('Or press Step to move forward one step at a time.')

  return { tone, headline, details }
}

/** A log line in plain words, or null for events too noisy to show by default. */
export function eventText(e: SimEvent, detailed: boolean): string | null {
  const who = e.job ? `"${e.job}"` : ''
  switch (e.kind) {
    case 'arrive': return `${who} arrived${e.msg ? ` (${e.msg.replace(/pod\(s\)/, 'part(s)')})` : ''}.`
    case 'bind': return detailed ? `A part of ${who} was placed on ${e.node ? machineName(e.node) : 'a machine'}.` : null
    case 'evict': return `A part of ${e.job ? who : e.task ?? 'a job'} was kicked off ${e.node ? machineName(e.node) : 'its machine'}.`
    case 'start': return `${who} has all its parts and started running${e.msg ? ` (${e.msg.replace('tick', 'step')})` : ''}.`
    case 'finish': return `${who} finished and freed its GPUs.`
    case 'error': return `Error: ${e.msg ?? 'unknown'}`
  }
}
