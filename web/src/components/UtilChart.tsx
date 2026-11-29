// The "GPUs working over time" chart: working GPUs (blue) and wasted GPUs (orange)
// stacked under the capacity line.
import { useEffect, useId, useRef, useState } from 'react'
import type { HistoryPoint } from '../types'

// Chart height in pixels.
const H = 220
// Margins around the plot area, leaving room for axis labels and the right-hand labels.
const M = { top: 12, right: 76, bottom: 26, left: 34 }

// useWidth tracks the width of an element so the chart can fill its container.
function useWidth<T extends HTMLElement>() {
  const ref = useRef<T>(null)
  const [w, setW] = useState(600)
  useEffect(() => {
    if (!ref.current) return
    const ro = new ResizeObserver(([e]) => setW(Math.max(280, e.contentRect.width)))
    ro.observe(ref.current)
    return () => ro.disconnect()
  }, [])
  return [ref, w] as const
}

// niceTicks picks round axis labels (1, 2, 5 or 10 times a power of ten) from 0 to max.
function niceTicks(max: number, count: number): number[] {
  const raw = max / count
  const mag = 10 ** Math.floor(Math.log10(raw || 1))
  const step = [1, 2, 5, 10].map((s) => s * mag).find((s) => s >= raw) ?? mag * 10
  const out: number[] = []
  for (let v = 0; v <= max; v += step) out.push(v)
  return out
}

/** Stacked area: GPUs doing useful work (bottom) and stranded GPUs (top), out of total capacity. */
export function UtilChart({ history, until, showLegend = true }: {
  history: HistoryPoint[]
  /** Shared right edge of the time axis, so charts placed side by side line up. */
  until?: number
  showLegend?: boolean
}) {
  const [ref, width] = useWidth<HTMLDivElement>()
  const [hover, setHover] = useState<number | null>(null)
  const hatchId = `hatch-${useId().replace(/:/g, '')}`
  const total = history[0]?.total ?? 32
  // Each tick's value holds until the next tick, so the plot runs to last tick + 1.
  const tMax = Math.max(10, until ?? 0, history.length ? history[history.length - 1].t + 1 : 0)
  const iw = width - M.left - M.right
  const ih = H - M.top - M.bottom
  const x = (t: number) => M.left + (t / tMax) * iw
  const y = (v: number) => M.top + ih - (v / total) * ih

  // Step-after vertices: each value spans [t, t+1).
  const steps = (f: (p: HistoryPoint) => number) =>
    history.flatMap((p) => [`${x(p.t)},${y(f(p))}`, `${x(p.t + 1)},${y(f(p))}`])
  const area = (lo: (p: HistoryPoint) => number, hi: (p: HistoryPoint) => number) =>
    history.length ? `M${steps(hi).join('L')}L${steps(lo).reverse().join('L')}Z` : ''
  const line = (f: (p: HistoryPoint) => number) => (history.length ? `M${steps(f).join('L')}` : '')

  const last = history[history.length - 1]
  const hp = hover !== null ? history[hover] : null

  const onMove = (e: React.PointerEvent<SVGRectElement>) => {
    if (!history.length) return
    const box = e.currentTarget.getBoundingClientRect()
    const t = Math.floor(((e.clientX - box.left) / box.width) * tMax)
    const i = history.findIndex((p) => p.t === t)
    setHover(i >= 0 ? i : history.length - 1)
  }

  const yTicks = niceTicks(total, 4)
  const xTicks = niceTicks(tMax, Math.max(2, Math.floor(iw / 90)))

  // Direct labels at the right edge when each band is tall enough to hold one.
  const labelActive = last && (last.active / total) * ih >= 14
  const labelStranded = last && (last.stranded / total) * ih >= 14

  return (
    <div className="chart" ref={ref}>
      {showLegend && (
        <div className="legend">
          <span><i className="swatch active" aria-hidden />Working</span>
          <span><i className="swatch stranded" aria-hidden />Wasted</span>
          <span className="muted">Empty space below the dashed line is free GPUs. Across the bottom: steps.</span>
        </div>
      )}
      <svg width={width} height={H} role="img" aria-label="GPUs working and wasted over time">
        <defs>
          <pattern id={hatchId} width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
            <rect width="6" height="6" fill="var(--stranded)" />
            <line x1="0" y1="0" x2="0" y2="6" stroke="var(--stranded-ink)" strokeWidth="2" />
          </pattern>
        </defs>
        {yTicks.map((v) => (
          <g key={v}>
            <line x1={M.left} x2={M.left + iw} y1={y(v)} y2={y(v)} className="grid" />
            <text x={M.left - 6} y={y(v)} dy="0.32em" textAnchor="end" className="axis-text">{v}</text>
          </g>
        ))}
        {xTicks.map((t) => (
          <text key={t} x={x(t)} y={H - 8} textAnchor="middle" className="axis-text">{t}</text>
        ))}
        <path d={area(() => 0, (p) => p.active)} fill="var(--active)" />
        <path d={area((p) => p.active, (p) => p.active + p.stranded)} fill={`url(#${hatchId})`} />
        <path d={line((p) => p.active)} className="seam" />
        <line x1={M.left} x2={M.left + iw} y1={y(total)} y2={y(total)} className="capacity" />
        <text x={M.left + iw + 6} y={y(total)} dy="0.32em" className="axis-text">all {total}</text>
        {labelActive && (
          <text x={M.left + iw + 6} y={y(last.active / 2)} dy="0.32em" className="direct-label">Working</text>
        )}
        {labelStranded && (
          <text x={M.left + iw + 6} y={y(last.active + last.stranded / 2)} dy="0.32em" className="direct-label">Wasted</text>
        )}
        <line x1={M.left} x2={M.left + iw} y1={y(0)} y2={y(0)} className="baseline" />
        {hp && <line x1={x(hp.t + 0.5)} x2={x(hp.t + 0.5)} y1={M.top} y2={M.top + ih} className="crosshair" />}
        <rect
          x={M.left} y={M.top} width={iw} height={ih} fill="transparent"
          onPointerMove={onMove} onPointerLeave={() => setHover(null)}
        />
      </svg>
      {hp && (
        <div
          className="tooltip"
          style={{ left: Math.min(x(hp.t) + 12, width - 170), top: M.top + 4 }}
          role="status"
        >
          <div className="tooltip-title">Step {hp.t}</div>
          <div><i className="swatch active" aria-hidden />Working <b className="tnum">{hp.active}</b></div>
          <div><i className="swatch stranded" aria-hidden />Wasted <b className="tnum">{hp.stranded}</b></div>
          <div><i className="swatch free" aria-hidden />Free <b className="tnum">{hp.total - hp.active - hp.stranded}</b></div>
        </div>
      )}
    </div>
  )
}
