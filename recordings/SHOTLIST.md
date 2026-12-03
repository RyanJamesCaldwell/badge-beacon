# Badge Beacon recording guide

Review artwork rights and private text before sharing captures. Screen video
also needs macOS Screen Recording permission for the app or terminal doing the
recording. Keep unrelated windows and private commands outside the recording.

## Physical badge and native CLI

1. On a trusted network, connect USB, run `scripts/setup`, and check
   `badge-beacon doctor`. Use `scripts/setup --usb-only` on shared networks.
2. Review Codex hooks through `/hooks`. Start a fresh CLI session. Review folder
   trust yourself if requested. For Copilot, open `copilot` in the clone once
   to trust it interactively before recording.
3. Run `scripts/record-demo codex` or `scripts/record-demo copilot`.
4. Film Approvals with the CLI name and the demo's project/session label.
5. Select it with UP/DOWN. Press B to open the request. Show the tool and preview.
6. Press A. Film the return to the list and the native CLI result. For Codex,
   type `/exit` after the local model reports the result.
7. Run a separate recording with `--expect deny`. Press C on that request.
   Exit Codex after its response. The observer must see the exact request denied,
   and the wrapper must verify that the command's output file does not exist.

The local scripted model makes no paid API calls. Each decision comes from a
physical button. The observer binds to the launched native session and never
sends decisions. It verifies the exact request result rather than a badge
'done' state; lists report idle after decisions. Expected denial is a successful
test. Expiry, the wrong verdict, and unexpected command output fail the test.

Use `scripts/simulate` for a request that executes no CLI command. It also waits
for a physical A/C decision and removes its synthetic session afterward.

## Device framebuffer samples

Stop the service before opening USB with mpremote. Build `bin/frame2png` from
`./cmd/frame2png`. Set `BADGE_PORT` to the serial port listed by `mpremote devs`.
Capture samples with `scripts/capture approvals`, `scripts/capture sessions`,
or `scripts/capture expired`. These are static samples, not proof of live
sessions or decisions. Finish with `scripts/run-badge` and
`badge-beacon service start`. Capture relies on this firmware's SRAM layout.
