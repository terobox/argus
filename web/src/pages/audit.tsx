import { useCallback, useEffect, useMemo, useState } from "react"
import type { ReactNode } from "react"
import {
  CircleHelp,
  Laptop,
  LogOut,
  RefreshCw,
  Search,
  Smartphone,
  Tablet,
  Terminal,
  X,
} from "lucide-react"
import { Button, buttonVariants } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Card, CardContent } from "@/components/ui/card"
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
  api,
  type AuditEntry,
  type DeviceInfo,
  type SessionInfo,
} from "@/lib/api"
import { formatDateTime, formatTimestamp, timeAgo } from "@/lib/format"
import { cn } from "@/lib/utils"

type Tab = "activity" | "sessions"
type Category = "all" | "auth" | "nodes" | "monitors" | "other"

// Human wording for the server's "<area>.<verb>" action codes. Unknown codes
// (from a newer server) fall back to the raw code, so nothing is ever hidden.
const ACTION_LABEL: Record<string, string> = {
  "auth.login": "Signed in",
  "auth.logout": "Signed out",
  "auth.setup": "First-run setup",
  "auth.password_change": "Changed password",
  "node.create": "Added node",
  "node.rotate_token": "Regenerated node token",
  "node.delete": "Deleted node",
  "monitor.create": "Created monitor",
  "monitor.update": "Edited monitor",
  "monitor.delete": "Deleted monitor",
  "monitor.restore": "Restored monitor",
  "monitor.check": "Ran monitor check",
  "alert.test": "Sent test notification",
  "session.revoke": "Signed out a session",
  "session.revoke_others": "Signed out other sessions",
}

// Actions that remove something or cut access: worth a second look when
// scanning the log, so they get an amber marker.
const SENSITIVE = new Set([
  "auth.password_change",
  "node.delete",
  "node.rotate_token",
  "monitor.delete",
  "session.revoke",
  "session.revoke_others",
])

function actionLabel(e: AuditEntry): string {
  if (e.action === "auth.login" && !e.ok) return "Failed sign-in"
  return ACTION_LABEL[e.action] ?? e.action
}

function categoryOf(action: string): Category {
  const area = action.split(".")[0]
  if (area === "auth") return "auth"
  if (area === "node") return "nodes"
  if (area === "monitor") return "monitors"
  return "other"
}

function dotClass(e: AuditEntry): string {
  if (!e.ok) return "bg-red-500"
  if (SENSITIVE.has(e.action)) return "bg-amber-500"
  return "bg-muted-foreground/60"
}

function deviceKey(e: AuditEntry): string {
  return `${e.device.label}\u0000${e.ip}`
}

type ConfirmAction = {
  title: string
  description: string
  confirmLabel: string
  onConfirm: () => void
}

