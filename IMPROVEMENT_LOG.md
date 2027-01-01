# Morphe improvement progress

## Inherited: Phase 3 — Telegram notification policy (2027-01-01)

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

This section is the work handed over (commit `ce5b61c`). Its claims were checked again before anything was added: tests, lint and the APK checksum matched.

### Reviews of the handed-over work

- First review: completed, **not a pass**. Its blocker (the stale-update alert competed with the offline alert) was fixed in the handed-over work. The rest is addressed below.
- Second review: interrupted before the reviewer answered. It produced **no verdict** and does not count as passed.

## Second round: reliability (2027-01-01)

Commits after `ce5b61c` on `reliability`. Nothing was pushed, released or deployed.

### Bugs found and fixed

| Problem | Effect | Test |
|---|---|---|
| A TV paired on the LAN as a new device was not saved | After a restart it was gone from the page but kept its token: no updates, no alert | `TestANewlyPairedTVSurvivesARestart` |
| Alerts were marked as sent before sending, and sent once | A Telegram outage or a restart lost the only message | `outbox_test.go`, `TestAProblemCountsAsReportedOnlyOnceTheMessageIsHandedOver` |
| `<` or `&` in a TV's name | Telegram refused the alert | `TestSeveralSilentTVsAreOneMessageAndNamesCannotBreakIt` |
| Failures on a TV never reached Telegram | A TV could fail for a week with no message | `alerts_test.go` |
| Time the server was off counted as the TVs' silence | False offline alerts for all TVs at once | `TestTheServersOwnAbsenceIsNotTheTVsSilence` |
| A published file that was deleted or overwritten stayed published | The TV asked for it for ever | `TestAPublishedFileThatIsGoneOrChangedIsBuiltAgain` |
| `once` beside the server wrote over its state | Lost pairings or settings | `once_test.go`, and tried with the real binary |
| State files: no sync, no copy | A power cut could leave an empty file and no TVs | `file_test.go` |
| A missing keystore was replaced by a new one | Every app uninstalled from every TV | `TestAMissingSigningKeyPausesUpdates...` |
| Run now was used up by a TV that checked in during the build | The new set then waited for the cooldown | `TestRunNowReachesTheTVWithTheNewSetNotBeforeIt` |
| A hung patcher blocked all later runs | No updates, no message | `TestAHungPatcherIsStopped` |
| A shutdown during a run counted as failures; every alert listed old problems again; a tampered file was not news after a download failure; an app removed on the TV stayed "installed" | Wrong or missing messages and status | `reliability_test.go`, `alerts_test.go` |

Also added: a crash in a run no longer ends the server, a low-disk message, clean-up of abandoned downloads, no mDNS advertising for a server only
reachable from its own machine, one health verdict per TV with reasons, install history, and a page summary of all TVs.

### TV app, version 29

Interrupted downloads go on where they stopped; installed apps that cannot be read are reported as such; a failed self-update is passed on; redoing one
app no longer uses up Run now; a clock that was wrong does not hold updates back. Built with the local development key (not the release key): see below for the checks.

### Completed and verified

- `go test -race -count=3 ./...` passed; `golangci-lint run`: 0 issues; `check-min-sdk.sh` passed; the built APK passed `TestTheBuiltAPKIsTheAgent`.
- The notification rules (6, 7 and 14 days, silent return, a new outage, success, failure, restart, repeated checks) run on a simulated clock through the real HTTP interface.
- `TestMonthsInAHomeWithThreeTVs`: store, runner, TV interface and alerts together, with simulated TVs, releases, restarts, outages and a TV that cannot install.
- The app's download code (the real Java class) was run on a desktop JVM against the server's file serving with broken connections.
- Four deliberate faults put into the alert and file checks were each caught by a test.
- The page was checked in headless Chrome at 360, 768 and 1280 pixels with made-up TVs: no sideways scrolling, no script errors; Run now, saving apps, history and links work.
- The real binary: a second server is refused, `once` beside the server works, and the data is readable after `kill -9`.

### Implemented, not fully verified

- Version 29 of the app has **not run on any Android device**: resuming a download, being stopped by Android's job limits, the report of a failed self-update.
- Delivery to the real Telegram service (only a fake one was used).

## Third round: the whole chain, for real (2027-01-01)

### Independent review of the round above: seven findings, all fixed

Done by a reviewer with no part in the work. Each fix has a test.

| Finding | Test |
|---|---|
| The piece of one app's interrupted download was deleted by the download of the next app | `TestKeptPiecesOfOtherAppsSurvive` |
| A crash in a run swallowed the alerts it had found | `TestACrashDoesNotSwallowWhatTheRunHadFound` |
| The page did not show the server's own problems (missing key, full disk, crash) | `TestTheServersOwnProblemsAreOnThePage` |
| `once --dry-run --force` beside the server overwrote files the TVs download | `TestABuildBesideTheServerLeavesItsFilesAlone` |
| One passing failure turned a TV red | `TestAFailureThatMayPassIsMarkedAsSuch` |
| `once` could not reach a server bound to an IPv6 address | `once_test.go` |
| Emptying `work/` rebuilt every app for TVs that had them | `TestEmptyingTheWorkFolderCostsNothingWhileTheTVsAreUpToDate` |

### Hands off

- **Saving is enough.** A change of apps, sets or patches, and a newly paired TV, start the build by themselves a minute after the last change.
- **A failure that may pass is tried again** after 30 minutes, then an hour and two hours later, instead of at the next run in 6 hours. These extra tries do not bring the
  message forward: it still takes three scheduled runs.
- The page says when the next run is, gives one readable reason when APKMirror turns the server away, and says in words what is wrong with a file that was added by hand.
- Looking for an app no longer checks the signatures of every other app's file in the cache.

### Verified with the real program (`make e2e`)

Real GitHub, APKMirror, `apksigner` and Morphe 2.9.0 with patches v1.75.0; the TV is a client that does over HTTP what the app does.

- Netflix and Prime Video: found, downloaded, signer checked, patched, published, fetched by the "TV", and checked there (size, checksum, identity, version,
  launcher, `apksigner verify`, alignment, one signing key). A second run does nothing. Telegram (a stand-in) gets no message.
- From Save to ready with the files already downloaded: 70 seconds, a minute of which is the wait for further changes.
- `resolve`: 8 of the first 10 supported apps were found; Mediaset Infinity was behind a browser check, and no page was found for Mediaset España (Mitele).
- After an afternoon of testing APKMirror turned this machine away for all 23 apps. The server stayed up, paused as designed and said why for each app. So
  **downloading the other 21 apps was not verified**.
- In a browser: pairing with a code, choosing apps, saving, the messages on the way. Over the API: adding a right, a wrong, a damaged and a non-app file, sets, patch
  choices, wake hours, a second repository, TV logs, unpairing, removing, and refusal of other origins, hosts and tokens.
- The server binary in the published container image (which here is the arm64 one): health check, TV app download, restart. Java cannot run in it on this machine, so
  patching inside the container was not tried.

### Cleaned up

The handed-over environment notes (830 lines) and plan were replaced by a `Makefile` and a short README section. What they recommended and was still missing is done:
make targets, a local signing key made on first use, a pretend TV, and `GITHUB_API_URL` / `TELEGRAM_API_URL` / `APKMIRROR_BASE_URL`.

### Outstanding

- **Version 30 of the TV app has not run on any Android device or emulator.** On a TV: update 28 → 30; switch Wi-Fi off during a large download; remove an app by hand
  and see it come back; leave it in standby for a day.
- The real Telegram service was not used.
- The image was not built.
