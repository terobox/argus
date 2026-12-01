import { useEffect, useMemo, useRef, useState } from "react"
import type { FormEvent, ReactNode } from "react"
import { Link } from "react-router-dom"
import {
  Pencil,
  Plus,
  RefreshCw,
  RotateCcw,
  Search,
  Trash2,
  X,
} from "lucide-react"
import { Button, buttonVariants } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import {
  ApiError,
  api,
  type Monitor,
  type MonitorInput,
  type MonitorKind,
} from "@/lib/api"
import { useMonitorStream } from "@/lib/sse"
import { formatDateTime, timeAgo } from "@/lib/format"
import { cn } from "@/lib/utils"
import {
  STATUS_LABEL,
  formatLatency,
  kindLabel,
  mergeEvent,
  monitorStatus,
  statusDotClass,
  statusTextClass,
  targetLabel,
  type MonitorStatus,
} from "@/lib/monitors"

type ConfirmAction = {
  title: string
  description: string
  confirmLabel: string
  destructive?: boolean
  onConfirm: () => void
}

const FILTERS: { value: MonitorStatus | "all"; label: string }[] = [
  { value: "all", label: "All" },
  { value: "up", label: "Up" },
  { value: "degraded", label: "Degraded" },
  { value: "down", label: "Down" },
  { value: "paused", label: "Paused" },
]

type View = "active" | "deleted"

