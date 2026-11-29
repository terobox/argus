import type { Monitor } from "@/lib/api"
import type { MonitorEvent } from "@/lib/sse"

// MonitorStatus is the dashboard's derived state. "down" already accounts for
// the server-side failure threshold; "degraded" means a probe failed but the
// monitor has not crossed the threshold yet.
export type MonitorStatus = "up" | "degraded" | "down" | "pending" | "paused"

export function monitorStatus(m: Monitor): MonitorStatus {
  if (!m.enabled) return "paused"
  if (m.down) return "down"
  if (m.last_checked <= 0) return "pending"
  if (m.last_ok) return "up"
  return "degraded"
}

export const STATUS_LABEL: Record<MonitorStatus, string> = {
  up: "Up",
  degraded: "Degraded",
  down: "Down",
  pending: "Pending",
  paused: "Paused",
}

// statusDotClass mirrors the overview's green/gray dot language, adding amber
// for degraded and red for down.
export function statusDotClass(s: MonitorStatus): string {
  switch (s) {
    case "up":
      return "bg-emerald-500"
    case "degraded":
      return "bg-amber-500"
    case "down":
      return "bg-red-500"
    case "pending":
      return "border border-muted-foreground bg-transparent"
    default:
      return "bg-muted-foreground"
  }
}

export function statusTextClass(s: MonitorStatus): string {
  switch (s) {
    case "up":
      return "text-emerald-600 dark:text-emerald-400"
    case "degraded":
      return "text-amber-600 dark:text-amber-400"
    case "down":
      return "text-red-600 dark:text-red-400"
    default:
      return "text-muted-foreground"
  }
}

export function kindLabel(kind: string): string {
  switch (kind) {
    case "icmp":
      return "ICMP"
    case "tcp":
      return "TCP"
    default:
      return "HTTP"
  }
}

function hostWithPort(host: string, port: number): string {
  const h = host.includes(":") && !host.startsWith("[") ? `[${host}]` : host
  return port > 0 ? `${h}:${port}` : h
}

// targetLabel renders the full probe URL/host, mirroring the server's
// notification text so both show the same thing.
export function targetLabel(m: Monitor): string {
  switch (m.kind) {
    case "http":
      return `${m.scheme || "https"}://${hostWithPort(m.target, m.port)}${m.path || "/"}`
    case "tcp":
      return `tcp://${hostWithPort(m.target, m.port)}`
    default:
      return m.target
  }
}

export function formatLatency(ms?: number): string {
  if (ms === undefined || ms === null || !Number.isFinite(ms)) return "—"
  if (ms >= 1000) return `${(ms / 1000).toFixed(2)} s`
  return `${Math.round(ms)} ms`
}

// formatUptime renders availability for a window; a monitor with no probes in
// the window is "—" rather than a misleading 100%.
export function formatUptime(percent?: number, hasData = true): string {
  if (!hasData || percent === undefined || !Number.isFinite(percent)) return "—"
  if (percent >= 99.995) return "100%"
  return `${percent.toFixed(2)}%`
}

// formatSpan renders a duration in seconds compactly (used for incident length
// and "down for …" labels).
export function formatSpan(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h}h ${m % 60}m`
  const d = Math.floor(h / 24)
  return `${d}d ${h % 24}h`
}

// mergeEvent folds a live probe event into the monitor's cached state. Events
// older than the stored result are ignored, so a manual check response and a
// delayed SSE frame cannot make the row go backwards.
export function mergeEvent(m: Monitor, ev: MonitorEvent | undefined): Monitor {
  if (!ev || ev.ts < m.last_checked) return m
  return {
    ...m,
    last_checked: ev.ts,
    last_ok: ev.ok,
    last_latency_ms: ev.latency_ms,
    last_status_code: ev.status_code,
    last_error_kind: ev.error_kind ?? "",
    last_error: ev.error ?? "",
    fail_streak: ev.fail_streak,
    down: ev.down,
    down_since: ev.down_since ?? 0,
  }
}
