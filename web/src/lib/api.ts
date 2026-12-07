// Typed client for the argus admin API. Auth is cookie-based; mutating
// requests also attach the CSRF token returned by login via X-CSRF-Token.
export const CSRF_HEADER = "X-CSRF-Token"

let csrfToken: string | null = null

export function setCsrf(token: string | null): void {
  csrfToken = token
}

export class UnauthorizedError extends Error {
  constructor() {
    super("unauthorized")
    this.name = "UnauthorizedError"
  }
}

export class ApiError extends Error {
  status: number
  detail?: string
  constructor(status: number, detail?: string) {
    super(detail || `request failed (${status})`)
    this.name = "ApiError"
    this.status = status
    this.detail = detail
  }
}

// --- Wire types (mirror pkg/metrics and server/internal/api JSON). ---

export interface HostInfo {
  hostname: string
  os: string
  kernel: string
  arch: string
  cpu_model: string
  cpu_cores: number
  mem_total: number
  public_ip?: string
  agent_version: string
}

export interface NodeSummary {
  node_id: string
  hostname: string
  agent_version: string
  first_seen: number
  last_seen: number
  cpu_cores: number
  tags: string[]
  // monthly_cost is the optional per-node monthly fee; absent or null when unset.
  monthly_cost?: number | null
}

export interface NodeDetail {
  node_id: string
  first_seen: number
  last_seen: number
  host_info?: HostInfo
  tags?: string[]
  latest_sample?: Sample
}

export interface SeriesPoint {
  ts: number
  cpu: number
  cpu_peak: number
  load1: number
  load5: number
  load15: number
  mem_total: number
  mem_avail: number
  mem_used: number
  swap_total: number
  swap_used: number
  net_rx_rate: number
  net_tx_rate: number
  disk_read_rate: number
  disk_write_rate: number
  disk_total?: number
  disk_used?: number
  logged_users?: number
}

export interface SeriesResponse {
  resolution: string
  points: SeriesPoint[]
}

export interface Sample {
  ts: number
  cpu: { used_percent: number }
  load: { load1: number; load5: number; load15: number }
  mem: { total_bytes: number; available_bytes: number; used_bytes: number }
  swap: { total_bytes: number; used_bytes: number }
  net: { rx_bytes: number; tx_bytes: number }
  disk_io: { read_bytes: number; write_bytes: number }
  disk_cap?: { total_bytes: number; used_bytes: number }
  logged_users?: number
}

interface MeResponse {
  username: string
  csrf_token: string
}

interface LoginResponse {
  csrf_token: string
}

export interface SetupStatus {
  setup_required: boolean
}

export interface SetupResponse {
  username: string
  csrf_token: string
}

export interface CreateNodeResponse {
  node_id: string
  token: string
}

// --- Availability monitors (mirror server/api/monitors.go). ---

export type MonitorKind = "icmp" | "http" | "tcp"

export interface Monitor {
  id: number
  name: string
  kind: MonitorKind
  target: string
  port: number
  scheme: string
  path: string
  expected_status: number
  insecure_tls: boolean
  interval_seconds: number
  timeout_seconds: number
  enabled: boolean
  tags: string[]
  last_checked: number
  last_ok: boolean
  last_latency_ms?: number
  last_status_code?: number
  last_error_kind?: string
  last_error?: string
  fail_streak: number
  down: boolean
  down_since?: number
  created_at: number
  updated_at: number
  // deleted_at is set only for monitors on the deleted list.
  deleted_at?: number
}

// MonitorInput is the create/update body. PATCH replaces the whole monitor.
export interface MonitorInput {
  name: string
  kind: MonitorKind
  target: string
  port?: number
  scheme?: string
  path?: string
  expected_status?: number
  insecure_tls?: boolean
  interval_seconds?: number
  timeout_seconds?: number
  enabled?: boolean
  tags?: string[]
}

export interface MonitorCheck {
  monitor: Monitor
  ok: boolean
  ts: number
  latency_ms?: number
  status_code?: number
  error_kind?: string
  error?: string
}

export interface MonitorPoint {
  ts: number
  count: number
  ok_count: number
  ok_ratio: number
  avg_latency_ms?: number
  max_latency_ms?: number
}

