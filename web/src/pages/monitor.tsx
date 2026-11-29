import { useEffect, useState } from "react"
import { useNavigate, useParams } from "react-router-dom"
import { ArrowLeft, RefreshCw } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import {
  AvailabilityStrip,
  MonitorLatencyChart,
} from "@/components/monitor-chart"
import {
  ApiError,
  api,
  type Monitor,
  type MonitorCheckRow,
  type MonitorResults,
  type MonitorSummary,
} from "@/lib/api"
import { useMonitorStream } from "@/lib/sse"
import { formatDateTime, timeAgo } from "@/lib/format"
import { cn } from "@/lib/utils"
import {
  STATUS_LABEL,
  formatLatency,
  formatSpan,
  formatUptime,
  kindLabel,
  mergeEvent,
  monitorStatus,
  statusDotClass,
  statusTextClass,
  targetLabel,
} from "@/lib/monitors"

const RANGES = [
  { label: "1h", seconds: 3600 },
  { label: "6h", seconds: 6 * 3600 },
  { label: "24h", seconds: 24 * 3600 },
  { label: "7d", seconds: 7 * 24 * 3600 },
  { label: "30d", seconds: 30 * 24 * 3600 },
]

const REFRESH_MS = 30_000

type DetailData = {
  key: string
  results: MonitorResults
  summary: MonitorSummary
  checks: MonitorCheckRow[]
}

