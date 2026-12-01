# Notifications

Argus sends alerts to one or both of two channels:

| Channel | Config key | Format |
| --- | --- | --- |
| ntfy | `alert.webhook_url` | ntfy publish request (Title / Priority / Tags headers, body text) |
| Discord | `alert.discord_webhook_url` | Channel webhook with one embed per message |

Both can be enabled at once; every message is delivered to each configured
channel independently, so a failing channel does not suppress the other.

## Discord setup

1. Open the target channel → **Edit Channel** → **Integrations** → **Webhooks**
   → **New Webhook**.
2. Copy the webhook URL, which looks like
   `https://discord.com/api/webhooks/<id>/<token>`.
3. Put it in the server config and restart:

```yaml
alert:
  enabled: true
  discord_webhook_url: "https://discord.com/api/webhooks/ID/TOKEN"
```

The bot name shown in the channel is `argus`. Messages contain no mentionable
text: `allowed_mentions` is emptied, so a node or monitor named `@everyone`
cannot ping anyone.

ntfy setup is unchanged: point `alert.webhook_url` at a topic, e.g.
`https://ntfy.sh/my-argus`.

### Testing the configuration

**Settings → Notifications → Send test notification** sends one normal-priority
message through every configured channel. It calls
`POST /api/v1/alerts/test` (admin session + `X-CSRF-Token`) and works even while
`alert.enabled` is `false`, as long as at least one URL is set — so a webhook
can be verified before turning alerts on.

The route answers `409` when no channel is configured, `502` with the channel's
error when delivery fails, and `{"sent": true}` on success. Webhook URLs are
redacted from transport errors so the Discord token never appears in the UI or
the server log.

## What triggers a notification

| Source | Condition | Title | Priority / colour |
| --- | --- | --- | --- |
| Node | No report for `offline_after` | `web-01: offline` | High / red |
| Node | Sustained average CPU above `cpu_threshold` | `web-01: high CPU` | High / red |
| Node | Sustained average memory above `mem_threshold` | `web-01: high memory` | High / red |
| Node | Sustained average disk above `disk_threshold` | `web-01: high disk` | High / red |
| Node | Any of the above returns to normal | `web-01: CPU recovered` | Normal / green |
| Monitor | `failure_threshold` consecutive probe failures | `edge is DOWN` | High / red |
| Monitor | First successful probe after an outage | `edge is UP` | Normal / green |
| Either | Condition still active when the reminder is due | original title + `(reminder)` / `… is STILL DOWN` | High / red |
| Admin | Successful dashboard sign-in (or first-run setup) | `argus: admin signed in` | Normal / green |

Details:

- Resource rules use the **average over `alert.sustain`**, not the latest
  sample, and need at least 3 samples. A one-off spike never fires.
- An offline node only produces the offline alert. CPU/memory/disk rules are
  skipped while it is offline, so a dead host does not also generate a pile of
  stale "high CPU" messages.
- Monitor alerts require both `monitor.notify: true` and `alert.enabled: true`.
  Without them, monitor state and history still update — only the messages are
  suppressed.
- A recovery message is sent as soon as the rule clears, with no cooldown.
- **Sign-in notices** are separate from alert rules: every successful login is
  announced on each configured channel with the device, IP and time, so an
  unexpected sign-in is visible within seconds. They need only a webhook URL —
  `alert.enabled` can stay `false` — and are never rate-limited or batched.
  Failed attempts are not announced (they would be noise); they appear in the
  audit log instead. See [Audit log](audit.md).

## Sending frequency

The **first** notification of an incident is sent immediately. While the
condition persists, reminders use an exponential backoff until they hit a cap:

```
gap(n) = min(cooldown × 2^n, cooldown_max)     n = 0, 1, 2, …
```

With the defaults (`cooldown: 1h`, `cooldown_max: 6h`), a persistent problem
produces:

| Time since the alert | Message |
| --- | --- |
| 0 | initial alert |
| +1h | reminder |
| +3h | reminder |
| +7h | reminder |
| +13h | reminder, then every 6h |

That is about **4 messages on the first day**, then 4 per day — bounded for an
outage of any length, rather than one per evaluation (every 15s).

Monitors use the same formula with their own knobs: `monitor.notify_cooldown`
and `monitor.notify_cooldown_max`.

When the condition clears, recovery is sent immediately and the counter resets;
if the problem returns later it starts again from the initial alert.

Restart behaviour:

- Node alert counters are persisted in `alert_state` (`last_notified`,
  `reminders`), so a server restart continues the same schedule.
- Monitor reminders are anchored at the incident's persisted `down_since`; a
  restart sends at most one catch-up reminder if a gap has already elapsed, then
  continues normally.
- A notification that cannot be delivered is logged and dropped, never retried
  in a tight loop. The rule is already marked as notified, so the next reminder
  follows the normal schedule.

## Delivery safeguards

- Node alerts are evaluated every 15s on the jobs goroutine and handed to a
  separate 256-slot queue, so a slow webhook never delays ingest, downsampling,
  or retention. If the queue is full, the message is dropped and logged.
- Each delivery has a 30s deadline. Discord `429` responses are retried up to
  twice, waiting at most 5s per attempt (Discord's `Retry-After` header or
  `retry_after` body field).
- Discord titles are truncated to 256 characters and descriptions to 4096, so
  long hostnames or error text cannot make Discord reject the whole message.
- Messages are one-off events, not digests: there is no batching, and no
  message is sent just because an interval passed.

## Config reference

```yaml
alert:
  enabled: true
  webhook_url: "https://ntfy.sh/your-topic"          # optional
  discord_webhook_url: "https://discord.com/api/webhooks/ID/TOKEN"  # optional
  offline_after: 1m
  sustain: 5m
  cpu_threshold: 90
  mem_threshold: 90
  disk_threshold: 90
  cooldown: 1h
  cooldown_max: 6h

monitor:
  notify: true
  notify_cooldown: 1h
  notify_cooldown_max: 6h
```

`alert.enabled: true` requires at least one of `webhook_url` /
`discord_webhook_url`; both URLs must be absolute `http(s)` URLs.
`cooldown_max` must be at least `cooldown`.
