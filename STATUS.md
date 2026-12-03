# Verification status

Badge Beacon is a prerelease for macOS and the GitHub Universe 2025 RP2350
badge's known firmware and flash layout. The exercised CLI versions are Codex
0.172.0 and Copilot 1.0.117. Other firmware and CLI versions are unsupported
until checked.

The automated suite covers request identity, expiration, transport parsing,
session browsing, button eligibility, native fallback when hooks fail or the
badge disconnects, installer ownership, rollback, hook preservation, and
removal. Run the same checks used by CI:

```sh
go vet ./...
go test -race -count=1 ./...
python3 -m unittest discover -s tests -v
```

Isolated native Copilot tests with a local scripted model exercised manual
allow, manual deny, allow-all, and autopilot behavior. A native Codex metadata
check established the session and turn fields; it did not verify interactive
native approvals. These checks made no paid model calls.

The current firmware still needs physical verification of native allow and
deny, real screen layout, Wi-Fi reconnection, USB fallback, LED mapping, and
original-menu restoration. An earlier firmware's physical Wi-Fi allow test
used a manually invoked hook. It is not validation of the current build.

Before a public release, run those device checks on the exact candidate,
confirm native Codex `/hooks` trust, and record the tested versions and results.