export interface MonitorResults {
  from: number
  to: number
  bucket_seconds: number
  points: MonitorPoint[]
}

export interface MonitorIncident {
  started_at: number
  ended_at?: number
  error_kind?: string
  error?: string
}

export interface MonitorSummary {
  from: number
  to: number
  total: number
  ok: number
  has_data: boolean
  uptime_percent: number
  avg_latency_ms?: number
  p95_latency_ms?: number
  incidents: MonitorIncident[]
}

export interface MonitorCheckRow {
  ts: number
  ok: boolean
  latency_ms?: number
  status_code?: number
  error_kind?: string
  error?: string
}

// --- Audit log and sessions (mirror server/api/audit.go). ---

export type DeviceKind = "desktop" | "mobile" | "tablet" | "script" | "unknown"

// DeviceInfo is the server's summary of a User-Agent, e.g. "Chrome 157 · macOS".
export interface DeviceInfo {
  label: string
  browser: string
  os: string
  kind: DeviceKind
}

export interface AuditEntry {
  id: number
  ts: number
  actor: string
  action: string
  target: string
  detail: string
  ok: boolean
  ip: string
  device: DeviceInfo
  session_id: string
  // current is true when the entry came from the session viewing the log.
  current: boolean
}

export interface AuditPage {
  entries: AuditEntry[]
  // next_before is the cursor for the next (older) page; 0 when exhausted.
  next_before: number
}

export interface SessionInfo {
  id: string
  username: string
  ip: string
  device: DeviceInfo
  created_at: number
  expires_at: number
  current: boolean
}

// refreshCsrf fetches a fresh CSRF token from /me. Deduplicates concurrent
// calls so only one round-trip is in flight at a time.
let _csrfRefresh: Promise<void> | null = null
async function refreshCsrf(): Promise<void> {
  if (_csrfRefresh) return _csrfRefresh
  _csrfRefresh = (async () => {
    try {
      const res = await fetch("/api/v1/auth/me", { credentials: "same-origin" })
      if (res.ok) {
        const data: MeResponse = await res.json()
        if (data?.csrf_token) csrfToken = data.csrf_token
      }
    } finally {
      _csrfRefresh = null
    }
  })()
  return _csrfRefresh
}

async function request<T>(
  path: string,
  init: { method?: string; body?: unknown } = {},
  _retry = true
): Promise<T> {
  const method = init.method ?? "GET"
  const headers: Record<string, string> = {}
  let body: string | undefined
  if (init.body !== undefined) {
    headers["Content-Type"] = "application/json"
    body = JSON.stringify(init.body)
  }
  if (method !== "GET" && csrfToken) {
    headers[CSRF_HEADER] = csrfToken
  }

  const res = await fetch(path, {
    method,
    headers,
    body,
    credentials: "same-origin",
  })

  if (res.status === 204) return undefined as T
  if (res.status === 401) throw new UnauthorizedError()

  // On CSRF rejection: refresh the token from /me and retry exactly once.
  // This handles the case where the in-memory token is stale (e.g. after a
  // server restart that rotated sessions) without forcing the user to log out.
  if (res.status === 403 && _retry) {
    await refreshCsrf()
    return request(path, init, false)
  }

  const data = await res.text()
  let parsed: unknown
  if (data) {
    try {
      parsed = JSON.parse(data)
    } catch {
      parsed = undefined
    }
  }
  if (!res.ok) {
    // The server's error bodies are plain text and often explain exactly which
    // field is invalid, so surface them instead of a bare status code.
    throw new ApiError(
      res.status,
      parsed ? undefined : data.trim() || undefined
    )
  }
  return parsed as T
}

