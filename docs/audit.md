# Audit log

Every admin sign-in and every change made through the admin API is recorded, and
shown on the dashboard's **Audit** page. Each entry carries who did it, what
changed, and the **device** (browser / OS from the User-Agent) and **IP** it came
from.

## What is recorded

| Action | Recorded when |
| --- | --- |
| `auth.login` | A sign-in succeeds, or fails (wrong password, unknown user, rate limited) |
| `auth.logout` | An admin signs out |
| `auth.setup` | The first admin is created through the setup page |
| `auth.password_change` | The admin password is changed (or a change is refused: wrong current password, rate limited) |
| `node.create` / `node.rotate_token` / `node.delete` | Agents are added, get a new token, or are removed |
| `monitor.create` / `monitor.update` / `monitor.delete` / `monitor.restore` | Monitors change. Updates show `before → after` of the probed target. An attempt to point a monitor at a non-public address is recorded as a **failed** entry naming the blocked target (see [monitors](monitors.md#allowed-targets-ssrf-protection)) |
| `monitor.check` | A manual "Check" is run (the server connects to the target, so it is audited with the outcome) |
| `alert.test` | The test notification is sent |
| `session.revoke` / `session.revoke_others` | A session is signed out from the Audit page |

Read-only requests (viewing the dashboard) are not recorded. Secrets are never
stored: node tokens, passwords and cookies do not appear in any entry.

The log is kept for **90 days** and capped at **100,000 rows**, whichever is
reached first, so a flood of failed logins cannot grow the database without
bound.

## The Audit page

- **Activity** — newest first, filterable by category, failed-only, device and a
  free-text search (user, target, IP). Failed attempts are red; deletions,
  token rotations and session revocations are amber. Entries made from the
  session you are using are tagged *this session*; scripts (`curl`, Python…)
  are tagged *not a browser*.
- **Sessions** — every signed-in device with its IP, sign-in time and expiry.
  **Sign out** ends one session immediately; **Sign out all other sessions**
  keeps only yours. Sessions created before this feature show an unknown device.

## Changing the password

**Settings → Change password.** It asks for the current password (a stolen
session cookie alone cannot take the account over), requires at least 12
characters, and must differ from the current one. On success every **other**
session is signed out, the change is audited, and a notice is sent to the
notification channel. Attempts are rate limited.

If you have forgotten the password, there is no way in from the dashboard; reset
it on the server (this keeps all metrics data):

```bash
sudo systemctl stop argus-server
sudo -u shipit sqlite3 /srv/app/argus/server/shared/data/argus.db 'DELETE FROM admins; DELETE FROM sessions;'
# set ARGUS_ADMIN_USERNAME / ARGUS_ADMIN_PASSWORD in shared/.env so the admin is
# created at startup, with no window in which /setup is open to anyone
sudo systemctl start argus-server
```

Clear `sessions` too: sessions are cached in memory, so deleting them while the
service is running does not sign anyone out — stop it first.

## Sign-in notifications

Each successful sign-in is also pushed to the configured Discord / ntfy channel
(see [Notifications](notifications.md)). The message includes the device, IP and
time, and says what to do if it was not you.

## Getting the real client IP

Behind a reverse proxy every request arrives from the proxy's address, so the
server reads the client address from a header — **only when the TCP peer is a
loopback or private address** (the local proxy). It prefers `CF-Connecting-IP`
(Cloudflare) and falls back to `X-Real-IP`. From any other peer these headers are
ignored.

Two consequences for deployment:

1. Make sure the API port is only reachable through the proxy: keep
   `listen_addr: "127.0.0.1:8095"`, and if the proxy is itself internet-facing
   behind Cloudflare, only accept Cloudflare's address ranges. Otherwise a client
   that reaches the proxy directly can send a forged `CF-Connecting-IP`, and the
   IP recorded in the audit log is only as good as that header.
2. The **login rate limiter does not use this header.** It keys on the TCP peer,
   so rotating a forged header cannot be used to dodge it. (Behind a proxy that
   means the limit is shared by all clients of a given username.)

## API

All admin-only; revocations also need the CSRF header.

| Method | Path | |
| --- | --- | --- |
| `GET` | `/api/v1/audit?limit=100&before=<id>` | Page through the log; `next_before` is the cursor |
| `GET` | `/api/v1/sessions` | Active sessions (`current` marks yours) |
| `DELETE` | `/api/v1/sessions/{id}` | Sign out one session |
| `DELETE` | `/api/v1/sessions` | Sign out every session except yours |

## Inspecting the database directly

```bash
sqlite3 -readonly -header -column /srv/app/argus/server/shared/data/argus.db \
  "select id, datetime(ts,'unixepoch','localtime') as time, actor, action, target, detail, ip, ok
   from audit_log order by id desc limit 50;"
```
