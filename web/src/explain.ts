// Plain-language copy for the dashboard. Everything a first-time visitor reads
// that is not raw data lives here, so the wording stays consistent.
import type { Frame, JobView, SimEvent } from './types'

// StoryCopy is the plain-language text for one story.
export interface StoryCopy {
  title: string
  blurb: string
  /** What to look for under the default scheduler. */
  watch: string
  /** What to look for under our scheduler. */
  watchOurs: string
}

/** Friendly copy per scenario, keyed by the scenario name from pkg/sim. */
export const STORIES: Record<string, StoryCopy> = {
  deadlock: {
    title: 'Two jobs block each other',
    blurb: 'Two big jobs arrive with their pods created alternately, each grabs half the GPUs, and neither can start.',
    watch:
      'Press Play. Within a few steps every GPU turns orange: both jobs have reserved GPUs, ' +
      'but neither has all the parts it needs. Nothing ever moves again. (This happens when pods ' +
      'are created one at a time by several creators, as training operators do; with plain ' +
      'Kubernetes Jobs, one job runs and the other strands some GPUs. Checked on a real cluster.)',
    watchOurs:
      'No orange at all. Our scheduler sees that both jobs cannot fit at once, so it runs ' +
      '"train-a" whole, then "train-b" when it finishes. Both are done by step 40.',
  },
  stranding: {
    title: 'A half-placed job wastes GPUs',
    blurb: 'A big job reserves 24 GPUs it cannot use yet, and blocks a smaller job that would have fit.',
    watch:
      'Watch the orange squares from step 1 until about step 30. Those 24 GPUs do nothing, ' +
      'while the small "sweep" job waits even though it would have fit.',
    watchOurs:
      '"pretrain" does not fit yet, so it takes no GPUs at all. The small "sweep" job uses the ' +
      'free space right away instead of waiting, and "pretrain" starts once there is room for all of it.',
  },
  fragmentation: {
    title: 'Small jobs scatter, big job cannot fit',
    blurb: 'Twelve tiny jobs spread over every machine, so a big job finds no machine with room.',
    watch:
      'At step 5 the "train" job arrives. Plenty of squares are free, but they are scattered ' +
      'and no machine has 8 free. It waits until the tiny jobs finish around step 60.',
    watchOurs:
      'Our scheduler packs the tiny jobs onto as few machines as it can, filling one machine ' +
      'before starting the next. Two machines stay completely empty, so "train" starts the ' +
      'moment it arrives at step 5.',
  },
  urgent: {
    title: 'An urgent job arrives',
    blurb: 'Low-priority batch jobs fill the cluster. A short, high-priority job arrives and needs room now.',
    watch:
      'At step 10 the urgent job arrives. The default scheduler stops single parts of batch jobs to make ' +
      'room: it starts fast, but a batch job is left half-running, its other part holding GPUs (orange).',
    watchOurs:
      'At step 10 our scheduler stops one whole batch job, both of its parts, and the urgent job starts ' +
      'at step 11. Nothing is left half-running, and the stopped job picks up later where it left off.',
  },
  reclaim: {
    title: 'Taking back borrowed GPUs',
    blurb: 'Team B borrows the whole cluster while team A is idle. Then team A needs its half back.',
    watch:
      'Team A\'s job arrives at step 10 and waits about 290 steps for team B\'s long jobs to finish, ' +
      'even though half the cluster is team A\'s.',
    watchOurs:
      'Team A is owed its half, so at step 10 our scheduler stops two of team B\'s jobs, exactly the ' +
      'GPUs team B borrowed, and team A starts at step 11. Team B keeps its own half.',
  },
  'noisy-neighbor': {
    title: 'One team floods the cluster',
    blurb: 'Two teams are each promised half the GPUs. Team B submits 16 big jobs at once; team A keeps sending small ones.',
    watch:
      'Team B\'s jobs arrived first, so they take every GPU and team A\'s small jobs wait in line behind ' +
      'all of them, even though team A is using nothing. Hover the "dev" jobs in the table.',
    watchOurs:
      'Team A is owed its half, so as each machine frees up, team A\'s waiting job goes first. Team A\'s ' +
      'jobs wait about 73 steps on average instead of about 353, and team B waits only a little longer.',
  },
  mixed: {
    title: 'A realistic busy day',
    blurb: 'Dozens of jobs of all sizes arrive at random times from two teams.',
    watch:
      'Turn the speed up and watch the chart. Every orange bump is GPUs wasted by jobs ' +
      'that only got some of their parts placed.',
    watchOurs:
      'Turn the speed up. The chart stays almost solid blue: no GPU is ever held by a ' +
      'job that cannot run. Switch schedulers and compare the "Jobs finished" and wait numbers.',
  },
}