export const api = {
  setupStatus: () => request<SetupStatus>("/api/v1/setup/status"),
  setup: (username: string, password: string) =>
    request<SetupResponse>("/api/v1/setup", {
      method: "POST",
      body: { username, password },
    }),
  login: (username: string, password: string) =>
    request<LoginResponse>("/api/v1/auth/login", {
      method: "POST",
      body: { username, password },
    }),
  logout: () => request<void>("/api/v1/auth/logout", { method: "POST" }),
  me: () => request<MeResponse>("/api/v1/auth/me"),
  listNodes: () => request<NodeSummary[]>("/api/v1/nodes"),
  getNode: (id: string) =>
    request<NodeDetail>(`/api/v1/nodes/${encodeURIComponent(id)}`),
  createNode: (nodeId: string, tags: string[] = []) =>
    request<CreateNodeResponse>("/api/v1/nodes", {
      method: "POST",
      body: { node_id: nodeId, tags },
    }),
  // rotateNodeToken issues a fresh token for an existing node and returns it
  // once. The previous token stops working immediately, so the agent must be
  // reinstalled with the new install command.
  rotateNodeToken: (nodeId: string) =>
    request<CreateNodeResponse>(
      `/api/v1/nodes/${encodeURIComponent(nodeId)}/token`,
      { method: "POST" }
    ),
  deleteNode: (nodeId: string) =>
    request<void>("/api/v1/nodes", {
      method: "DELETE",
      body: { node_id: nodeId },
    }),
  // updateNodeCost sets (or clears, with null) a node's optional monthly fee.
  updateNodeCost: (nodeId: string, monthlyCost: number | null) =>
    request<void>(`/api/v1/nodes/${encodeURIComponent(nodeId)}`, {
      method: "PATCH",
      body: { monthly_cost: monthlyCost },
    }),
  series: (id: string, from: number, to: number) =>
    request<SeriesResponse>(
      `/api/v1/nodes/${encodeURIComponent(id)}/series?from=${from}&to=${to}`
    ),

  // Availability monitors.
  // listMonitors returns live monitors, or the soft-deleted ones when
  // deleted is true.
  listMonitors: (deleted = false) =>
    request<Monitor[]>(`/api/v1/monitors${deleted ? "?deleted=1" : ""}`),
  restoreMonitor: (id: number) =>
    request<Monitor>(`/api/v1/monitors/${id}/restore`, { method: "POST" }),
  getMonitor: (id: number) => request<Monitor>(`/api/v1/monitors/${id}`),
  createMonitor: (input: MonitorInput) =>
    request<Monitor>("/api/v1/monitors", { method: "POST", body: input }),
  updateMonitor: (id: number, input: MonitorInput) =>
    request<Monitor>(`/api/v1/monitors/${id}`, {
      method: "PATCH",
      body: input,
    }),
  deleteMonitor: (id: number) =>
    request<void>(`/api/v1/monitors/${id}`, { method: "DELETE" }),
  checkMonitor: (id: number) =>
    request<MonitorCheck>(`/api/v1/monitors/${id}/check`, { method: "POST" }),
  monitorResults: (id: number, from: number, to: number) =>
    request<MonitorResults>(
      `/api/v1/monitors/${id}/results?from=${from}&to=${to}`
    ),
  monitorChecks: (id: number, limit = 50) =>
    request<MonitorCheckRow[]>(`/api/v1/monitors/${id}/checks?limit=${limit}`),
  monitorSummary: (id: number, from: number, to: number) =>
    request<MonitorSummary>(
      `/api/v1/monitors/${id}/summary?from=${from}&to=${to}`
    ),

  // Notifications.
  testNotification: () =>
    request<{ sent: boolean }>("/api/v1/alerts/test", { method: "POST" }),

  // changePassword changes the signed-in admin's password. The server signs out
  // every other session and reports how many.
  changePassword: (currentPassword: string, newPassword: string) =>
    request<{ revoked_sessions: number }>("/api/v1/auth/password", {
      method: "POST",
      body: { current_password: currentPassword, new_password: newPassword },
    }),

  // Audit log and sessions.
  listAudit: (before = 0, limit = 100) =>
    request<AuditPage>(
      `/api/v1/audit?limit=${limit}${before > 0 ? `&before=${before}` : ""}`
    ),
  listSessions: () => request<SessionInfo[]>("/api/v1/sessions"),
  revokeSession: (id: string) =>
    request<void>(`/api/v1/sessions/${encodeURIComponent(id)}`, {
      method: "DELETE",
    }),
  revokeOtherSessions: () =>
    request<{ revoked: number }>("/api/v1/sessions", { method: "DELETE" }),
}
