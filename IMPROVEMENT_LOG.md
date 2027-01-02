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

- Version 29 of the app had not run on any Android device then; its successors have, see the fourth round.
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
  **downloading the other 21 apps was not verified** in this round (see "Every supported app" below).
- In a browser: pairing with a code, choosing apps, saving, the messages on the way. Over the API: adding a right, a wrong, a damaged and a non-app file, sets, patch
  choices, wake hours, a second repository, TV logs, unpairing, removing, and refusal of other origins, hosts and tokens.
- The server binary in the published container image (which here is the arm64 one): health check, TV app download, restart. Java cannot run in it on this machine, so
  patching inside the container was not tried in this round (the fourth did).

### Cleaned up

The handed-over environment notes (830 lines) and plan were replaced by a `Makefile` and a short README section. What they recommended and was still missing is done:
make targets, a local signing key made on first use, a pretend TV, and `GITHUB_API_URL` / `TELEGRAM_API_URL` / `APKMIRROR_BASE_URL`.

## Fourth round: the TV app on Android TV 11, 12, 13 and 14 (2027-01-01)

Google's Android TV emulator images, one script, the same story on each: install, set up with the remote, pair with the code, tick two apps, close the app, and
watch the apps arrive. All with version 34 of the TV app and a local server; nothing live was touched.

| | 11 | 12 | 13 | 14 |
|---|---|---|---|---|
| One switch sets everything up, and the wizard goes on by itself | yes | yes | yes | yes |
| Pairing with the code; both apps arrive with TV Patcher closed | yes | yes | yes | yes |
| Update: silent, or (11) the confirmation pressed by the app | yes | yes | yes | yes |
| Update while asleep: done without waking, or (11) waits and is done when the TV is turned on | yes | yes | yes | yes |
| The app on screen is left alone, the page says why, updated once closed | yes | yes | yes | yes |
| An app removed by hand comes back | yes | yes | yes | yes |
| A download cut twice goes on at the same byte | yes | yes | yes | yes |
| Restart, then TV Patcher updates itself and keeps its switches | yes | yes | yes | yes |
| Installed from a browser (switch blocked): guided, works without it | no block | no block | not blocked | yes |
| Update from version 27, the one on `main`, when only the server is replaced | yes | not tried | not tried | yes |

**About the apps used.** 14 got the really patched Netflix clone and Prime Video. The 11 and 12 images run only x86 programs, and the 13 image says it runs ARM but does not
(the untouched Prime Video crashes there too). Those got the same patched apps with one dummy x86 library added after patching, so installing and updating are
real there but the apps themselves only show an empty screen.

**The update from `main`:** a TV set up with version 27 and the server of that time, both apps installed. After the server alone was replaced the TV was still paired, TV Patcher
updated itself, its switches were kept, and no app was installed or patched again.

**Also verified:** `make e2e` with an empty folder (Netflix: found, downloaded, checked, patched and taken by the pretend TV in under two minutes); the container image, built with podman
and run read-only without privileges, patches both apps; a reinstall asked for while the server is building the app again is done once it is there.

### Bugs this found, all fixed

- **An install refused for another reason led to an uninstall.** Any "incompatible" answer (wrong CPU, Android too old) made TV Patcher ask to remove the app, which would have cost a
  working copy and its login. Only another signing key or a newer installed version does now (`PuppetRules.needsUninstall`, 8 cases in `puppet_test.go`).
- **Android 11: setup stopped halfway.** Android restarts an app the moment it may install apps, and the rest of the switches were forgotten. The run is now resumed.
- **Android 11: the first button opened the captions screen**, then a page without the switch. It now opens Settings and shows the way.
- **Settings reopened where somebody had left it**, so the way through its menus was not found. It is opened afresh.
- **A press that did nothing was never repeated**, and on a list of apps the retry could have pressed the first switch, another app's.
- **Back was pressed a guessed number of times**; now only while a settings screen is in front.
- **A blocked switch was a dead end** ("Not on."). The wizard now explains it and goes on with two other switches. The "reinstall to lift it" button is gone: it does not lift it.
- **Cancel was reported as an error** in Android's words and counted as a failure. It is now something to confirm, asked again when the app is opened.
- **An app ticked soon after another waited**: the TV looked every minute only until the first app, and asked nothing new for ten minutes. Both fixed.
- Found on 14 before: a restart right after setup lost the switches (repaired by itself), a file being rebuilt was reported as a failure, the page did not say why an
  update waits, and the patch editor offered patches that do not fit the version.

### The second independent review

Nine findings on the third round, all fixed with a test each (commit `2f47d53` and the ones after it).

### The third independent review (version 31 to 34)

Eleven findings, all fixed: a retry scheduled from within the check it would have stopped; a proxy's 503 taken for the server's own; a requested reinstall forgotten when the file
was not ready; switches noted as on that never were, and one switched off by a person just before a restart switched on again; leaving the Accessibility screen once taken for a
refusal; a remembered way into Settings that meant another one after an update; Android's wordless "conflict"; the D-pad on narrow screens; install failures of different kinds
reported as one; a patch for "13.2.2" shown as not fitting "13.2.2 build 27250". Those the server or plain Java decides have tests. The D-pad on narrow screens, the switch turned
off just before a restart and the wordless conflict were not seen on a device.

