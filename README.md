# Badge Beacon

Show Copilot CLI and Codex CLI agent state on the GitHub Universe 2026 RP2350 badge, and approve (**A**) or deny (**C**) tool requests from the badge or your terminal.

<!-- Demo GIF placeholder: drop your recorded GIF here before publishing -->
![Badge Beacon demo](recordings/demo.gif)

The Mac runs a small background bridge (`badge-beacon`). The badge connects over
Wi-Fi, with USB serial as a fallback. Setup manages the bridge and global hooks
for both CLIs.

```mermaid
flowchart LR
    CLI[Copilot / Codex] <-->|Hooks| Mac[Badge Beacon on your Mac]
    Mac <-->|Wi-Fi or USB| Badge[Badge: A allows / C denies]
```

## Hardware

- **GitHub Universe 2026 "Badger" badge** (RP2350, MicroPython) running the stock Universe firmware and flash layout
- **USB-C data cable** for initial setup, firmware updates, or USB-only mode
- **2.4 GHz Wi-Fi network** shared with your Mac (optional; USB serial works without Wi-Fi)

## Install

Supports macOS and the known badge firmware/flash layout. Source installation
needs current stable Go and `mpremote` on PATH (`pipx install mpremote`).
Python 3.11+ is recommended for the development tools. Install the CLI(s) you
want to use.
The exercised versions are Codex 0.172.0 and Copilot 1.0.117. This is a prerelease;
see [verification status](STATUS.md) before installing.

**Use Wi-Fi only on a network you trust.** Beacon sends its pairing token and
request details over unencrypted HTTP. Anyone who obtains the token and can
reach the Mac can read requests and send approval decisions. On shared or public
networks, connect USB and run `scripts/setup --usb-only`.

For a badge already configured for Wi-Fi, connect USB-C and run from the clone:

```sh
scripts/setup
```

Setup detects the badge, safely ejects its disk if mounted, builds and installs
`~/.local/bin/badge-beacon`, preserves pairing, updates **agent beacon** on the
badge, registers global hooks for detected CLIs, and installs a macOS login
service. It stops its own service before opening the serial port. Leave other
serial terminals closed. With several connected badges, specify `--serial`.

Keep `~/.local/bin` on PATH. The installed executable embeds all badge files;
you can move or remove the clone after setup.

**Codex:** start a new session, run `/hooks`, and review/trust the Badge Beacon
commands once. Setup preserves `config.toml` and its existing trust entries.
**Copilot:** start a new session; `/env` lists loaded global hooks. You can now
use either CLI from any directory, with the normal `codex` / `copilot` command.

### First badge setup

1. Connect USB-C and double-tap RESET to mount `BADGER` or `Badger2350`.
2. Set `WIFI_SSID` and `WIFI_PASSWORD` in the disk-root `secrets.py`. Never copy
   that file into the clone. This firmware maps it to `/system/secrets.py`.
3. Use a **2.4 GHz** network shared with the Mac. For an iPhone hotspot, enable
   **Maximize Compatibility**. Save and eject the disk; reset once if needed.
4. Run `scripts/setup`. Allow incoming connections in the Mac firewall for
   Badge Beacon if you need Wi-Fi. The badge app menu entry is **agent beacon**.

Setup attempts multicast DNS and records the Mac's LAN IPv4 fallback. If it
chooses the wrong interface, use `scripts/setup --host LAN_IP`. For
`NO_AP_FOUND`, check the network name, band, password, and range. This firmware
has no Settings app.

## Everyday commands

```sh
badge-beacon doctor                  # service, badge, hooks, and native trust
badge-beacon sessions                # grouped sessions and approval counts
badge-beacon sessions --approvals    # only sessions waiting for a decision
badge-beacon update                  # refresh pairing and embedded badge app
badge-beacon update --source "$PWD"   # build/install newer code from this clone
badge-beacon service stop            # release USB for development/capture
badge-beacon service start
badge-beacon service status
badge-beacon uninstall               # remove Mac hooks/service; keep pairing
badge-beacon uninstall --badge       # also restore the badge's original menu
badge-beacon uninstall --badge --purge  # also delete local pairing/backups/logs
```

After pulling source changes, `scripts/setup` also rebuilds and updates the
whole installation. `update` alone uses the currently installed firmware; it
does not fetch a release or silently run remote code.

