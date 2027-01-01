# Phase 0 — development environment

- [x] Audit repository build/test/release files and Fedora host tools.
- [x] Inventory Go, JDK, Android SDK, Morphe, lint, and optional services.
- [x] Define isolated `.local` data, fake-agent checks, and mock-based workflow.
- [x] Write `DEVELOPMENT_ENVIRONMENT.md` with host audit, inventory, installation checklist, and commands.
- [x] Verify citations and run the uncached Go race suite; `race_exit=0`.
- [x] Install the checklist and pass the second environment verification.

Routine work is done directly. `claude-delegate` was called once from this
repository for the repo-local tool-layout and mandatory/optional design review.
Its useful recommendation was to keep tools and data under an ignored `.local/`;
the repository's own Java 21 CI/Docker runtime remains the Morphe parity target.

Post-install evidence: Fedora Go tests and the race suite exited 0; Fedora
`golangci-lint` 2.15.0 returned `0 issues`; Java 25 passed the API-30 check and
built a signed APK; the built-APK parity test and full race suite with
`TVAGENT_APK` passed; Morphe v2.9.0 with patches v2.8.0 printed `list-patches:
ok` and `patch: ok` on Java 25. The isolated server on `127.0.0.1:18093`
returned health `ok`, agent ping, and a byte-identical local APK. No application
source or `tvagent/version` was changed.

User preference recorded after the document: use **dnf/stock Fedora packages
where possible**. Fedora `java-25-openjdk-devel` is the stock local JDK option;
the manual exceptions were Temurin 21 for exact CI parity, Android SDK components,
the Morphe jar, and optional exact-version tools. All required manual tools are
now installed; Temurin 21, lint v2.16.0, and FlareSolverr remain optional.

## Current engineering mission

- [x] Telegram notification policy (handed over, then reviewed and extended).
- [x] Delivery, state and key safety; recovery from restarts, damage and hangs.
- [x] Health of each TV, shared by the alerts and the page; install history.
- [x] TV app version 29: resumable downloads and fuller reports.
- [ ] Independent review of the commits after `ce5b61c`.
- [ ] Try version 29 on a real TV (steps in `IMPROVEMENT_LOG.md`).