export function AuditPage() {
  const [tab, setTab] = useState<Tab>("activity")
  const [entries, setEntries] = useState<AuditEntry[] | null>(null)
  const [nextBefore, setNextBefore] = useState(0)
  const [sessions, setSessions] = useState<SessionInfo[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  const [confirm, setConfirm] = useState<ConfirmAction | null>(null)

  const [category, setCategory] = useState<Category>("all")
  const [failedOnly, setFailedOnly] = useState(false)
  const [device, setDevice] = useState("all")
  const [query, setQuery] = useState("")

  const loadActivity = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const page = await api.listAudit()
      setEntries(page.entries)
      setNextBefore(page.next_before)
    } catch {
      setError("Could not load the audit log")
      setEntries((prev) => prev ?? [])
    } finally {
      setLoading(false)
    }
  }, [])

  const loadSessions = useCallback(async () => {
    try {
      setSessions(await api.listSessions())
    } catch {
      setError("Could not load sessions")
      setSessions((prev) => prev ?? [])
    }
  }, [])

  const refresh = useCallback(() => {
    void loadActivity()
    void loadSessions()
  }, [loadActivity, loadSessions])

  // First load. It sets state only from the promise callbacks (never
  // synchronously in the effect body); refresh() is for user-driven reloads.
  useEffect(() => {
    let cancelled = false
    api
      .listAudit()
      .then((page) => {
        if (cancelled) return
        setEntries(page.entries)
        setNextBefore(page.next_before)
      })
      .catch(() => {
        if (cancelled) return
        setError("Could not load the audit log")
        setEntries([])
      })
    api
      .listSessions()
      .then((list) => {
        if (!cancelled) setSessions(list)
      })
      .catch(() => {
        if (cancelled) return
        setError("Could not load sessions")
        setSessions([])
      })
    return () => {
      cancelled = true
    }
  }, [])

  const loadMore = async () => {
    if (!nextBefore) return
    setLoading(true)
    try {
      const page = await api.listAudit(nextBefore)
      // New rows may have been added since the first page; ids are unique, so
      // appending older rows never duplicates anything already shown.
      setEntries((prev) => [...(prev ?? []), ...page.entries])
      setNextBefore(page.next_before)
    } catch {
      setError("Could not load more entries")
    } finally {
      setLoading(false)
    }
  }

  const revoke = (s: SessionInfo) => {
    setConfirm({
      title: "Sign out this session?",
      description: `${s.device.label} from ${s.ip || "an unknown address"} will be signed out immediately.`,
      confirmLabel: "Sign out",
      onConfirm: async () => {
        try {
          await api.revokeSession(s.id)
        } catch {
          setError("Could not sign out that session")
        }
        refresh()
      },
    })
  }

  const revokeOthers = () => {
    setConfirm({
      title: "Sign out all other sessions?",
      description:
        "Every device except this one is signed out immediately. Use this if you suspect someone else has access, then change the admin password.",
      confirmLabel: "Sign out others",
      onConfirm: async () => {
        try {
          await api.revokeOtherSessions()
        } catch {
          setError("Could not sign out the other sessions")
        }
        refresh()
      },
    })
  }

  // Distinct devices (label + address) seen in the loaded entries, for the
  // device filter. Counting them also makes an unexpected newcomer stand out.
  const devices = useMemo(() => {
    const m = new Map<string, { label: string; ip: string; count: number }>()
    for (const e of entries ?? []) {
      const k = deviceKey(e)
      const cur = m.get(k)
      if (cur) cur.count++
      else m.set(k, { label: e.device.label, ip: e.ip, count: 1 })
    }
    return [...m.entries()].map(([key, v]) => ({ key, ...v }))
  }, [entries])

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    return (entries ?? []).filter((e) => {
      if (category !== "all" && categoryOf(e.action) !== category) return false
      if (failedOnly && e.ok) return false
      if (device !== "all" && deviceKey(e) !== device) return false
      if (!q) return true
      return [
        e.actor,
        actionLabel(e),
        e.action,
        e.target,
        e.detail,
        e.ip,
        e.device.label,
      ].some((v) => v.toLowerCase().includes(q))
    })
  }, [entries, category, failedOnly, device, query])

  const filtersActive =
    category !== "all" || failedOnly || device !== "all" || query !== ""
  const clearFilters = () => {
    setCategory("all")
    setFailedOnly(false)
    setDevice("all")
    setQuery("")
  }

  return (
    <div className="flex flex-col gap-4">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold">Audit</h1>
          <p className="text-sm text-muted-foreground">
            Admin sign-ins and changes, with the device each one came from.
          </p>
        </div>
        <Button
          variant="outline"
          size="sm"
          onClick={refresh}
          disabled={loading}
        >
          <RefreshCw className={cn(loading && "animate-spin")} />
          Refresh
        </Button>
      </header>

      <div className="flex gap-1.5" role="group" aria-label="Audit views">
        <Pill active={tab === "activity"} onClick={() => setTab("activity")}>
          Activity
        </Pill>
        <Pill active={tab === "sessions"} onClick={() => setTab("sessions")}>
          Sessions{sessions ? ` · ${sessions.length}` : ""}
        </Pill>
      </div>

      {error && <p className="text-xs text-destructive">{error}</p>}

      {tab === "activity" ? (
        <>
          <div className="flex flex-wrap items-center gap-1.5">
            {(
              [
                ["all", "All"],
                ["auth", "Sign-ins"],
                ["nodes", "Nodes"],
                ["monitors", "Monitors"],
                ["other", "Other"],
              ] as const
            ).map(([key, label]) => (
              <Pill
                key={key}
                active={category === key}
                onClick={() => setCategory(key)}
              >
                {label}
              </Pill>
            ))}
            <span className="mx-1 h-4 w-px bg-border" aria-hidden />
            <Pill active={failedOnly} onClick={() => setFailedOnly((v) => !v)}>
              Failed only
            </Pill>
            <select
              value={device}
              onChange={(e) => setDevice(e.target.value)}
              aria-label="Filter by device"
              className="h-7 max-w-56 rounded-none border border-input bg-transparent px-2 text-xs outline-none focus-visible:border-ring focus-visible:ring-1 focus-visible:ring-ring/50 dark:bg-input/30"
            >
              <option value="all">All devices ({devices.length})</option>
              {devices.map((d) => (
                <option key={d.key} value={d.key}>
                  {d.label} · {d.ip || "unknown IP"} ({d.count})
                </option>
              ))}
            </select>
            <div className="relative ml-auto w-full sm:w-56">
              <Search className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder="Search user, target, IP…"
                aria-label="Search audit log"
                className="h-7 pr-7 pl-7"
              />
              {query && (
                <button
                  type="button"
                  onClick={() => setQuery("")}
                  aria-label="Clear search"
                  className="absolute top-1/2 right-1 -translate-y-1/2 p-0.5 text-muted-foreground transition-colors hover:text-foreground"
                >
                  <X className="size-3.5" />
                </button>
              )}
            </div>
          </div>

          {entries === null ? (
            <p className="text-sm text-muted-foreground">Loading…</p>
          ) : filtered.length === 0 ? (
            <Card>
              <CardContent className="flex flex-col items-center gap-2 py-8 text-sm text-muted-foreground">
                {entries.length === 0
                  ? "No activity recorded yet."
                  : "No entries match the current filters."}
                {filtersActive && entries.length > 0 && (
                  <Button variant="outline" size="sm" onClick={clearFilters}>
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
                      <th className="px-3 py-2 font-medium">Time</th>
                      <th className="px-3 py-2 font-medium">Who</th>
                      <th className="px-3 py-2 font-medium">Action</th>
                      <th className="px-3 py-2 font-medium">Device</th>
                    </tr>
                  </thead>
                  <tbody>
                    {filtered.map((e) => (
                      <tr
                        key={e.id}
                        className="border-b border-border/50 align-top last:border-0"
                      >
                        <td className="px-3 py-2 whitespace-nowrap">
                          <span className="block font-mono text-xs">
                            {formatTimestamp(e.ts)}
                          </span>
                          <span className="block text-[11px] text-muted-foreground">
                            {timeAgo(e.ts)}
                          </span>
                        </td>
                        <td className="px-3 py-2 text-xs">{e.actor || "—"}</td>
                        <td className="px-3 py-2">
                          <ActionCell entry={e} />
                        </td>
                        <td className="px-3 py-2">
                          <DeviceCell
                            device={e.device}
                            ip={e.ip}
                            current={e.current}
                          />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>

              <ul className="flex flex-col gap-2 md:hidden">
                {filtered.map((e) => (
                  <li
                    key={e.id}
                    className="flex flex-col gap-1.5 rounded-none border border-border p-3"
                  >
                    <div className="flex items-baseline justify-between gap-2">
                      <span className="text-xs font-medium">
                        {e.actor || "—"}
                      </span>
                      <span className="font-mono text-[11px] text-muted-foreground">
                        {formatTimestamp(e.ts)}
                      </span>
                    </div>
                    <ActionCell entry={e} />
                    <DeviceCell
                      device={e.device}
                      ip={e.ip}
                      current={e.current}
                    />
                  </li>
                ))}
              </ul>

              {nextBefore > 0 && (
                <div className="flex justify-center">
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={loadMore}
                    disabled={loading}
                  >
                    {loading ? "Loading…" : "Load older entries"}
                  </Button>
                </div>
              )}
            </>
          )}
        </>
      ) : (
        <SessionsTab
          sessions={sessions}
          onRevoke={revoke}
          onRevokeOthers={revokeOthers}
        />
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
              className={buttonVariants({ variant: "destructive" })}
            >
              {confirm?.confirmLabel}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  )
}

function SessionsTab({
  sessions,
  onRevoke,
  onRevokeOthers,
}: {
  sessions: SessionInfo[] | null
  onRevoke: (s: SessionInfo) => void
  onRevokeOthers: () => void
}) {
  if (sessions === null) {
    return <p className="text-sm text-muted-foreground">Loading…</p>
  }
  const others = sessions.filter((s) => !s.current).length
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-xs text-muted-foreground">
          {sessions.length} active session{sessions.length === 1 ? "" : "s"}.
          Sessions last until they expire or are signed out.
        </p>
        <Button
          variant="outline"
          size="sm"
          onClick={onRevokeOthers}
          disabled={others === 0}
        >
          <LogOut />
          Sign out all other sessions
        </Button>
      </div>
      <Card>
        <CardContent className="px-0">
          {sessions.length === 0 ? (
            <p className="px-6 text-sm text-muted-foreground">
              No active sessions.
            </p>
          ) : (
            <ul>
              {sessions.map((s) => (
                <li
                  key={s.id}
                  className="flex flex-wrap items-center gap-3 border-b border-border/50 px-6 py-3 last:border-0"
                >
                  <div className="min-w-0 flex-1">
                    <DeviceCell
                      device={s.device}
                      ip={s.ip}
                      current={s.current}
                      currentLabel="This device"
                    />
                    <p className="mt-1 pl-6 text-[11px] text-muted-foreground">
                      {s.username} · signed in {formatDateTime(s.created_at)} (
                      {timeAgo(s.created_at)}) · expires{" "}
                      {formatDateTime(s.expires_at)}
                    </p>
                  </div>
                  {!s.current && (
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => onRevoke(s)}
                    >
                      Sign out
                    </Button>
                  )}
                </li>
              ))}
            </ul>
          )}
        </CardContent>
      </Card>
    </div>
  )
}

function ActionCell({ entry: e }: { entry: AuditEntry }) {
  return (
    <div className="min-w-0">
      <span className="flex items-center gap-1.5">
        <span
          className={cn("size-1.5 shrink-0 rounded-full", dotClass(e))}
          aria-hidden
        />
        <span
          className={cn(
            "text-sm font-medium",
            !e.ok && "text-red-600 dark:text-red-400"
          )}
        >
          {actionLabel(e)}
        </span>
        {!e.ok && (
          <span className="text-[11px] text-red-600 dark:text-red-400">
            failed
          </span>
        )}
      </span>
      {e.target && (
        <span
          className="block max-w-96 truncate text-xs text-muted-foreground"
          title={e.target}
        >
          {e.target}
        </span>
      )}
      {e.detail && (
        <span
          className="block max-w-96 truncate font-mono text-[11px] text-muted-foreground"
          title={e.detail}
        >
          {e.detail}
        </span>
      )}
    </div>
  )
}

function DeviceIcon({ kind }: { kind: DeviceInfo["kind"] }) {
  const cls = "size-4 shrink-0 text-muted-foreground"
  switch (kind) {
    case "mobile":
      return <Smartphone className={cls} aria-hidden />
    case "tablet":
      return <Tablet className={cls} aria-hidden />
    case "script":
      return <Terminal className={cls} aria-hidden />
    case "desktop":
      return <Laptop className={cls} aria-hidden />
    default:
      return <CircleHelp className={cls} aria-hidden />
  }
}

function DeviceCell({
  device,
  ip,
  current,
  currentLabel = "this session",
}: {
  device: DeviceInfo
  ip: string
  current: boolean
  currentLabel?: string
}) {
  return (
    <div className="flex min-w-0 items-center gap-2">
      <DeviceIcon kind={device.kind} />
      <div className="min-w-0">
        <span className="flex flex-wrap items-center gap-1.5 text-xs">
          <span className="truncate">{device.label}</span>
          {device.kind === "script" && (
            <span className="rounded-full border border-amber-500/50 px-1.5 text-[10px] text-amber-600 dark:text-amber-400">
              not a browser
            </span>
          )}
          {current && (
            <span className="rounded-full border border-primary/40 px-1.5 text-[10px] text-primary">
              {currentLabel}
            </span>
          )}
        </span>
        <span className="block font-mono text-[11px] text-muted-foreground">
          {ip || "unknown IP"}
        </span>
      </div>
    </div>
  )
}

function Pill({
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
      aria-pressed={active}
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
