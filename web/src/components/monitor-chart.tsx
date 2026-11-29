import {
  Area,
  AreaChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts"
import type { MonitorPoint } from "@/lib/api"
import { formatDateTime } from "@/lib/format"
import { cn } from "@/lib/utils"

// MonitorLatencyChart plots the average successful latency per bucket. Buckets
// with no successful probe are null, so the line breaks instead of pretending
// the target answered instantly.
export function MonitorLatencyChart({
  points,
  from,
  to,
  bucketSeconds,
}: {
  points: MonitorPoint[]
  from: number
  to: number
  bucketSeconds: number
}) {
  const data = points.map((p) => ({
    ts: p.ts,
    latency: p.avg_latency_ms ?? null,
    ok_ratio: p.ok_ratio,
    count: p.count,
  }))

  const unit = bucketSeconds >= 3600 ? "bucket → avg" : "probe → latency"

  return (
    <ResponsiveContainer width="100%" height={180}>
      <AreaChart data={data} margin={{ top: 4, right: 8, left: 0, bottom: 0 }}>
        <defs>
          <linearGradient id="grad-monitor-latency" x1="0" y1="0" x2="0" y2="1">
            <stop offset="5%" stopColor="var(--chart-1)" stopOpacity={0.25} />
            <stop offset="95%" stopColor="var(--chart-1)" stopOpacity={0} />
          </linearGradient>
        </defs>
        <CartesianGrid
          strokeDasharray="3 3"
          stroke="var(--border)"
          vertical={false}
        />
        <XAxis
          dataKey="ts"
          type="number"
          domain={[from, to]}
          allowDataOverflow
          tickFormatter={(ts) => formatDateTime(Number(ts))}
          stroke="var(--muted-foreground)"
          fontSize={11}
          minTickGap={48}
        />
        <YAxis
          stroke="var(--muted-foreground)"
          fontSize={11}
          width={48}
          tickFormatter={(v) => `${Math.round(Number(v))} ms`}
        />
        <Tooltip
          contentStyle={{
            background: "var(--popover)",
            border: "1px solid var(--border)",
            borderRadius: 8,
            fontSize: 12,
          }}
          labelFormatter={(ts) => formatDateTime(Number(ts))}
          formatter={(value) => [`${Math.round(Number(value))} ms`, unit]}
        />
        <Area
          type="monotone"
          dataKey="latency"
          stroke="var(--chart-1)"
          strokeWidth={1.5}
          fill="url(#grad-monitor-latency)"
          connectNulls={false}
          isAnimationActive={false}
        />
      </AreaChart>
    </ResponsiveContainer>
  )
}

// stripBuckets groups points down to at most `max` bars, summing counts, so a
// six-hour raw range does not render thousands of DOM nodes.
function stripBuckets(points: MonitorPoint[], max = 180): MonitorPoint[] {
  if (points.length <= max) return points
  const size = Math.ceil(points.length / max)
  const out: MonitorPoint[] = []
  for (let i = 0; i < points.length; i += size) {
    const chunk = points.slice(i, i + size)
    let count = 0
    let ok = 0
    for (const p of chunk) {
      count += p.count
      ok += p.ok_count
    }
    out.push({
      ts: chunk[0].ts,
      count,
      ok_count: ok,
      ok_ratio: count > 0 ? ok / count : 0,
    })
  }
  return out
}

function barClass(ratio: number): string {
  if (ratio >= 0.999) return "bg-emerald-500"
  if (ratio >= 0.5) return "bg-amber-500"
  return "bg-red-500"
}

// AvailabilityStrip draws one thin bar per bucket so an outage is visible at a
// glance; hovering a bar shows its exact ok/total counts.
export function AvailabilityStrip({ points }: { points: MonitorPoint[] }) {
  if (points.length === 0) {
    return (
      <p className="text-xs text-muted-foreground">
        No probe data in this range.
      </p>
    )
  }
  return (
    <div>
      <div className="flex h-6 gap-px overflow-hidden">
        {stripBuckets(points).map((p, i) => (
          <div
            key={`${p.ts}-${i}`}
            className={cn("min-w-0 flex-1", barClass(p.ok_ratio))}
            title={`${formatDateTime(p.ts)} · ${p.ok_count}/${p.count} ok`}
          />
        ))}
      </div>
      <p className="mt-1.5 text-[11px] text-muted-foreground">
        Each bar is one bucket · green = all probes ok · amber = some failed ·
        red = mostly failed
      </p>
    </div>
  )
}