Use `setup --agents codex`, `--agents copilot`, or `--agents codex,copilot` to
choose integrations. `--agents none` removes Beacon's hooks. `--skip-badge`
configures the Mac without a device write; run `update` over USB later.
`--http-port PORT` sets the daemon port and updates the badge pairing together.
Run `badge-beacon COMMAND --help` for setup/update/uninstall options.

`CODEX_HOME` and `COPILOT_HOME` are honored during setup. Firmware updates and
uninstall retain the recorded hook destinations even if those variables change.
Run setup again to move integration to the currently selected CLI homes.

The service starts at login and reconnects after USB replugging. It must remain
running while the badge controls CLI approvals, including over Wi-Fi. Pairing,
settings, private backups, and the daemon log live under
`~/.local/share/badge-beacon/`; the launchd label is `dev.badge-beacon.agent`.
No terminal needs to stay open.

If the badge says offline, open **agent beacon**, check the shared network or
USB connection, and run `badge-beacon doctor`. If the Mac's address changed and
mDNS is unavailable, connect USB and run `badge-beacon update`.

## Sessions and badge controls

The badge opens **Approvals**. It groups sessions under **OpenAI Codex** and
**GitHub Copilot**, with session and pending-request counts. Each row shows the
project, a short session ID, and its state. The list uses pages to fit the badge screen.

- UP/DOWN selects a row and moves between pages.
- B opens the selected request or session. B returns to the list.
- C switches Approvals and Sessions while browsing. A does nothing in a list.
- In a loaded approval detail, A allows and C denies that exact request.

A decision requires a new press after the selected request has been fetched and
shown. Pressing A and C together submits nothing; release both before deciding.
Navigation, reconnection, and expired requests clear approval eligibility.
After a decision, the badge returns to Approvals. A closed request says to check the CLI;
it does not claim that the tool was blocked. Always check the full request on the
Mac when the preview is shortened or several similar sessions are open.

Explicit unattended sessions are hidden unless they have a pending Beacon
request. Unknown modes stay visible. The adapter reads permission metadata only
for the session that called the hook: Copilot's native session permission/mode
events and Codex's matching session/turn context. It does not scan processes or
send transcript text to the badge. Unsupported or missing metadata stays unknown.
An unattended label does not guarantee that organization or sandbox rules can
never produce a native CLI prompt.

Closed sessions disappear. Sessions with no hook activity become stale after
five minutes and leave the list after thirty minutes without a pending request.
These timestamps measure hook activity, not whether a CLI process still exists.

For USB-only use, run `scripts/setup --usb-only`. The service then listens only
on loopback, and the badge skips Wi-Fi setup. Connect USB when using the badge.
Use `scripts/setup --usb-only=false` to restore Wi-Fi pairing.

## How approvals work (badge or terminal)

Follow the [short test guide](QUICKSTART.md). Copilot uses its native
`permissionRequest` hook for Beacon decisions; `preToolUse` only reports status.
This Copilot hook runs before native policy, including for read-only calls.
Known unattended sessions pass through without an extra badge prompt.
Codex's `PermissionRequest` hook handles operations that Codex would otherwise
ask you to approve; it does not add an approval prompt to every tool call.

Neither Copilot CLI nor Codex CLI displays its native terminal approval prompt
while a `permissionRequest` / `PermissionRequest` hook is still running. To keep
the terminal always reachable without locking you out:

- **Badge connected:** The hook sends the request to the badge and waits up to
  **60 seconds** by default (override with `BEACON_WAIT_SECONDS`, up to 275;
  `scripts/record-demo` uses 270s so the badge stays on `APPROVE?` while you
  film). Press **A** to allow or **C** to deny on the badge.
- **No badge response / terminal fallback:** When the wait expires (or if the
  badge is offline or loses its heartbeat), the hook cancels the pending request
  and returns `{}` so the CLI immediately shows its normal terminal prompt.
- **Session moves on:** If the tool finishes, fails, the turn stops, or the
  session ends while a request is pending, the daemon cancels the pending
  approval immediately and the badge leaves `APPROVE?`.

Bridge errors, invalid responses, and expired requests also fall back to native
CLI handling; they never turn into a synthetic allow or deny. Normal connection
failures stay quiet. Set `BEACON_DEBUG=1` when diagnosing hooks to print
sanitized reason codes.

## Troubleshooting

- **Badge shows offline:** Open **agent beacon** on the badge, verify USB or the
  shared 2.4 GHz Wi-Fi network, and run `badge-beacon doctor`. If your Mac's LAN
  IP changed and mDNS is unavailable, connect USB and run `badge-beacon update`
  (or `scripts/setup --host LAN_IP`).