export function MonitorPage() {
  const { id = "" } = useParams()
  const navigate = useNavigate()
  const monitorId = Number(id)
  const validId = Number.isInteger(monitorId) && monitorId > 0

  const [monitor, setMonitor] = useState<Monitor | null>(null)
  const [notFound, setNotFound] = useState(!validId)
  const [range, setRange] = useState(RANGES[2].seconds)
  const [data, setData] = useState<DetailData | null>(null)
  const [checking, setChecking] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [refreshKey, setRefreshKey] = useState(0)
  const [now, setNow] = useState(0)
  const { events } = useMonitorStream()

  // A once-a-second clock keeps "down for …" and incident durations accurate
  // without re-rendering the charts (which load on their own cadence).
  useEffect(() => {
    const tick = () => setNow(Math.floor(Date.now() / 1000))
    tick()
    const t = setInterval(tick, 1000)
    return () => clearInterval(t)
  }, [])

  useEffect(() => {
    if (!validId) return
    let cancelled = false
    api
      .getMonitor(monitorId)
      .then((m) => {
        if (!cancelled) setMonitor(m)
      })
      .catch(() => {
        if (!cancelled) setNotFound(true)
      })
    return () => {
      cancelled = true
    }
  }, [monitorId, validId])

  useEffect(() => {
    if (!validId) return
    let cancelled = false
    const key = `${monitorId}:${range}:${refreshKey}`

    const load = () => {
      const to = Math.floor(Date.now() / 1000)
      const from = to - range
      Promise.all([
        api.monitorResults(monitorId, from, to),
        api.monitorSummary(monitorId, from, to),
        api.monitorChecks(monitorId, 50),
      ])
        .then(([results, summary, checks]) => {
          if (!cancelled) setData({ key, results, summary, checks })
        })
        .catch(() => {
          // Keep the previous window on a transient refresh failure.
        })
    }
    load()
    const timer = setInterval(load, REFRESH_MS)
    return () => {
      cancelled = true
      clearInterval(timer)
    }
  }, [monitorId, range, refreshKey, validId])

  if (notFound) {
    return <p className="text-sm text-muted-foreground">Monitor not found.</p>
  }
  if (!monitor) {
    return <p className="text-sm text-muted-foreground">Loading…</p>
  }

  const live = mergeEvent(monitor, events[monitor.id])
  const status = monitorStatus(live)
  const active =
    data?.key === `${monitorId}:${range}:${refreshKey}` ? data : null
  const summary = active?.summary
  const results = active?.results
  const checks = active?.checks ?? []
  const points = results?.points ?? []
  const refTime = now || summary?.to || 0
  const downSince = live.down_since ?? 0

  const checkNow = async () => {
    setChecking(true)
    setError(null)
    try {
      const res = await api.checkMonitor(live.id)
      setMonitor(res.monitor)
      setRefreshKey((n) => n + 1)
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "Could not run the check")
    } finally {
      setChecking(false)
    }
  }

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex items-start gap-2">
          <Button
            variant="ghost"
            size="icon-sm"
            onClick={() => navigate("/monitors")}
            aria-label="Back to monitors"
          >
            <ArrowLeft />
          </Button>
          <div>
            <h1 className="text-lg font-semibold">{live.name}</h1>
            <p className="text-sm text-muted-foreground">
              <span
                className={cn(
                  "mr-1.5 inline-block size-1.5 rounded-full align-middle",
                  statusDotClass(status)
                )}
              />
              <span className={statusTextClass(status)}>
                {STATUS_LABEL[status]}
              </span>
              {status === "down" && downSince > 0 && now > 0
                ? ` · down for ${formatSpan(now - downSince)}`
                : live.last_checked > 0
                  ? ` · checked ${timeAgo(live.last_checked)}`
                  : " · waiting for the first check"}
              {" · "}
              {kindLabel(live.kind)} ·{" "}
              <span className="font-mono text-xs">{targetLabel(live)}</span>
            </p>
          </div>
        </div>
        <div className="flex items-center gap-2">
          <Button variant="outline" onClick={checkNow} disabled={checking}>
            <RefreshCw className={cn(checking && "animate-spin")} />
            {checking ? "Checking…" : "Check now"}
          </Button>
        </div>
      </header>

      {error && <p className="text-xs text-destructive">{error}</p>}

      {(status === "down" || status === "degraded") && live.last_error && (
        <Card className="border-red-500/40">
          <CardContent className="flex flex-wrap items-baseline gap-x-3 gap-y-1 px-4 py-3">
            <span className="text-sm font-medium text-red-600 dark:text-red-400">
              {live.last_error_kind ? `${live.last_error_kind}: ` : ""}
              {live.last_error}
            </span>
            <span className="text-xs text-muted-foreground">
              {live.fail_streak} failed probe
              {live.fail_streak === 1 ? "" : "s"} in a row · checked{" "}
              {timeAgo(live.last_checked)}
            </span>
          </CardContent>
        </Card>
      )}

      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-xs text-muted-foreground">
          Checking every {live.interval_seconds}s · timeout{" "}
          {live.timeout_seconds}s{!live.enabled ? " · paused" : ""}
        </p>
        <div className="flex gap-1">
          {RANGES.map((r) => (
            <Button
              key={r.label}
              variant={range === r.seconds ? "default" : "outline"}
              size="xs"
              onClick={() => setRange(r.seconds)}
            >
              {r.label}
            </Button>
          ))}
        </div>
      </div>

      <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
        <StatTile
          label="Uptime"
          value={formatUptime(summary?.uptime_percent, summary?.has_data)}
          sub={
            summary?.has_data
              ? `${summary.ok} of ${summary.total} checks ok`
              : "no checks in range"
          }
        />
        <StatTile
          label="Avg latency"
          value={formatLatency(summary?.avg_latency_ms)}
          sub="successful probes only"
        />
        <StatTile
          label="P95 latency"
          value={formatLatency(summary?.p95_latency_ms)}
          sub="successful probes only"
        />
        <StatTile
          label="Incidents"
          value={String(summary?.incidents.length ?? 0)}
          sub="in this range"
        />
      </div>

      <Card>
        <CardHeader>
          <CardTitle>Latency</CardTitle>
        </CardHeader>
        <CardContent>
          {points.length === 0 ? (
            <p className="text-xs text-muted-foreground">
              No probe data in this range yet.
            </p>
          ) : (
            <MonitorLatencyChart
              points={points}
              from={results?.from ?? 0}
              to={results?.to ?? 0}
              bucketSeconds={results?.bucket_seconds ?? 0}
            />
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Availability</CardTitle>
        </CardHeader>
        <CardContent>
          <AvailabilityStrip points={points} />
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Incidents</CardTitle>
        </CardHeader>
        <CardContent className="px-0">
          {summary && summary.incidents.length > 0 ? (
            <ul className="divide-y divide-border/50">
              {summary.incidents.map((inc) => {
                const end = inc.ended_at
                return (
                  <li
                    key={inc.started_at}
                    className="flex flex-wrap items-baseline gap-x-3 gap-y-1 px-6 py-2 text-sm"
                  >
                    <span
                      className={cn(
                        "size-1.5 shrink-0 rounded-full",
                        end ? "bg-muted-foreground" : "bg-red-500"
                      )}
                    />
                    <span className="tabular-nums">
                      {formatDateTime(inc.started_at)} →{" "}
                      {end ? formatDateTime(end) : "ongoing"}
                    </span>
                    <span className="text-xs text-muted-foreground tabular-nums">
                      {formatSpan((end ?? refTime) - inc.started_at)}
                    </span>
                    <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">
                      {inc.error_kind ? `${inc.error_kind}: ` : ""}
                      {inc.error || "—"}
                    </span>
                  </li>
                )
              })}
            </ul>
          ) : (
            <p className="px-6 text-sm text-muted-foreground">
              No incidents in this range.
            </p>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Recent checks</CardTitle>
        </CardHeader>
        <CardContent className="px-0">
          {checks.length === 0 ? (
            <p className="px-6 text-sm text-muted-foreground">No checks yet.</p>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full min-w-140 text-sm">
                <thead>
                  <tr className="border-b border-border text-left text-xs text-muted-foreground">
                    <th className="px-6 py-2 font-medium">Time</th>
                    <th className="px-6 py-2 font-medium">Result</th>
                    <th className="px-6 py-2 text-right font-medium">
                      Latency
                    </th>
                    <th className="px-6 py-2 text-right font-medium">Status</th>
                    <th className="px-6 py-2 font-medium">Reason</th>
                  </tr>
                </thead>
                <tbody>
                  {checks.map((c) => (
                    <tr
                      key={c.ts}
                      className="border-b border-border/50 last:border-0"
                    >
                      <td className="px-6 py-2 font-mono text-xs text-muted-foreground tabular-nums">
                        {formatDateTime(c.ts)}
                      </td>
                      <td className="px-6 py-2">
                        <span
                          className={cn(
                            "text-xs font-medium",
                            c.ok
                              ? "text-emerald-600 dark:text-emerald-400"
                              : "text-red-600 dark:text-red-400"
                          )}
                        >
                          {c.ok ? "ok" : c.error_kind || "failed"}
                        </span>
                      </td>
                      <td className="px-6 py-2 text-right tabular-nums">
                        {formatLatency(c.latency_ms)}
                      </td>
                      <td className="px-6 py-2 text-right font-mono text-xs text-muted-foreground">
                        {c.status_code ?? "—"}
                      </td>
                      <td className="max-w-90 truncate px-6 py-2 text-xs text-muted-foreground">
                        {c.error || "—"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  )
}

function StatTile({
  label,
  value,
  sub,
}: {
  label: string
  value: string
  sub?: string
}) {
  return (
    <Card>
      <CardContent className="px-4 py-3">
        <p className="text-xs text-muted-foreground">{label}</p>
        <p className="mt-0.5 text-2xl font-bold tabular-nums">{value}</p>
        {sub && (
          <p className="truncate text-[11px] text-muted-foreground">{sub}</p>
        )}
      </CardContent>
    </Card>
  )
}