export function MonitorsPage() {
  const [monitors, setMonitors] = useState<Monitor[] | null>(null)
  const [deleted, setDeleted] = useState<Monitor[] | null>(null)
  const [view, setView] = useState<View>("active")
  const [restoring, setRestoring] = useState<number | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [status, setStatus] = useState<MonitorStatus | "all">("all")
  const [tag, setTag] = useState<string | null>(null)
  const [query, setQuery] = useState("")
  const [checking, setChecking] = useState<number | null>(null)
  const [formOpen, setFormOpen] = useState(false)
  const [editing, setEditing] = useState<Monitor | null>(null)
  const [confirm, setConfirm] = useState<ConfirmAction | null>(null)
  const formRef = useRef<HTMLDivElement | null>(null)
  const { events, connected } = useMonitorStream()

  const refresh = () => {
    api
      .listMonitors()
      .then((ms) => {
        setMonitors(ms)
        setError(null)
      })
      .catch((e) => {
        setError(e instanceof ApiError ? e.message : "Could not load monitors")
        setMonitors([])
      })
    api
      .listMonitors(true)
      .then(setDeleted)
      .catch(() => setDeleted((prev) => prev ?? []))
  }
  useEffect(() => {
    refresh()
  }, [])

  // Fold live SSE state into the fetched list; the map keeps one event per
  // monitor, so no row is lost when several probes finish together.
  const rows = useMemo(
    () => (monitors ?? []).map((m) => mergeEvent(m, events[m.id])),
    [monitors, events]
  )

  const tags = useMemo(
    () => Array.from(new Set(rows.flatMap((m) => m.tags ?? []))).sort(),
    [rows]
  )

  const counts = useMemo(() => {
    const c: Record<MonitorStatus, number> = {
      up: 0,
      degraded: 0,
      down: 0,
      pending: 0,
      paused: 0,
    }
    for (const m of rows) c[monitorStatus(m)]++
    return c
  }, [rows])

  const avgLatency = useMemo(() => {
    const values = rows
      .filter(
        (m) => monitorStatus(m) === "up" && m.last_latency_ms !== undefined
      )
      .map((m) => m.last_latency_ms as number)
    if (values.length === 0) return undefined
    return values.reduce((a, b) => a + b, 0) / values.length
  }, [rows])

  const q = query.trim().toLowerCase()
  const filtered = rows.filter((m) => {
    if (status !== "all" && monitorStatus(m) !== status) return false
    if (tag && !m.tags?.includes(tag)) return false
    if (!q) return true
    return (
      m.name.toLowerCase().includes(q) ||
      m.target.toLowerCase().includes(q) ||
      (m.tags ?? []).some((t) => t.toLowerCase().includes(q))
    )
  })
  const hasFilters = status !== "all" || tag !== null || q !== ""

  const openCreate = () => {
    setEditing(null)
    setFormOpen(true)
  }
  const openEdit = (m: Monitor) => {
    setEditing(m)
    setFormOpen(true)
  }
  useEffect(() => {
    if (formOpen) {
      formRef.current?.scrollIntoView({ behavior: "smooth", block: "start" })
    }
  }, [formOpen, editing])

  const check = async (m: Monitor) => {
    setChecking(m.id)
    setActionError(null)
    try {
      const res = await api.checkMonitor(m.id)
      setMonitors((prev) =>
        prev ? prev.map((x) => (x.id === m.id ? res.monitor : x)) : prev
      )
    } catch (e) {
      setActionError(
        e instanceof ApiError ? e.message : `Could not check ${m.name}`
      )
    } finally {
      setChecking(null)
    }
  }

  const remove = (m: Monitor) => {
    setConfirm({
      title: `Delete monitor “${m.name}”?`,
      description:
        "It stops being probed and moves to the Deleted tab. Its history is kept, and you can restore it from there.",
      confirmLabel: "Delete",
      onConfirm: async () => {
        try {
          await api.deleteMonitor(m.id)
          if (editing?.id === m.id) {
            setFormOpen(false)
            setEditing(null)
          }
          refresh()
        } catch (e) {
          setActionError(
            e instanceof ApiError ? e.message : `Could not delete ${m.name}`
          )
        }
      },
    })
  }

  const restore = async (m: Monitor) => {
    setRestoring(m.id)
    setActionError(null)
    try {
      await api.restoreMonitor(m.id)
      refresh()
    } catch (e) {
      // The server refuses a restore whose target now resolves to a non-public
      // address, and says why; show that rather than a generic failure.
      setActionError(
        e instanceof ApiError ? e.message : `Could not restore ${m.name}`
      )
    } finally {
      setRestoring(null)
    }
  }

  return (
    <div className="flex flex-col gap-4">
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold">Monitors</h1>
          <p className="text-sm text-muted-foreground">
            {view === "deleted"
              ? `${deleted?.length ?? 0} deleted · history is kept and they can be restored`
              : `${connected ? "Live" : "Connecting…"} · ${counts.up + counts.degraded} of ${rows.length} reachable${counts.pending > 0 ? ` · ${counts.pending} pending` : ""}`}
          </p>
        </div>
        {view === "active" && (
          <Button
            onClick={() => {
              if (formOpen && !editing) {
                setFormOpen(false)
              } else {
                openCreate()
              }
            }}
          >
            <Plus />
            Add monitor
          </Button>
        )}
      </header>

      {error && <p className="text-xs text-destructive">{error}</p>}

      <div className="flex gap-1.5" role="group" aria-label="Monitor views">
        <FilterChip
          active={view === "active"}
          onClick={() => setView("active")}
        >
          Monitors{monitors ? ` · ${monitors.length}` : ""}
        </FilterChip>
        <FilterChip
          active={view === "deleted"}
          onClick={() => setView("deleted")}
        >
          Deleted{deleted && deleted.length > 0 ? ` · ${deleted.length}` : ""}
        </FilterChip>
      </div>

      {view === "deleted" && (
        <>
          {actionError && (
            <p className="text-xs text-destructive">{actionError}</p>
          )}
          <DeletedMonitors
            monitors={deleted}
            restoring={restoring}
            onRestore={restore}
          />
        </>
      )}

      {view === "active" && (
        <>
          <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
            <StatTile label="Up" value={String(counts.up)} tone="up" />
            <StatTile
              label="Degraded"
              value={String(counts.degraded)}
              tone="warn"
            />
            <StatTile label="Down" value={String(counts.down)} tone="down" />
            <StatTile
              label="Avg latency (up)"
              value={avgLatency === undefined ? "—" : formatLatency(avgLatency)}
            />
          </div>

          {formOpen && (
            <div ref={formRef}>
              <MonitorForm
                key={editing?.id ?? "new"}
                initial={editing}
                onCancel={() => {
                  setFormOpen(false)
                  setEditing(null)
                }}
                onSaved={() => {
                  setFormOpen(false)
                  setEditing(null)
                  refresh()
                }}
              />
            </div>
          )}

          {monitors !== null && rows.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              {FILTERS.map((f) => (
                <FilterChip
                  key={f.value}
                  active={status === f.value}
                  onClick={() => setStatus(f.value)}
                >
                  {f.label}
                  {f.value !== "all" && counts[f.value] > 0
                    ? ` · ${counts[f.value]}`
                    : ""}
                </FilterChip>
              ))}
              {tags.length > 0 && (
                <>
                  <span
                    className="mx-1 h-4 w-px bg-border"
                    aria-hidden="true"
                  />
                  <FilterChip
                    active={tag === null}
                    onClick={() => setTag(null)}
                  >
                    All tags
                  </FilterChip>
                  {tags.map((t) => (
                    <FilterChip
                      key={t}
                      active={tag === t}
                      onClick={() => setTag(t)}
                    >
                      {t}
                    </FilterChip>
                  ))}
                </>
              )}
              <div className="relative ml-auto w-full sm:w-56">
                <Search className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                <Input
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  placeholder="Search name or target…"
                  aria-label="Search monitors"
                  className="h-7 pr-7 pl-7"
                />
                {query && (
                  <button
                    type="button"
                    onClick={() => setQuery("")}
                    aria-label="Clear search"
                    className="absolute top-1/2 right-1 -translate-y-1/2 p-0.5 text-muted-foreground transition-colors hover:text-foreground"
                  >
                    <X className="size-3" />
                  </button>
                )}
              </div>
            </div>
          )}

          {actionError && (
            <p className="text-xs text-destructive">{actionError}</p>
          )}

          {monitors === null ? (
            <p className="text-sm text-muted-foreground">Loading…</p>
          ) : rows.length === 0 ? (
            <Card>
              <CardContent className="flex flex-col items-center gap-3 py-10 text-center text-sm text-muted-foreground">
                <span>
                  No monitors yet. Add an IP, hostname, or URL to start probing
                  it.
                </span>
                <Button variant="outline" size="sm" onClick={openCreate}>
                  <Plus />
                  Add monitor
                </Button>
              </CardContent>
            </Card>
          ) : filtered.length === 0 ? (
            <Card>
              <CardContent className="flex flex-col items-center gap-2 py-10 text-center text-sm text-muted-foreground">
                <span>No monitors match this filter.</span>
                {hasFilters && (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => {
                      setStatus("all")
                      setTag(null)
                      setQuery("")
                    }}
                  >
                    Clear filters
                  </Button>
                )}
              </CardContent>
            </Card>
          ) : (
            <>
              <div className="hidden overflow-x-auto md:block">
                <table className="w-full min-w-190 text-sm">
                  <thead>
                    <tr className="border-b border-border text-left text-xs text-muted-foreground">
                      <th className="px-3 py-2 font-medium">Status</th>
                      <th className="px-3 py-2 font-medium">Monitor</th>
                      <th className="px-3 py-2 font-medium">Kind</th>
                      <th className="px-3 py-2 text-right font-medium">
                        Latency
                      </th>
                      <th className="px-3 py-2 text-right font-medium">
                        Last check
                      </th>
                      <th className="px-3 py-2 text-right font-medium">
                        Interval
                      </th>
                      <th className="px-3 py-2" />
                    </tr>
                  </thead>
                  <tbody>
                    {filtered.map((m) => {
                      const s = monitorStatus(m)
                      return (
                        <tr
                          key={m.id}
                          className="border-b border-border/50 last:border-0"
                        >
                          <td className="px-3 py-2">
                            <span className="flex items-center gap-1.5">
                              <span
                                className={cn(
                                  "size-1.5 shrink-0 rounded-full",
                                  statusDotClass(s)
                                )}
                              />
                              <span
                                className={cn("text-xs", statusTextClass(s))}
                              >
                                {STATUS_LABEL[s]}
                              </span>
                            </span>
                          </td>
                          <td className="px-3 py-2">
                            <Link
                              to={`/monitors/${m.id}`}
                              className="block max-w-80 truncate font-medium hover:underline"
                            >
                              {m.name}
                            </Link>
                            <span className="block max-w-80 truncate font-mono text-[11px] text-muted-foreground">
                              {targetLabel(m)}
                            </span>
                            {m.last_error &&
                              (s === "down" || s === "degraded") && (
                                <span
                                  className="block max-w-80 truncate text-[11px] text-red-600 dark:text-red-400"
                                  title={m.last_error}
                                >
                                  {m.last_error}
                                </span>
                              )}
                          </td>
                          <td className="px-3 py-2 text-xs text-muted-foreground">
                            {kindLabel(m.kind)}
                          </td>
                          <td className="px-3 py-2 text-right tabular-nums">
                            {formatLatency(m.last_latency_ms)}
                          </td>
                          <td className="px-3 py-2 text-right text-xs text-muted-foreground">
                            {m.last_checked > 0
                              ? timeAgo(m.last_checked)
                              : "never"}
                          </td>
                          <td className="px-3 py-2 text-right text-xs text-muted-foreground tabular-nums">
                            {m.interval_seconds}s
                          </td>
                          <td className="px-3 py-2">
                            <div className="flex items-center justify-end gap-1">
                              <Button
                                variant="outline"
                                size="sm"
                                onClick={() => check(m)}
                                disabled={checking === m.id}
                              >
                                <RefreshCw
                                  className={cn(
                                    checking === m.id && "animate-spin"
                                  )}
                                />
                                Check
                              </Button>
                              <Button
                                variant="ghost"
                                size="icon-sm"
                                onClick={() => openEdit(m)}
                                aria-label={`Edit ${m.name}`}
                              >
                                <Pencil />
                              </Button>
                              <Button
                                variant="ghost"
                                size="icon-sm"
                                onClick={() => remove(m)}
                                aria-label={`Delete ${m.name}`}
                              >
                                <Trash2 />
                              </Button>
                            </div>
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>

              {/* Phones: one card per monitor, same data and actions. */}
              <div className="flex flex-col gap-2 md:hidden">
                {filtered.map((m) => {
                  const s = monitorStatus(m)
                  return (
                    <div
                      key={m.id}
                      className="border border-border bg-card p-3"
                    >
                      <div className="flex items-start gap-2">
                        <span
                          className={cn(
                            "mt-1.5 size-1.5 shrink-0 rounded-full",
                            statusDotClass(s)
                          )}
                        />
                        <div className="min-w-0 flex-1">
                          <Link
                            to={`/monitors/${m.id}`}
                            className="block truncate text-sm font-medium"
                          >
                            {m.name}
                          </Link>
                          <span className="block truncate font-mono text-[11px] text-muted-foreground">
                            {targetLabel(m)}
                          </span>
                          {m.last_error &&
                            (s === "down" || s === "degraded") && (
                              <span className="mt-0.5 block truncate text-[11px] text-red-600 dark:text-red-400">
                                {m.last_error}
                              </span>
                            )}
                        </div>
                        <span
                          className={cn("shrink-0 text-xs", statusTextClass(s))}
                        >
                          {STATUS_LABEL[s]}
                        </span>
                      </div>
                      <div className="mt-2 flex items-center gap-3 text-[11px] text-muted-foreground tabular-nums">
                        <span>{kindLabel(m.kind)}</span>
                        <span>{formatLatency(m.last_latency_ms)}</span>
                        <span>
                          {m.last_checked > 0
                            ? timeAgo(m.last_checked)
                            : "never"}
                        </span>
                        <span>{m.interval_seconds}s</span>
                      </div>
                      <div className="mt-2 flex items-center gap-1">
                        <Button
                          variant="outline"
                          size="xs"
                          onClick={() => check(m)}
                          disabled={checking === m.id}
                        >
                          <RefreshCw
                            className={cn(checking === m.id && "animate-spin")}
                          />
                          Check
                        </Button>
                        <Button
                          variant="ghost"
                          size="xs"
                          onClick={() => openEdit(m)}
                        >
                          <Pencil />
                          Edit
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon-xs"
                          onClick={() => remove(m)}
                          aria-label={`Delete ${m.name}`}
                        >
                          <Trash2 />
                        </Button>
                      </div>
                    </div>
                  )
                })}
              </div>
            </>
          )}
        </>
      )}

      <AlertDialog
        open={confirm !== null}
        onOpenChange={(open) => {
          if (!open) setConfirm(null)
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{confirm?.title}</AlertDialogTitle>
            <AlertDialogDescription>
              {confirm?.description}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={confirm?.onConfirm}
              className={
                confirm?.destructive
                  ? buttonVariants({ variant: "destructive" })
                  : undefined
              }
            >
              {confirm?.confirmLabel}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  )
}

// DeletedMonitors lists soft-deleted monitors. They are inert (never probed);
// what is shown is the configuration and the last state they were in, so an
// operator can tell what a monitor was before restoring it.
function DeletedMonitors({
  monitors,
  restoring,
  onRestore,
}: {
  monitors: Monitor[] | null
  restoring: number | null
  onRestore: (m: Monitor) => void
}) {
  if (monitors === null) {
    return <p className="text-sm text-muted-foreground">Loading…</p>
  }
  if (monitors.length === 0) {
    return (
      <Card>
        <CardContent className="py-10 text-center text-sm text-muted-foreground">
          No deleted monitors. Deleting a monitor moves it here instead of
          erasing it.
        </CardContent>
      </Card>
    )
  }
  return (
    <div className="overflow-x-auto">
      <table className="w-full min-w-160 text-sm">
        <thead>
          <tr className="border-b border-border text-left text-xs text-muted-foreground">
            <th className="px-3 py-2 font-medium">Monitor</th>
            <th className="px-3 py-2 font-medium">Kind</th>
            <th className="px-3 py-2 font-medium">Last state</th>
            <th className="px-3 py-2 font-medium">Deleted</th>
            <th className="px-3 py-2" />
          </tr>
        </thead>
        <tbody>
          {monitors.map((m) => (
            <tr
              key={m.id}
              className="border-b border-border/50 align-top last:border-0"
            >
              <td className="px-3 py-2">
                <span className="block max-w-80 truncate font-medium">
                  {m.name}
                </span>
                <span className="block max-w-80 truncate font-mono text-[11px] text-muted-foreground">
                  {targetLabel(m)}
                </span>
                {m.tags?.length > 0 && (
                  <span className="block text-[11px] text-muted-foreground">
                    {m.tags.join(", ")}
                  </span>
                )}
              </td>
              <td className="px-3 py-2 text-xs text-muted-foreground">
                {kindLabel(m.kind)}
              </td>
              <td className="px-3 py-2 text-xs text-muted-foreground">
                {m.last_checked > 0
                  ? `${m.down ? "Down" : m.last_ok ? "Up" : "Failed"} · ${timeAgo(m.last_checked)}`
                  : "Never checked"}
                {m.last_error && (
                  <span
                    className="block max-w-64 truncate text-[11px]"
                    title={m.last_error}
                  >
                    {m.last_error}
                  </span>
                )}
              </td>
              <td className="px-3 py-2 text-xs whitespace-nowrap text-muted-foreground">
                {m.deleted_at ? (
                  <>
                    <span className="block">{timeAgo(m.deleted_at)}</span>
                    <span className="block text-[11px]">
                      {formatDateTime(m.deleted_at)}
                    </span>
                  </>
                ) : (
                  "—"
                )}
              </td>
              <td className="px-3 py-2 text-right">
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => onRestore(m)}
                  disabled={restoring === m.id}
                >
                  <RotateCcw />
                  {restoring === m.id ? "Restoring…" : "Restore"}
                </Button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

function StatTile({
  label,
  value,
  tone,
}: {
  label: string
  value: string
  tone?: "up" | "warn" | "down"
}) {
  return (
    <Card>
      <CardContent className="px-4 py-3">
        <p className="text-xs text-muted-foreground">{label}</p>
        <p
          className={cn(
            "mt-0.5 text-2xl font-bold tabular-nums",
            tone === "up" && "text-emerald-600 dark:text-emerald-400",
            tone === "warn" && "text-amber-600 dark:text-amber-400",
            tone === "down" && "text-red-600 dark:text-red-400"
          )}
        >
          {value}
        </p>
      </CardContent>
    </Card>
  )
}

function FilterChip({
  active,
  onClick,
  children,
}: {
  active: boolean
  onClick: () => void
  children: ReactNode
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        "rounded-full border px-2.5 py-0.5 text-xs transition-colors",
        active
          ? "border-primary bg-primary text-primary-foreground"
          : "border-border text-muted-foreground hover:bg-accent"
      )}
    >
      {children}
    </button>
  )
}

// --- form ---

type FormState = {
  name: string
  kind: MonitorKind
  target: string
  port: string
  scheme: "http" | "https"
  path: string
  expectedStatus: string
  interval: string
  timeout: string
  insecure: boolean
  enabled: boolean
  tags: string
}

function initialForm(m: Monitor | null): FormState {
  return {
    name: m?.name ?? "",
    kind: m?.kind ?? "http",
    target: m?.target ?? "",
    port: m && m.port > 0 ? String(m.port) : "",
    scheme: m?.scheme === "http" ? "http" : "https",
    path: m?.path ?? "/",
    expectedStatus: m ? String(m.expected_status) : "200",
    interval: m ? String(m.interval_seconds) : "60",
    timeout: m ? String(m.timeout_seconds) : "5",
    insecure: m?.insecure_tls ?? false,
    enabled: m?.enabled ?? true,
    tags: (m?.tags ?? []).join(", "),
  }
}

function MonitorForm({
  initial,
  onCancel,
  onSaved,
}: {
  initial: Monitor | null
  onCancel: () => void
  onSaved: () => void
}) {
  const [form, setForm] = useState<FormState>(() => initialForm(initial))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const set = <K extends keyof FormState>(key: K, value: FormState[K]) =>
    setForm((f) => ({ ...f, [key]: value }))

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!form.name.trim() || !form.target.trim()) return
    setBusy(true)
    setError(null)

    const input: MonitorInput = {
      name: form.name.trim(),
      kind: form.kind,
      target: form.target.trim(),
      port: form.port ? Number(form.port) : 0,
      scheme: form.scheme,
      path: form.path.trim() || "/",
      expected_status: form.expectedStatus ? Number(form.expectedStatus) : 0,
      insecure_tls: form.insecure,
      interval_seconds: form.interval ? Number(form.interval) : undefined,
      timeout_seconds: form.timeout ? Number(form.timeout) : undefined,
      enabled: form.enabled,
      tags: form.tags
        .split(",")
        .map((t) => t.trim())
        .filter(Boolean),
    }
    try {
      if (initial) {
        await api.updateMonitor(initial.id, input)
      } else {
        await api.createMonitor(input)
      }
      onSaved()
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "Could not save monitor")
    } finally {
      setBusy(false)
    }
  }

  const isHTTP = form.kind === "http"

  return (
    <Card>
      <CardHeader>
        <CardTitle>{initial ? "Edit monitor" : "New monitor"}</CardTitle>
        <CardDescription>
          ICMP pings an IP or hostname; HTTP expects a status code; TCP checks a
          port.
        </CardDescription>
      </CardHeader>
      <CardContent>
        <form onSubmit={submit} className="flex flex-col gap-4">
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <div className="flex min-w-0 flex-col gap-1.5 sm:col-span-2">
              <Label htmlFor="monitor-name">Name</Label>
              <Input
                id="monitor-name"
                value={form.name}
                onChange={(e) => set("name", e.target.value)}
                placeholder="Hetzner audc08"
                required
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label>Check type</Label>
              <div className="flex">
                {(["icmp", "http", "tcp"] as const).map((k) => (
                  <Button
                    key={k}
                    type="button"
                    size="sm"
                    variant={form.kind === k ? "default" : "outline"}
                    className="-ml-px first:ml-0"
                    onClick={() => set("kind", k)}
                  >
                    {kindLabel(k)}
                  </Button>
                ))}
              </div>
            </div>
            <div className="flex items-end gap-2 pb-1">
              <input
                id="monitor-enabled"
                type="checkbox"
                checked={form.enabled}
                onChange={(e) => set("enabled", e.target.checked)}
                className="size-3.5 accent-primary"
              />
              <Label htmlFor="monitor-enabled">Enabled</Label>
            </div>

            <div className="flex min-w-0 flex-col gap-1.5 sm:col-span-2">
              <Label htmlFor="monitor-target">
                {form.kind === "icmp"
                  ? "IP or hostname"
                  : form.kind === "tcp"
                    ? "Hostname"
                    : "Hostname"}
              </Label>
              <Input
                id="monitor-target"
                value={form.target}
                onChange={(e) => set("target", e.target.value)}
                placeholder={
                  form.kind === "icmp" ? "136.243.90.126" : "mail.xbqx.com"
                }
                required
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="monitor-port">
                Port{form.kind === "tcp" ? "" : " (optional)"}
              </Label>
              <Input
                id="monitor-port"
                type="number"
                min={1}
                max={65535}
                value={form.port}
                onChange={(e) => set("port", e.target.value)}
                placeholder={form.kind === "tcp" ? "443" : "default"}
              />
            </div>
            {isHTTP && (
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="monitor-expected">Expected status</Label>
                <Input
                  id="monitor-expected"
                  type="number"
                  min={0}
                  max={599}
                  value={form.expectedStatus}
                  onChange={(e) => set("expectedStatus", e.target.value)}
                  placeholder="200"
                />
              </div>
            )}
            {isHTTP && (
              <div className="flex min-w-0 flex-col gap-1.5">
                <Label htmlFor="monitor-path">Path</Label>
                <Input
                  id="monitor-path"
                  value={form.path}
                  onChange={(e) => set("path", e.target.value)}
                  placeholder="/"
                />
              </div>
            )}
            {isHTTP && (
              <div className="flex flex-col gap-1.5">
                <Label>Scheme</Label>
                <div className="flex">
                  {(["https", "http"] as const).map((s) => (
                    <Button
                      key={s}
                      type="button"
                      size="sm"
                      variant={form.scheme === s ? "default" : "outline"}
                      className="-ml-px first:ml-0"
                      onClick={() => set("scheme", s)}
                    >
                      {s}
                    </Button>
                  ))}
                </div>
              </div>
            )}

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="monitor-interval">Interval (seconds)</Label>
              <Input
                id="monitor-interval"
                type="number"
                min={10}
                max={86400}
                value={form.interval}
                onChange={(e) => set("interval", e.target.value)}
                placeholder="60"
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="monitor-timeout">Timeout (seconds)</Label>
              <Input
                id="monitor-timeout"
                type="number"
                min={1}
                max={60}
                value={form.timeout}
                onChange={(e) => set("timeout", e.target.value)}
                placeholder="5"
              />
            </div>
            <div className="flex min-w-0 flex-col gap-1.5 sm:col-span-2">
              <Label htmlFor="monitor-tags">Tags</Label>
              <Input
                id="monitor-tags"
                value={form.tags}
                onChange={(e) => set("tags", e.target.value)}
                placeholder="prod, hetzner (optional)"
              />
            </div>
            {isHTTP && (
              <div className="flex items-end gap-2 pb-1">
                <input
                  id="monitor-insecure"
                  type="checkbox"
                  checked={form.insecure}
                  onChange={(e) => set("insecure", e.target.checked)}
                  className="size-3.5 accent-primary"
                />
                <Label htmlFor="monitor-insecure">Skip TLS verify</Label>
              </div>
            )}
          </div>

          {error && <p className="text-xs text-destructive">{error}</p>}

          <div className="flex items-center gap-2">
            <Button
              type="submit"
              disabled={busy || !form.name.trim() || !form.target.trim()}
            >
              {busy ? "Saving…" : initial ? "Save changes" : "Create monitor"}
            </Button>
            <Button type="button" variant="outline" onClick={onCancel}>
              Cancel
            </Button>
          </div>
        </form>
      </CardContent>
    </Card>
  )
}
