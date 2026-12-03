# Update Badge Beacon and test approvals

**Use Wi-Fi only on a network you trust.** The pairing token and request details
travel over unencrypted HTTP. Anyone who captures the token and can reach the
Mac can read requests and submit approval decisions. On shared or public
networks, use USB and run `scripts/setup --usb-only` instead.

1. Connect the badge by USB. From this clone, run:

   ```sh
   scripts/setup
   ```

   This updates the app and global hooks, and starts the login service. No daemon terminal is needed.
2. Start a new CLI session from any directory. In Codex, run `/hooks` and
   review/trust the installed Badge Beacon commands once. Check the connection:

   ```sh
   badge-beacon doctor
   ```

   Open **agent beacon** on the badge if needed. `doctor` should report Wi-Fi
   or USB and a recent badge report.
3. For a harmless test, start Copilot, or Codex with writes requiring permission:

   ```sh
   copilot
   # Or:
   codex --no-daemon --sandbox read-only --ask-for-approval on-request
   ```

   Paste:

   > Run exactly one shell command: `printf 'beacon-ok\n' > /tmp/beacon-button-test`.
   > Request escalated permission for the write if using Codex's read-only sandbox.
   > If denied, stop without retrying or using another tool.

   Use UP/DOWN to select the waiting session, then **B to open** its request.
   Press **A to allow**; the file should contain `beacon-ok`. Repeat with a new
   filename and press **C to deny**; that file should not be created. Respond
   within 270 seconds (or set `BEACON_WAIT_SECONDS` up to 275; otherwise the CLI
   falls back to its normal terminal prompt).

This is a prerelease. Check [verification status](STATUS.md) for hardware limits.

The Mac bridge must stay running, including over Wi-Fi. The login service
handles that automatically. Future badge updates: `badge-beacon update`.
