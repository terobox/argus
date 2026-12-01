# Availability Monitors

Availability monitors answer "is this IP, host, or URL reachable?" They are a
standalone module: the server probes targets on its own schedule and stores the
results in dedicated tables. The agent protocol, sample storage, and node
dashboard are not involved.

## Check types

| Kind | What it does | Required fields | Success |
| --- | --- | --- | --- |
| `icmp` | Sends one ICMPv4 echo request from the server | `target` (IP or hostname) | Any echo reply from the target |
| `tcp` | Opens a TCP connection | `target`, `port` | Connection established |
| `http` | `GET` request | `target`, optional `port`, `scheme`, `path`, `expected_status` | Status matches `expected_status` |

An HTTP monitor with `expected_status: 0` accepts any `2xx`/`3xx`. The server
follows at most five redirects and reads only the first 4 KiB of the body.

Failures are classified so the UI can explain *why* a target is down:
`dns`, `timeout`, `refused`, `unreachable`, `reset`, `tls`, `http_status`,
`redirect`, `permission`, `invalid`, `blocked`, `unknown`.

## Allowed targets (SSRF protection)

A monitor makes the **server** connect to its target, so without a rule anyone
who can create a monitor could use argus-server to scan the network it sits in
(its own loopback services, a database on a private IP, the cloud metadata
address). Probes may therefore only reach **public** addresses. These are
refused:

| Range | What it is |
| --- | --- |
| `127.0.0.0/8`, `::1` | Loopback |
| `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7` | Private networks |
| `100.64.0.0/10` | Carrier-grade NAT, also used by Tailscale |
| `169.254.0.0/16`, `fe80::/10` | Link-local (includes `169.254.169.254`) |
| `0.0.0.0/8`, `::`, multicast, `240.0.0.0/4` | Unspecified (reaches the local host), non-unicast, reserved |

IPv4 hidden inside IPv6 (`::ffff:127.0.0.1`, NAT64 `64:ff9b::/96`, 6to4
`2002::/16`) is judged as the IPv4 address it carries.

It is enforced in two places, because each covers a gap in the other:

1. **On create, update and restore** the target is resolved to *every* A and AAAA
   record and the request is rejected (`400`) if any one is non-public, with the
   offending address in the message. A refused attempt is recorded in the
   [audit log](audit.md). A name that does not resolve at all is accepted, since
   monitoring a host that is down is legitimate.
2. **On every probe**, at dial time, on the address actually being connected to.
   This stops DNS rebinding (a name that was public when saved and later points
   at `127.0.0.1`), HTTP redirects to internal URLs, and monitors saved before
   this rule existed — those keep running but now report `blocked`.

HTTP probes also no longer honour `HTTP_PROXY`/`HTTPS_PROXY`: a proxy would hide
the real destination from the dial-time check, and a probe is meant to test
direct reachability anyway.

To monitor something on a private network, run an agent there instead of
probing it from the server.

## Scheduling and state

Each monitor has its own interval (10–86400s) and timeout (1–60s, must be less
than the interval). Probes run under a global concurrency cap so a large monitor
list cannot starve the server.

The dashboard shows a derived status:

| Status | Meaning |
| --- | --- |
| Pending | Enabled, but no probe has completed yet |
| Up | Newest probe succeeded |
| Degraded | Newest probe failed, but fewer than `failure_threshold` in a row |
| Down | `failure_threshold` consecutive failures |
| Paused | `enabled: false`; no probes run |

`failure_threshold` (default 3) prevents a single packet loss from flapping the
dashboard or sending a notification. When a monitor becomes down the server
opens an incident (`down_since`); the first success closes it. A manual "Check
now" goes through exactly the same code path, so it cannot double-open an
incident or emit a duplicate notification.

Results are recorded with their latency (successful probes) and HTTP status
code (HTTP probes). The monitor row also caches the latest result, so the list
view renders without touching the history tables.

## History and retention

Three tables back the feature: `monitors` (configuration + cached state),
`monitor_results` (one row per probe), and `monitor_incidents` (down intervals).
Deleting a monitor is a **soft delete**: it stops being probed and moves to the
*Deleted* tab, keeping its configuration, results and incidents. **Restore**
brings it back (the target is re-checked against the rule above). History is
still aged out by `monitor.retention` like any other.