### Every supported app, hands off

All 23 apps were chosen on a server that had six of them downloaded from earlier tries, for a paired Android 14 emulator, and nothing was touched until 17 were installed, 22 minutes
later. 15 of the 17 open. F1 TV crashes in the emulator at the same address patched and original; Netflix is below. Not obtained: BBC iPlayer (no file on APKMirror), and
Paramount+, Tubi, discovery+ and both Mediaset Infinity apps (APKMirror wants a browser check, in the end on their release lists too).

What this found, all fixed and with tests:

- A "Play Store Download" button was pressed as if it led to a file. The result was called a block, and paused every other app for five minutes each time. It is now recognised
  and not pressed; the page and one message say at once to add the file, and a later pause does not change that into "tries again by itself".
- HTTP 429 with a browser check was taken to be about one page, and up to six more requests followed. The first one now starts the pause.
- After a pause the rest waited for the half-hour retry. The server now goes on a minute after the pause ends, at most 12 times between two scheduled runs.
- A guessed release address that does not exist can be met with a browser check instead of a 404. The app's release list is then asked. Not seen to help yet: the lists of the
  apps it was for were refused too.
- "13 problems to look at" when one of them needed a person: only those are counted now.

Not fetched from a page that asks for a browser check: nothing tries to get past one.

### TV app, version 35: a restarted TV that looked watched

A repeat of the whole device run failed once: an update waited with "until you are not watching" on a TV showing its home screen. Two causes, both there before this work:

- The app in front was taken from the last window event. Ten seconds after each restart the home screen's recommendation helper (`com.google.android.tvrecommendations`) sends
  one without having a screen, and the home screen sends none after it. Until somebody opened another app, every update that needs a confirmation waited. The active window is now
  asked for when it matters. Seen on the emulator with both answers logged side by side: last event the helper, active window the home screen.
- Android 14 held short retries back (it may for 31 minutes, to run them with other jobs). Each now has an alarm as well: both first apps were there 97 seconds after they were
  ticked, with no check forced.

The whole device run passed again with this version on Android 11, 12, 13 and 14, and so did the update from version 27 on 14.

**Deep standby** (Android 14 emulator, asleep, off the charger, Doze forced, no check forced): an update was installed 25 minutes after it was ready, with a 15 minute interval; the
TV stayed asleep and in Doze. Alarms are inexact, so a check can come up to three quarters of an interval late.

**A file added by hand** was tried with the real programs and APKMirror switched off: another app's file and a file that is no app are refused with the reason, the right one is
patched and offered to the TV without another click.

### What the page says about a file it could not get

Checked in a browser at 1100 and 400 pixels against a stand-in for APKMirror:

- An app that is only on Google Play had the link "Download it from APKMirror", to a page without a download. It now links to Google Play and says the file has to be copied from a device.
- A version APKMirror does not have was reported with a search address and a folder on the server. It now says that the version is not there, or not yet, and that the server looks again.
- A refused file no longer comes with advice that fits a failed download.

### The fourth independent review (the commits after version 34)

Six findings, all real, all fixed. Those on the server have tests, each seen to fail without its fix:

| Finding | Test |
|---|---|
| "Only on Google Play" was kept per app, so a newer version nobody had looked for was called that too, and not tried again soon | `TestPlayStoreIsAboutOneVersion` |
| The same was said although a second page of that version could not be looked at | `TestPlayStoreIsNotFinalWhileTheOtherPageIsOutOfReach` |
| An app behind a browser check counted twice, so three of them paused all others | `TestASecondCheckForTheSameAppIsNotCounted` |
| An old version behind a browser check was called missing because the newest 90 releases do not show it | `TestAnOldVersionBehindABrowserCheckIsNotCalledMissing` |
| A version that needs a newer Android than the TV has was called missing | `TestBlockedMeansNothingElseIsWrong`, `TestSDKTooOldIsNotReportedAsNoBuild` |
| On the TV, the alarm behind a retry could stop the check it had just started; so could a second job (found while fixing the first) | none: the two have to meet within moments, which was not seen on a device |

The whole device run passed once more after this on Android 11, 12, 13 and 14, as did the update from version 27 on 14.

### Outstanding

- **The Clone Netflix patch needs the original Netflix on the TV.** In the emulator the clone crashed each time the original was missing and opened when it was back (README).
- **Netflix with the ad patches does not open on the Android 14 emulator; without them it does, and so does the original.** It stops as the patch loads its injection library (Frida), inside the emulator's ARM translation.
  Whether it opens on a real TV was not checked here. Patched Prime Video does open on 14.
- **No real TV was used**, so makers' own changes to Android (Shield, onn) are not covered by this round; nor is a whole day in standby (half an hour of forced Doze on the emulator is, above).
- Five apps were not downloaded (above). FlareSolverr was not started; its client is tested against a pretend one.
- The real Telegram service was not used. The arm64 image was not built here (CI does).