// POLICY_LABEL is how each scheduler is named on the page.
export const POLICY_LABEL: Record<string, string> = {
  'kube-default': 'Kubernetes default',
  'gpu-scheduler': 'Our GPU scheduler',
}

// SPEEDS are the playback speeds, in steps per second.
export const SPEEDS = [
  { value: 1, label: 'Slow' },
  { value: 4, label: 'Normal' },
  { value: 10, label: 'Fast' },
  { value: 30, label: 'Very fast' },
]

// plural writes "1 GPU" or "3 GPUs".
const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`

// list writes job names as a short phrase: "a" and "b", or "a", "b", "c" and 4 more.
function list(ids: string[]): string {
  const q = ids.map((id) => `"${id}"`)
  if (q.length <= 2) return q.join(' and ')
  if (q.length <= 4) return `${q.slice(0, -1).join(', ')} and ${q[q.length - 1]}`
  return `${q.slice(0, 3).join(', ')} and ${q.length - 3} more`
}

// perPart is how many GPUs each part of a job needs.
export const perPart = (j: JobView) => Math.round(j.gpus / j.pods)

/** "3 parts × 8 GPUs" or "1 GPU". */
export function needs(j: JobView): string {
  return j.pods > 1 ? `${j.pods} parts × ${perPart(j)} GPUs` : plural(j.gpus, 'GPU')
}

/** "dgx-a1" -> "Machine A1". */
export const machineName = (node: string) => `Machine ${node.replace(/^dgx-/, '').toUpperCase()}`
/** ["dgx-a1"] -> "Machine A1"; ["dgx-a1", "dgx-b1", "dgx-b2"] -> "Machines A1, B1 and B2". */
export function machinesPhrase(nodes: string[]): string {
  const short = nodes.map((n) => n.replace(/^dgx-/, '').toUpperCase())
  if (short.length === 1) return `Machine ${short[0]}`
  return `Machines ${short.slice(0, -1).join(', ')} and ${short[short.length - 1]}`
}
/** "rack-a" -> "Rack A". */
export const rackName = (rack: string) => `Rack ${rack.replace(/^rack-/, '').toUpperCase()}`

// statusText is a job's status in a few words, for the table and tooltips.
export function statusText(j: JobView): string {
  switch (j.state) {
    case 'waiting': return `Arrives at step ${j.arrival}`
    case 'pending': return 'Waiting for GPUs'
    case 'partial': return `Stuck: ${j.placed} of ${j.pods} parts placed`
    case 'running': return j.speed ? `Running at ${Math.round(j.speed * 100)}% speed` : 'Running'
    case 'done': return 'Finished'
  }
}

// quoteList turns "a, b" into "a" and "b".
function quoteList(ids: string): string {
  return list(ids.split(', '))
}

// evictedNote explains that a job was stopped before to make room for other work.
function evictedNote(j: JobView): string {
  const times = Math.max(1, Math.round(j.evictions / j.pods))
  return ` It was stopped ${times === 1 ? 'once' : `${times} times`} to make room for more important work, and ` +
    'picks up from where it left off when it restarts.'
}

/** Turns the scheduler's kube-style reason into a sentence anyone can read. */
export function whyText(j: JobView): string {
  if (j.state === 'running' && j.speed) {
    return `Its parts are split across ${j.racks?.length ?? 2} racks, so every training step waits on ` +
      'the slower links between racks.'
  }
  if (j.state === 'partial') {
    const left = j.pods - j.placed
    return `Its ${plural(j.placed, 'placed part')} ${j.placed === 1 ? 'holds' : 'hold'} GPUs but ${j.placed === 1 ? 'does' : 'do'} no work ` +
      `until the ${left === 1 ? 'last part finds' : `remaining ${left} parts find`} room.`
  }
  if (j.state !== 'pending' || !j.reason) return ''
  const r = j.reason
  if (r.startsWith('gang:')) {
    const fit = r.match(/only (\d+) fit now/)
    let text: string
    if (r.includes('waits for room in one rack')) {
      text = `Could start now with its parts split across racks, but waits for room in one rack, ` +
        'where its parts talk to each other faster.'
    } else if (j.pods > 1) {
      text = `Waits until all ${j.pods} parts fit at the same time` +
        (fit ? (fit[1] === '0' ? ' (none would fit now)' : ` (only ${fit[1]} would fit now)`) : '') +
        '. It holds no GPUs while it waits, so nothing is wasted.'
    } else {
      text = `Needs ${plural(j.gpus, 'GPU')} on one machine. Waiting for room.`
    }
    // Starvation protection: this job is having machines saved for it, or is
    // waiting while machines are saved for another job.
    const holding = r.match(/Holding ([\w, -]+) for it\./)
    const heldFor = r.match(/([\w, -]+) held for ([\w-]+)\./)
    if (holding) {
      text += ` It has waited while newer jobs went ahead, so ${machinesPhrase(holding[1].split(', '))} ` +
        'are being saved for it: nothing new starts there until it fits.'
    } else if (r.includes('Protected:')) {
      text += ' It has waited while newer jobs went ahead, so it is first in line.'
    } else if (heldFor) {
      text += ` Some machines are being saved for "${heldFor[2]}", which has waited longer.`
    }
    // Preemption and reclaim: this job is having other jobs stopped to make room.
    const preempting = r.match(/Preempting lower-priority ([\w, -]+);/)
    const reclaiming = r.match(/Reclaiming GPUs borrowed by ([\w, -]+): evicting ([\w, -]+);/)
    if (reclaiming) {
      text += ` Its team is owed GPUs that ${reclaiming[1]} borrowed, so ${quoteList(reclaiming[2])} ` +
        'are being stopped to give them back. It starts next step.'
    } else if (preempting) {
      text += ` It is more urgent, so lower-priority ${quoteList(preempting[1])} are being stopped to ` +
        'make room. It starts next step.'
    }
    if (j.evictions > 0) text += evictedNote(j)
    return text
  }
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

// Tone colors the narrator box: blue when fine, orange for a problem, green when done.
export type Tone = 'start' | 'good' | 'bad' | 'stuck' | 'done' | 'neutral'

// Narration is what the "What is happening now" box says.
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

  if (frame.policy === 'gpu-scheduler' && pending.some((j) => j.pods > 1) && m.strandedGPUs === 0) {
    details.push('Waiting jobs hold no GPUs until all of their parts can start together, so nothing is wasted.')
  }
  const slowed = running.filter((j) => j.speed)
  if (slowed.length) {
    details.push(
      `${list(slowed.map((j) => j.id))} ${slowed.length === 1 ? 'has its' : 'have their'} parts split across ` +
        `racks, so ${slowed.length === 1 ? 'it runs' : 'they run'} slower.`,
    )
  }
  const heldFor = [...new Set(frame.nodes.map((n) => n.heldFor).filter((h): h is string => !!h))]
  if (heldFor.length) {
    const machines = frame.nodes.filter((n) => n.heldFor).map((n) => n.name)
    details.push(
      `${machinesPhrase(machines)} ${machines.length === 1 ? 'is' : 'are'} being saved for "${heldFor[0]}", which ` +
        'has waited while newer jobs went ahead. Nothing new starts there until it fits.',
    )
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
    case 'evict': return `A part of ${e.job ? who : e.task ?? 'a job'} was stopped on ${e.node ? machineName(e.node) : 'its machine'} to make room; the job goes back in line.`
    case 'start': return `${who} has all its parts and started running${e.msg ? ` (${e.msg.replace('tick', 'step')})` : ''}.`
    case 'finish': return `${who} finished and freed its GPUs.`
    case 'error': return `Error: ${e.msg ?? 'unknown'}`
  }
}