Raw results and closed incidents are deleted after `monitor.retention`
(default 720h = 30 days). An incident that is still open is never aged out: it
describes the current outage and is closed (then aged out) on recovery.

The detail page requests an aggregated series. The server picks a bucket size
from the requested window so a 30-day chart stays at a few hundred points:

| Window | Bucket |
| --- | --- |
| ≤ 6h | raw probes |
| ≤ 24h | 5 minutes |
| ≤ 7d | 1 hour |
| 30d | 6 hours |

Each point carries the probe count, success count, ratio, and average/maximum
latency of successful probes. Uptime and p95 latency in the summary cards are
computed in SQL over the same window.

## Configuration

The monitors themselves are created and edited in the UI; the config file only
sets the runner's defaults and limits (see `server/config.example.yaml`):

```yaml
monitor:
  enabled: true
  default_interval: 60s
  default_timeout: 5s
  failure_threshold: 3
  max_concurrency: 8
  retention: 720h
  notify: false
  notify_cooldown: 1h
  notify_cooldown_max: 6h
```

Setting `enabled: false` stops all probing. The CRUD routes still work and
manual checks return 503, which is useful for keeping definitions while
pausing the scheduler.

## Notifications

When `monitor.notify: true` **and** `alert.enabled: true`, down/recovery
notifications go to every channel configured under `alert` (ntfy at
`alert.webhook_url` and/or Discord at `alert.discord_webhook_url`). The first
failure past the threshold is sent immediately at high priority; recovery is
always sent immediately at normal priority.

While a monitor stays down, reminders use an exponential backoff rooted at
`monitor.notify_cooldown` and capped at `monitor.notify_cooldown_max`: after the
initial alert, reminders go out at 1h, 2h, 4h, 6h, 6h, ... with the defaults.
The reminder counter is anchored at the incident start, so a server restart
continues the schedule instead of starting a burst. If alerting is disabled,
monitor notifications are silent — the monitor rows and history are unaffected.

See [notifications](notifications.md) for the complete trigger table and
delivery policy.

## ICMP permissions

ICMP uses a raw socket. On Linux this needs `CAP_NET_RAW`; the shipped systemd
unit grants it:

```ini
AmbientCapabilities=CAP_NET_RAW
```

`AmbientCapabilities` is compatible with the unit's `NoNewPrivileges=true`.
Without the capability an ICMP monitor fails with a `permission` error and an
actionable message; use a TCP or HTTP check instead, or grant the capability and
restart the service. ICMP is IPv4-only (hostnames are resolved to an A record).

## API

All routes require an admin session; mutations also require `X-CSRF-Token`.

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/api/v1/monitors` | List monitors with cached state |
| `POST` | `/api/v1/monitors` | Create a monitor |
| `GET` | `/api/v1/monitors/{id}` | One monitor |
| `PATCH` | `/api/v1/monitors/{id}` | Replace configuration (state preserved) |
| `GET` | `/api/v1/monitors?deleted=1` | List soft-deleted monitors |
| `DELETE` | `/api/v1/monitors/{id}` | Soft-delete a monitor (history kept) |
| `POST` | `/api/v1/monitors/{id}/restore` | Restore a deleted monitor |
| `POST` | `/api/v1/monitors/{id}/check` | Probe now |
| `GET` | `/api/v1/monitors/{id}/results?from=&to=` | Bucketed latency/availability series |
| `GET` | `/api/v1/monitors/{id}/checks?limit=` | Newest raw probes |
| `GET` | `/api/v1/monitors/{id}/summary?from=&to=` | Uptime, latency stats, incidents |

Live probe results are pushed over the existing SSE stream as `monitor` events
(`/api/v1/stream`), so the list and detail pages update without polling.

## Notes and limits

- Probes originate from the **server**, not from the monitored hosts. A target
  that blocks the server's egress IP can look down even if it is healthy.
- HTTP probes do not send a request body and do not inspect the response body;
  use `expected_status` to assert success.
- TLS verification is on unless a monitor opts out (`insecure_tls: true`).
- Editing a monitor does not reset its cached state or history; changing the
  target simply applies from the next probe.
