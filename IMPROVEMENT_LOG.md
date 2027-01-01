# Morphe improvement progress

## Phase 3 — Telegram notification policy (2027-01-01)

Source: `MORPHE_IMPROVEMENT_PROMPT.md`, sections A and B. This was the highest-priority unfinished improvement after the Phase 0 environment work.

- [x] Trace the server silence path, runner messages, and TV-agent install messages.
- [x] Change the default `AGENT_ALERT_AFTER` from 26 hours to **168 hours**; the config test failed before the change and passed after it.
- [x] Remove the server recovery notification. A check-in now clears `SilentAlerted` silently; the offline/reconnect test passes once per offline period and permits a new alert after another week.
- [x] Audit the separate stale-update path: after a 24-hour check-in gap it pauses instead of competing with the offline alert, and a reconnect records one reset so each waiting clock starts again. `TestStaleAlertPausesWhileOfflineAndRestartsOnReconnect` covers the offline pause, silent return, and a new week; the original online-TV stale test still passes.
- [x] Remove successful-install Telegram messages from both the runner and TV agent, including the success setting and batch message.
- [x] Bump `tvagent/version` from 27 to **28**, rebuild and sign the agent, and pass `TestTheBuiltAPKIsTheAgent`.
- [x] Verify with `aapt2 dump badging`: `versionCode='28'`, `versionName='28'`, `minSdkVersion:'30'`.
- [x] Rebuilt APK: 90,740 bytes; SHA-256 `3659e31859c9cc06bfa2fd54504d0063e59a6dc68778097eefb72e587acc0fa1`.
- [x] Full verification: `golangci-lint run` printed `0 issues.`; `go test -race -count=1 ./...` passed every package with `TVAGENT_APK` set to the rebuilt APK. A fresh loopback-only server returned `health=ok` and the expected `/agent/ping` JSON; `/agent.apk` matched the final build byte-for-byte (SHA-256 `3659e31859c9cc06bfa2fd54504d0063e59a6dc68778097eefb72e587acc0fa1`). The local server is at `http://127.0.0.1:18093` with Telegram disabled, so verification has no production/Telegram side effects.