- **`NO_AP_FOUND` on Wi-Fi:** Check the SSID, 2.4 GHz band, and password in the
  badge's disk-root `secrets.py`. On an iPhone hotspot, enable **Maximize
  Compatibility**.
- **Hook exit code 127:** Confirm `~/.local/bin` is on `PATH` and start a fresh
  CLI session after running `scripts/setup`.
- **Codex ignores hooks:** Start a new `codex` session, run `/hooks`, and trust
  the Badge Beacon commands once.
- **Need USB-only mode:** Run `scripts/setup --usb-only` (loopback-only daemon,
  no Wi-Fi required). Run `scripts/setup --usb-only=false` to re-enable Wi-Fi.

The current firmware still needs physical verification of native allow/deny,
Wi-Fi reconnection, USB fallback, and menu restoration. Approval flashes the rear
LEDs; the physical corner-to-LED mapping also needs verification. See
[STATUS.md](STATUS.md).

## Development and demos

```sh
go vet ./...
go test -race -count=1 ./...
python3 -m unittest discover -s tests -v
go build -o bin/badge-beacon ./cmd/badge-beacon
scripts/record-demo codex
scripts/record-demo copilot --expect deny
```

Demos require installed, trusted hooks and a healthy badge. They run real CLI
sessions with a deterministic local model on `127.0.0.1:8788` and make no paid
model API calls. Every demonstration requires a physical badge decision. Review
folder trust yourself if the CLI requests it; demos never grant it. For Copilot, trust the
clone once in an interactive `copilot` session before recording. For Codex, exit
with `/exit` after the local model reports the result. Use `--expect deny` for a
denial test: the observer must see that exact request denied, and the command
output file must remain absent. New recordings are ignored; sanitize before
sharing. Screen video also needs macOS Screen Recording permission.

To capture the framebuffer, stop the service, build `bin/frame2png` from
`./cmd/frame2png`, set `BADGE_PORT` to the badge serial port from
`mpremote devs`, and run `scripts/capture needs-approval`. Finish with
`scripts/run-badge` and `badge-beacon service start`. Capture depends on the
known firmware's SRAM layout. See [DESIGN.md](DESIGN.md),
[STATUS.md](STATUS.md), and the [shot list](recordings/SHOTLIST.md).

## Removal and file ownership

Installation uses global CLI hooks and current on-device ownership receipts.
Setup refuses to overwrite an existing app or menu entry it cannot establish
ownership of. Start fresh CLI sessions after setup. Each approval invocation
receives a fresh request ID; decisions are never cached.

Hook exit code 127 means the shell could not launch a command. Check the command
shown by the CLI and start a fresh session after changing hook installation.
Installed hooks use `~/.local/bin/badge-beacon`; they do not depend on this clone.

Hook merges preserve unrelated declarations and metadata. Setup and uninstall
refuse to overwrite edited owned hooks. Codex group positions are preserved so
unrelated trust entries stay valid. A mixed group that would reindex another
handler on removal needs manual separation first. Backups precede external
file changes. Uninstall leaves native Codex trust entries untouched; obsolete
entries are inert. Pairing is retained unless `--purge` is supplied.

## Security limits

Beacon is a convenience UI. Disabled or untrusted hooks provide no protection.
If the badge or daemon is unavailable, or the hook cannot handle its input or
response, the helper returns `{}` and leaves native CLI behavior in place.
Only a received badge decision returns allow or deny. Copilot itself fails open
on hook timeout. Do not rely on Beacon as a security boundary.

The daemon listens on `:8787` by default. Non-loopback requests require the
per-install bearer token; browser-origin requests are rejected. **HTTP is
plaintext**, and any local process can submit decisions. Use a trusted LAN.
Use `scripts/setup --usb-only` to keep the listener on loopback and disable
badge Wi-Fi. Command details may appear on the badge and in logs
or recordings. Never publish pairing files, tokens, or badge backups.

The API includes `GET /health`, `GET /state`, `POST /hook`, `POST /decision`,
`GET /wait-decision?id=...`, and `POST /seen`. JSON POSTs require
`Content-Type: application/json`. Decisions include their approval ID and
`"decision": "allow"` or `"decision": "deny"`; stale presses cannot resolve a
different request.

## License

Project-authored code is available under the [MIT License](LICENSE). The stock
firmware menu and artwork are not bundled. Setup saves the original menu on the
badge and checks installation receipts before replacing files. See
[THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md).
