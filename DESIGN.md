# Badge Beacon design

## Installation

`internal/install` owns pairing, global CLI hooks, launchd, device deployment,
and removal. The installed executable embeds the badge app and deployment
scripts. Hooks and launchd use that stable executable, so the clone can move or
be removed after installation. Python and mpremote are needed for device writes.

One private directory holds pairing, settings, backups, and logs. Lifecycle
commands take an advisory lock. Preflight validates dependencies, hook files,
service ownership, and the target badge before stopping the service. Host file
writes are atomic. On failure, the installer restores host files and restarts
its previous managed service where possible. It does not claim a transaction
across Mac and device files.

Hook ownership uses exact declaration equality. Unrelated declarations and
metadata survive setup and uninstall. Codex group positions remain stable to
preserve unrelated native trust identities. The installer refuses an edit that
would reindex an unrelated handler. Every changed external file has a private
backup. Beacon never writes Codex's TOML trust store; users review hooks through
`/hooks`. Settings record actual hook destinations. Update and uninstall retain
those destinations; setup can explicitly move integrations to another CLI home.

Loaded services and on-disk plists must name the installed executable as their
actual program. An unrelated listener or service is never killed. The macOS
login service keeps the bridge running; no terminal needs to stay open.
`update` redeploys the installed firmware, while `update --source PATH` builds
newer host software from a checkout. Neither fetches or executes remote code.

On the badge, receipts record owned app hashes and the saved original menu.
An unrecognized app collision or edited owned file stops deployment before any
writable mount. Current-operation recovery data permits interrupted operations
to retry. The stock menu source, fonts, and artwork remain on the device.

## Sessions and approval state

The store owns session identity, mode evidence, request queues, expiration,
cleanup, counts, and paging. The badge owns its view, selected row, selected
request, and navigation generation. HTTP and USB use the same store operation:

```text
GET /state?view=approvals|sessions&page=N&request_id=ID&query=GEN
```

Each response echoes the navigation generation. A missing selected request
returns an expired state for that ID and never substitutes the queue head.
Decisions require the matching request to be fetched, rendered, and followed
by a fresh single A or C press. Navigation, reconnects, expiry, and acknowledgments
disarm the request. Lists and read-only session details cannot submit decisions.
Each hook invocation receives a fresh random request ID, including concurrent
invocations with identical payloads. No decision cache reuses a verdict.

Display responses stay within 3500 bytes before the USB envelope; the badge
accepts 4096 encoded bytes. HTTP declares the exact Content-Length, including
responses larger than Go's automatic response buffer.

Rows contain an opaque session key, CLI, project basename, short session label,
mode, state, pending count, request ID, and stale marker. Explicit unattended
sessions are hidden unless they have a pending Beacon request. Unknown modes
remain visible. Pending requests keep queue priority. Retention and count limits
bound sessions, pending requests, and completed results. Hook activity determines
staleness; it does not establish that a process is still alive.

## CLI adapters

Copilot 1.0.117 invokes `permissionRequest` before native policy, including for
read-only and allow-all tools. The hook result uses root `behavior` allow/deny.
Beacon reads only that session's structured permission and mode metadata to
avoid adding badge prompts to known unattended calls. Returning `{}` preserves
native policy and may still result in denial. Autopilot does not grant tool
access. `preToolUse` reports status only.

Codex's actual `PermissionRequest` is never suppressed just because metadata
reports full access. Metadata parsing follows only scoped session files,
forwards no transcript text, caches permission evidence and offsets, and marks
unsupported or oversized permission records unknown. It does not scan processes.

## Transport trust

Wi-Fi uses plaintext HTTP with a random per-install bearer token. A captured
token permits reading requests and submitting decisions. Wi-Fi is for trusted
networks only. USB-only setup binds the bridge to loopback and disables badge
Wi-Fi. Local processes can submit decisions without a token in either mode.
Browser-origin requests are rejected. Beacon is a convenience interface, not a
security boundary; absent or timed-out hooks leave native CLI policy in control.

Approval hooks check for a fresh badge heartbeat before creating a request.
While waiting, a presence monitor cancels the single decision request if the
badge disconnects. Cancellation expires the request once the store has attached
its waiter. If a response or the wait connection is lost before that point,
the store's normal expiration removes the orphan; it cannot affect a hook that
has already returned. Hooks do not retry request creation or decisions.
Operational errors return an empty
object for native CLI handling, never a synthetic allow or deny. Normal
failures are quiet; opt-in debug output contains fixed reason codes only.

## Demonstrations

A local scripted model exercises the real CLI without paid API calls. A native
SessionStart hook binds the observer to the launched demo. The observer never
submits decisions. It verifies the exact request verdict, and the CLI wrapper
checks the expected presence or absence of the harmless output file. Users
review folder and hook trust themselves. Recordings and captures stay ignored
until reviewed for private text and third-party rights.
