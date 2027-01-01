# Development environment — Morphe TV Patcher

Phase 0 audit, 2027-01-01. Repository: `~/git/morphe-tv-patcher`.
Run commands from the checkout; `ROOT="$(git rev-parse --show-toplevel)"` gives an
absolute root without hard-coding a home directory. No application source was
changed, no production server or TV was used, and no system package was installed
during the audit. `PLAN.md` and this document are the only intended new files.

## Short answer

For a full local environment, use **dnf first** and these manual exceptions:

1. **Java:** prefer Fedora's `java-25-openjdk-devel` package for local `javac`
   and the Java-22+ tests. A real Morphe v2.9.0 patch check passed on Fedora
   Java 25 with Morphe patches v2.8.0. Install **Temurin JDK 21.0.13.1+2** only
   when you want exact CI runtime parity. [2]
2. **Android command-line tools 24.0** (archive
   `commandlinetools-linux-17093898_latest.zip`), then these SDK packages under
   the repo-local SDK: `platforms;android-30`, `platforms;android-35`, and
   `build-tools;35.0.0`. The first two platforms are explicit CI requirements;
   the build-tools package supplies `aapt2`, `d8`, `zipalign`, and `apksigner`. [1]
3. **Morphe CLI v2.9.0** jar, pinned by SHA-256, under `.local/morphe` for real
   patching. The current release asset and digest are listed below. [3]
4. **Optional:** `golangci-lint` v2.16.0 for the lint check, Docker/Compose or
   the already installed Podman for image smoke tests, and FlareSolverr only
   when APKMirror's direct route is blocked.

Already usable on this host: Go 1.27.5 (the current checkout builds and its
race tests pass with `GOTOOLCHAIN=local`), GCC/G++, Make, git, `gh`, curl, zip,
unzip, jq, Java 27/25 for the Morphe smoke probe, and Podman 6.2.1. **No
Gradle, Android Studio, NDK, emulator, ADB, or real TV is required for the normal
local build/test path.**

## 1. What the project actually is

### Go server

- Module: `github.com/sloccy/morphe-tv-patcher`; `go.mod` declares
  `go 1.26.12`. CI uses `actions/setup-go` with `go-version-file: go.mod`, so the
  module directive, not an arbitrary host version, is the CI toolchain source.
- The only Go module requirements are `golang.org/x/net v0.62.0` and indirect
  `golang.org/x/sys v0.49.0`; `go mod download`/`go mod verify` handle them. There
  is no separate Node or Python application dependency.
- The main binary supports `run`, `once`, `fetch`, `resolve`, `digest`,
  `healthcheck`, and `version`. A normal local build is:

  ```bash
  cd "$ROOT"
  mkdir -p "$ROOT/.local/bin"
  GOTOOLCHAIN=local go build -o "$ROOT/.local/bin/tv-patcher" .
  "$ROOT/.local/bin/tv-patcher" version
  ```

  The audit build succeeded and printed `tv-patcher dev (unknown)`.
- `run` starts the web UI and scheduler; `once` performs one pass; `once
  --no-device` builds/patches without recording a TV; `fetch` downloads and
  verifies one app. Use `once` or the web **Run now** action during development,
  not the default six-hour production schedule.
- The server shells out to `java -jar "$MORPHE_JAR" ...` for Morphe patching and
  looks for `apksigner` on `PATH` for `apksigner verify --print-certs`. Go tests
  replace those external operations with fakes; real patching/signature checks
  need the tools below. `ALLOW_UNVERIFIED_SIGNATURES=true` is only a backend-only
  fallback when no `apksigner` is available; it is not the recommended full setup.
- The Docker build uses `CGO_ENABLED=0` for the server. Race tests need CGO, so
  use `CGO_ENABLED=1` for `go test -race` and `CGO_ENABLED=0` for the image-like
  server build; do not confuse the two.

### Android TV agent

- There is **no Gradle wrapper, Gradle build file, Gradle test task, or Android
  lint task** in this checkout. `tvagent/build.sh` is the build entry point; it
  uses the Android SDK command-line tools directly, `javac --release 11`, `d8`,
  `zip`, `zipalign`, `apksigner`, and `keytool`.
- `tvagent/check-min-sdk.sh` requires both `platforms;android-30` and
  `platforms;android-35` (unless `TVAGENT_PLATFORM` is deliberately overridden).
  CI installs both. `build.sh` defaults to `android-35`; do not let a preview
  API 37 platform become the default on a development machine. The app supports
  Android 11/API 30 and newer calls are isolated in `Newer.java`.
- The normal build signs with `TVAGENT_KEYSTORE` and `TVAGENT_KEYSTORE_PASS`, or
  falls back to a throw-away key. A throw-away key works for a debug APK but a TV
  must uninstall the old app before taking it. Use a persistent repo-local dev
  key for update testing. CI uses `TVAGENT_KEYSTORE_B64`; local builds use the
  file path variable instead.
- `tvagent/version` contained **27** at audit and is now **28** for the
  Telegram-policy change. CI requires a version bump when
  `AndroidManifest.xml`, `tvagent/src`, or `tvagent/res` changes; do not change
  application code or the version in Phase 0.
- The Dockerfile requires a prebuilt `tvagent/out/tvagent.apk`; `tvagent/out/`
  is gitignored. Build the agent before building the image.

### CI and release architecture

- CI runs `golangci-lint`, `go test -race ./...`, the Android build and minimum
  SDK check, a Morphe CLI check with **Temurin Java 21**, native amd64/arm64 image
  builds, and a published-image smoke test. The Morphe job explicitly uses
  `actions/setup-java` with `distribution: temurin` and `java-version: "21"`.
- The Dockerfile builder is `golang:1.26-trixie` with `GOTOOLCHAIN=auto`; the
  runtime is `eclipse-temurin:21-jre-noble` plus Debian `apksigner`. The image
  expects `/opt/morphe/morphe.jar` and `/opt/tvagent/tvagent.apk`.
- CI resolves the latest Morphe CLI release and checksum dynamically. Local
  pinning makes development repeatable; it does not make patch releases
  immutable. The patch source and Morphe CLI are intentionally allowed to
  float in CI, so record the versions used when debugging a behavior change.

## 2. Host audit (read-only except Go's module cache)

| Item | Observed on 2027-01-01 |
|---|---|
| OS | Fedora Linux 45 (KDE Plasma Desktop Edition), x86_64; kernel `7.3.11-300.fc45.x86_64`. |
| Capacity | `/home` filesystem: 1.9 TiB total, 280G used, **1.6 TiB available**, 15% used. RAM snapshot: 60Gi total, about **27Gi available**; swap 8Gi total. These are snapshots, not requirements. |
| Go | `~/.local/bin/go`, `go version go1.27.5 linux/amd64`; host default `GOTOOLCHAIN=auto`. The module declares `go 1.26.12`. Audit tests/build used `GOTOOLCHAIN=local` to avoid an automatic toolchain switch. |
| Go cache side effect | The audit's module downloads populated `~/go/pkg/mod` (24M). Future development should set `GOPATH`/`GOMODCACHE` under `.local` as shown below. |
| Java | `java` and `javac` resolve to a user-local **Temurin 27.0.1.1+4** under `~/.local/share/ai-stack`; `/usr/bin/java` is OpenJDK **25.0.5.1**. No JDK 21 is installed. The system Java 25 directory has a JRE/keytool, not a usable `javac`. `JAVA_HOME` and `ANDROID_HOME` are unset. |
| Android | No `ANDROID_HOME`/`ANDROID_SDK_ROOT`, no usual SDK directory, and no `adb`, `aapt2`, `d8`, `zipalign`, `apksigner`, `sdkmanager`, `avdmanager`, or `emulator` on `PATH`. |
| Gradle | `gradle` and `gradlew` are absent; no Gradle files were found. This is not a missing requirement for the current agent build. |
| Containers | `docker` and `docker-compose` are absent. `podman version 6.2.1` is installed, but `podman compose version` reports that no Compose provider is installed. |
| Compilers/utilities | GCC/G++ 16.2.1 and GNU Make 4.4.1 are present; git, `gh`, curl, zip, unzip, jq, and Python are present. `cmake`, `goimports`, `staticcheck`, `govulncheck`, and `golangci-lint` are absent. |
| Go checks | `GOTOOLCHAIN=local go test ./...` and `GOTOOLCHAIN=local go test -race ./...` both exited 0 with the installed Go toolchain. The Java-22+ ContentID and version-comparison tests passed with JDK 27. `TestTheBuiltAPKIsTheAgent` skips with `TVAGENT_APK is not set` when no APK is supplied. |
| Morphe probe | The pinned v2.9.0 jar downloaded to scratch passed its SHA-256 check. Both Temurin 27 and system Java 25 printed `Morphe Desktop v2.9.0` for `--version`; `patch --help` still listed the options used by the server. No real app patch was run in Phase 0. |

## 3. Dependency inventory

The installation checklist below gives the exact commands. “Mandatory” means
required for the stated full-local/CI-parity path, not for every Go unit test.

| Tool/component | Required or recommended version | Why | Host status / compatibility | Checklist |
|---|---|---|---|---|
| Go toolchain | Module directive `go 1.26.12`; CI follows `go.mod` | Compile, test, vet, race detector | Go 1.27.5 is installed and passed the current build/tests with `GOTOOLCHAIN=local`; it is newer, not the exact CI pin | A1; optional exact pin in B2 |
| Go modules | `golang.org/x/net v0.62.0`, `golang.org/x/sys v0.49.0` (indirect) | Server HTTP/network dependencies | Not installed as system packages; Go downloads them | A1 / repo-local Go env |
| C/C++ toolchain | Existing GCC/G++ 16.2.1; Make 4.4.1 | CGO and race detector | Already installed and usable | A2 |
| Temurin JDK | **21.0.13.1+2 recommended for CI/runtime parity**; Java 22+ only for avoiding test skips | Morphe CLI, `javac`, `keytool`, APK signing | JDK 27 and JRE 25 exist; Morphe smoke passed on both, but CI/Docker use Java 21 and Java 25 lacks `javac` | B1 |
| Android command-line tools | **24.0**, archive `commandlinetools-linux-17093898_latest.zip` at audit | Install SDK platforms/build-tools; repo and CI use `sdkmanager` | Missing | C1 |
| Android platforms | `platforms;android-30` **and** `platforms;android-35` | Minimum-SDK parity check and API 35 compile target | Missing | C2 |
| Android build-tools | **`build-tools;35.0.0` recommended pin** | `aapt2`, `d8`, `zipalign`, `apksigner` | Missing; Fedora `android-tools` only supplies adb/fastboot | C2/C3 |
| Android platform-tools | Optional `platform-tools` / `adb` | Manual TV smoke tests only | Missing; server never connects to a TV | D3 |
| Morphe CLI | **v2.9.0**, asset `morphe-desktop-2.9.0-all.jar`, SHA-256 `3da858a137836cf0c98499183320d8689a4df90c7fc62e560156ff6c9d4b54bd` at audit | Real `list-patches`/`patch` operations | Not installed; jar probe passed on Java 25/27, but CI parity remains Java 21 | C4 |
| `apksigner` | From the pinned Android build-tools package | Strict APK signature verification and agent signing | Missing; no Fedora `apksigner` package was found | C3; add build-tools to `PATH` |
| golangci-lint | **v2.16.0 recommended local pin**; Fedora candidate `2.15.0-2.fc45` was also visible | `.golangci.yml` uses config version 2; CI action does not pin a version | Missing; no local lint result yet | D1 |
| Docker / Compose | Optional; Fedora candidates at audit: `docker-cli 29.10.2-1.fc45`, `docker-compose 5.8.1-1.fc45`, Buildx/BuildKit packages | Image smoke and optional Compose integration | Docker absent; Podman 6.2.1 present without Compose provider | D2 |
| FlareSolverr | Optional `ghcr.io/flaresolverr/flaresolverr:latest`; pin a digest for reproducibility | Cloudflare/APKMirror fallback | Not running; not needed for unit tests | D4 |
| Android Studio, Gradle, NDK, emulator, real TVs | **Not required** | Convenience only; no Gradle tests or instrumented tests exist | Not installed | D5 — avoid unnecessary infrastructure |
| `goimports`, `staticcheck`, `govulncheck`, `pygount` | Optional developer conveniences | Direct formatting/analysis/LOC inspection | Missing; not required by the application | D6 |

### External version references

The Android repository XML was queried directly and contains all four package
IDs `platforms;android-30`, `platforms;android-35`, `build-tools;35.0.0`, and
`platform-tools`. [1] Google currently marks `sdkmanager` deprecated in favor of
the Android CLI, but it is still shipped and is what this repository/CI invokes;
pin the tools rather than silently changing to a different CLI. [4] The Temurin
URL and checksum below come from Adoptium's x64 Linux JDK 21 API response. [2]
The Morphe asset URL/digest below comes from GitHub's latest-release API. [3]

## 4. Installation checklist

All manual tools go under `$ROOT/.local`; add `/.local/` to both `.gitignore`
and `.dockerignore` before creating it. Otherwise the JDK/SDK/module trees can
be copied into the Docker build context and appear as untracked files. System
package commands are proposals for the user to approve; the audit did not run
them.

### Fedora-first commands (preferred)

Use **dnf/stock Fedora repos wherever an option exists**. The manual installs in
B1/C1–C4/D1 are only the exceptions: no Fedora Java 21 package, no Android
platform/build-tools packages, no Morphe jar, and an optional exact lint pin.

```bash
# Base/system tools; most are already installed on this host.
sudo dnf install gcc gcc-c++ make git-core curl zip unzip jq ca-certificates

# Fedora's stock Java 25 JDK for local javac/keytool and Java-22+ tests.
# This is the dnf-first alternative to the manual Temurin 21 install.
sudo dnf install java-25-openjdk java-25-openjdk-headless java-25-openjdk-devel
export JAVA_HOME=/usr/lib/jvm/java-25-openjdk
export PATH="$JAVA_HOME/bin:$PATH"
javac -version

# Optional Fedora packages; omit any you do not want.
# golang: Fedora 1.27.5-2.fc45 (the existing user-local Go already works).
# gh: Fedora 2.104.0-1.fc45; android-tools: adb/fastboot only, not APK build tools.
# golangci-lint: Fedora 2.15.0-2.fc45; verify it against .golangci.yml.
sudo dnf install golang gh golangci-lint android-tools

# Optional Docker/Compose/Buildx; Podman already works for a single image.
sudo dnf install docker-cli docker-compose docker-buildx docker-buildkit
docker --version
docker compose version
```

For Fedora Java 25, use `/usr/lib/jvm/java-25-openjdk/bin` explicitly if the
user-local JDK 27 is still first on `PATH`. Keep the manual Temurin 21 install in
B1 only for exact CI runtime parity. A real Morphe patch check passed on Fedora
Java 25 with Morphe v2.9.0 and patches v2.8.0; see section 11. Fedora
`android-tools` does not replace C1/C2's SDK platforms and build-tools.

### A. Already installed and compatible

#### A1. Go 1.27.5 — no install for this checkout

- **Version/status:** `go1.27.5 linux/amd64`; current build and race tests passed
  with `GOTOOLCHAIN=local`. The module still declares `go 1.26.12`, and CI uses
  that file to select its toolchain.
- **Use:** quick local development; for exact CI parity use the module-selected
  toolchain or pin Go 1.26.12 separately.
- **Repo-local Go environment:**

  ```bash
  cd "$ROOT"
  export GOPATH="$ROOT/.local/go"
  export GOMODCACHE="$GOPATH/pkg/mod"
  export GOBIN="$ROOT/.local/bin"
  export GOTOOLCHAIN=local
  go mod download
  go mod verify
  go version
  ```

- **Verification:** `go version` should report a Go 1.26.12-or-newer toolchain;
  `GOTOOLCHAIN=local go test ./...` is the quick check. Do not set
  `CGO_ENABLED=0` for the race test. If a later `go.mod` raises the directive
  beyond the installed toolchain, use `GOTOOLCHAIN=auto` (as the Dockerfile
  does) or install the requested toolchain; `local` is for this audited checkout.

#### A2. GCC/G++, Make, git, gh, curl, zip, unzip, jq — no install

- Existing GCC/G++ 16.2.1 and GNU Make 4.4.1 are sufficient for CGO/race tests.
- `gh` is signed in; no token needs to be written into the document or commits.
- **Verification:**

  ```bash
  gcc --version | head -n 1
  make --version | head -n 1
  gh auth status
  zip -v | head -n 2
  ```

#### A3. Existing Java 25/27 — useful smoke tools, not the CI parity target

- The pinned Morphe jar's SHA-256 check passed, and both installed runtimes
  printed `Morphe Desktop v2.9.0` for `--version`; `patch --help` exposed the
  required patch options. This is evidence that the jar can launch, not a real
  patch or CI-equivalence test.
- Keep these runtimes for the Java-22+ Go parity tests if desired. Use the JDK
  21 installation in B1 for the reproducible Morphe/APK runtime path.

### B. Needs upgrading or an explicit pin

#### B1. Temurin JDK 21.0.13.1+2 — recommended repo-local install

- **Why:** CI's Morphe job and the Dockerfile runtime both use Java 21. A JDK,
  not just a JRE, also supplies `javac` and `keytool` for the Android build.
- **Exact download at audit:** Adoptium `jdk-21.0.13.1+2`, Linux x64, SHA-256
  `bb8a93f9ae6e7a693b2b721e85dbeff26ae1a77447985a8d7afcdd9c7cf6222e`. [2]

  ```bash
  cd ~/git/morphe-tv-patcher && export ROOT="$PWD"
  export JDK21_SHA='bb8a93f9ae6e7a693b2b721e85dbeff26ae1a77447985a8d7afcdd9c7cf6222e'
  export JDK21_URL='https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/OpenJDK21U-jdk_x64_linux_hotspot_21.0.13.1_2.tar.gz'
  mkdir -p "$ROOT/.local/downloads" "$ROOT/.local/jdk-21"
  curl -fsSL "$JDK21_URL" -o "$ROOT/.local/downloads/temurin21.tar.gz"
  echo "$JDK21_SHA  $ROOT/.local/downloads/temurin21.tar.gz" | sha256sum -c -
  tar -xzf "$ROOT/.local/downloads/temurin21.tar.gz" \
    -C "$ROOT/.local/jdk-21" --strip-components=1
  export JAVA_HOME="$ROOT/.local/jdk-21"
  export PATH="$JAVA_HOME/bin:$PATH"
  "$JAVA_HOME/bin/java" -version
  "$JAVA_HOME/bin/javac" -version
  ```

- **Post-install verification:** `java -version` and `javac -version` must report
  21.0.13.1; then run `java -jar "$MORPHE_JAR" --version` after C4.
- **Java 22+ test coverage:** the host JDK 27 is already sufficient for the
  ContentID, version-comparison, and puppeteer tests. On a JDK 21-only machine
  those tests skip with `running several source files needs Java 22 or newer`;
  this is a coverage difference, not a build failure. Use any JDK 22+ first on
  `PATH` for those tests, or inspect `-v` output for skips.

#### B2. Optional exact Go 1.26.12 toolchain — no host upgrade required

- If exact CI reproducibility is wanted, install the wrapper repo-locally and
  let it download the module-selected toolchain; otherwise use the working host
  Go with `GOTOOLCHAIN=local` as in A1.

  ```bash
  cd ~/git/morphe-tv-patcher && export ROOT="$PWD"
  export GOBIN="$ROOT/.local/bin"
  go install golang.org/dl/go1.26.12@latest
  HOME="$ROOT/.local/home" "$ROOT/.local/bin/go1.26.12" download
  "$ROOT/.local/bin/go1.26.12" version
  ```

- **Verification:** `go1.26.12 version` should report `go1.26.12`; use it for a
  CI-parity build. This is optional because the current host toolchain already
  compiled and tested the checkout.

### C. Missing mandatory dependencies for the full local path

#### C1. Android command-line tools 24.0 — manual repo-local install

- **Package/archive:** `cmdline-tools;24.0`, Linux archive
  `commandlinetools-linux-17093898_latest.zip`; repository XML SHA-1
  `004febf4fc1c08a429c3a8bb9811ce5b48c69652`. [1]
- **Why:** `sdkmanager` is the tool used by CI and `check-min-sdk.sh`; Google
  marks it deprecated but it is still shipped. [4]

  ```bash
  cd ~/git/morphe-tv-patcher && export ROOT="$PWD"
  export ANDROID_HOME="$ROOT/.local/android-sdk"
  export ANDROID_SDK_ROOT="$ANDROID_HOME"
  export CT_ARCHIVE='commandlinetools-linux-17093898_latest.zip'
  export CT_SHA1='004febf4fc1c08a429c3a8bb9811ce5b48c69652'
  mkdir -p "$ROOT/.local/downloads" "$ANDROID_HOME/cmdline-tools"
  curl -fsSL "https://dl.google.com/android/repository/$CT_ARCHIVE" \
    -o "$ROOT/.local/downloads/$CT_ARCHIVE"
  echo "$CT_SHA1  $ROOT/.local/downloads/$CT_ARCHIVE" | sha1sum -c -
  unzip -q "$ROOT/.local/downloads/$CT_ARCHIVE" -d "$ANDROID_HOME/cmdline-tools"
  mv "$ANDROID_HOME/cmdline-tools/cmdline-tools" "$ANDROID_HOME/cmdline-tools/latest"
  export PATH="$ANDROID_HOME/cmdline-tools/latest/bin:$PATH"
  "$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" --list | head -n 20
  ```

- **Post-install verification:** `sdkmanager --list` should succeed and list the
  packages in C2. If `latest` already exists, skip the unpack/mv steps rather
  than overwriting it.

#### C2. Android SDK platforms and build-tools — mandatory for agent/CI parity

- **Exact packages:** `platforms;android-30`, `platforms;android-35`, and
  `build-tools;35.0.0`. The repository XML confirms these package IDs are
  available. [1] `build.sh` can fall back to another installed platform, but the
  CI check explicitly asks for both platforms; use the explicit pair.

  ```bash
  export ANDROID_HOME="$ROOT/.local/android-sdk"
  export ANDROID_SDK_ROOT="$ANDROID_HOME"
  export PATH="$ANDROID_HOME/cmdline-tools/latest/bin:$PATH"
  yes | "$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" \
    --sdk_root="$ANDROID_HOME" --licenses >/dev/null
  "$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" \
    --sdk_root="$ANDROID_HOME" \
    'platforms;android-30' 'platforms;android-35' 'build-tools;35.0.0'
  ```

- **Environment/PATH:** use absolute paths; `build.sh` changes into `tvagent`, so
  a relative `TVAGENT_KEYSTORE` is not reliable.

  ```bash
  export TVAGENT_PLATFORM=android-35
  export PATH="$JAVA_HOME/bin:$ANDROID_HOME/build-tools/35.0.0:$PATH"
  test -f "$ANDROID_HOME/platforms/android-30/android.jar"
  test -f "$ANDROID_HOME/platforms/android-35/android.jar"
  test -x "$ANDROID_HOME/build-tools/35.0.0/aapt2"
  test -x "$ANDROID_HOME/build-tools/35.0.0/apksigner"
  ```

- **Post-install verification:** the two `test -f` commands and two `test -x`
  commands must succeed; then run `tvagent/check-min-sdk.sh`.

#### C3. `apksigner` — supplied by build-tools, not Fedora `android-tools`

- Fedora's `android-tools 37.0.1-1.fc45` package contains `adb`/`fastboot`, not
  the APK build tools. Use the build-tools binary installed in C2 and put its
  directory on `PATH` for the Go server's `exec.LookPath("apksigner")`.

  ```bash
  export PATH="$ANDROID_HOME/build-tools/35.0.0:$PATH"
  apksigner --version
  ```

- **Optional backend-only alternative:** `ALLOW_UNVERIFIED_SIGNATURES=true`
  permits runs without `apksigner`, but then signature verification is not
  cryptographic. Leave it false for the recommended environment.

#### C4. Morphe CLI v2.9.0 jar — manual repo-local install

- **Why:** real list/patch operations invoke `java -jar`; Go unit tests mock this
  boundary. The Dockerfile checks that the CLI still accepts `-p`, `-r`, `-o`,
  `--keystore`, `--striplibs`, `--options-file`, `-e`, and `-d`.
- **Pinned asset at audit:** `morphe-desktop-2.9.0-all.jar`, SHA-256
  `3da858a137836cf0c98499183320d8689a4df90c7fc62e560156ff6c9d4b54bd`. The
  `morphe-cli` release URL currently redirects to `MorpheApp/morphe-desktop`;
  GitHub's redirect is valid. [3]

  ```bash
  cd ~/git/morphe-tv-patcher && export ROOT="$PWD"
  export MORPHE_VERSION='v2.9.0'
  export MORPHE_SHA256='3da858a137836cf0c98499183320d8689a4df90c7fc62e560156ff6c9d4b54bd'
  export MORPHE_URL="https://github.com/MorpheApp/morphe-cli/releases/download/${MORPHE_VERSION}/morphe-desktop-${MORPHE_VERSION#v}-all.jar"
  mkdir -p "$ROOT/.local/morphe" "$ROOT/.local/downloads"
  curl -fsSL "$MORPHE_URL" -o "$ROOT/.local/morphe/morphe.jar"
  echo "$MORPHE_SHA256  $ROOT/.local/morphe/morphe.jar" | sha256sum -c -
  export MORPHE_JAR="$ROOT/.local/morphe/morphe.jar"
  export JAVA_HOME=/usr/lib/jvm/java-25-openjdk
  export PATH="$JAVA_HOME/bin:/usr/bin:/usr/sbin:$PATH"
  java -jar "$MORPHE_JAR" --version
  java -jar "$MORPHE_JAR" patch --help 2>&1 | grep -E -- '(-p|-r|-o|keystore|striplibs|options-file)' | head -n 20
  ```

- **Post-install verification:** checksum `OK`, `Morphe Desktop v2.9.0`, and the
  patch options in help. A real patch was subsequently run on Fedora Java 25
  with Morphe patches v2.8.0; see section 11. The original audit did not run it.
- **Isolation:** keep the jar and its adjacent `morphe-data` under `.local`;
  `morphe.AdoptKeystore` copies Morphe's generated keystore to
  `$DATA_DIR/keystore/morphe.keystore`. Back that keystore up; losing it changes
  app signing identity.

### D. Optional development tools

#### D1. golangci-lint — Fedora package works; v2.16.0 optional for latest CI parity

- **Why:** `.golangci.yml` is config version 2 and CI runs
  `golangci/golangci-lint-action@v10` without a `version:` input. Fedora's
  `golangci-lint 2.15.0-2.fc45` was installed and `golangci-lint run` returned
  `0 issues` (exit 0) on 2027-01-01. Use it for local development; v2.16.0 is
  only an optional latest-release pin. CI still does not specify a version.
- **Repo-local install:**

  ```bash
  cd ~/git/morphe-tv-patcher && export ROOT="$PWD"
  export GOPATH="$ROOT/.local/go"
  export GOMODCACHE="$GOPATH/pkg/mod"
  export GOBIN="$ROOT/.local/bin"
  go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
  "$ROOT/.local/bin/golangci-lint" version
  ```

- **Verification/run:** Fedora's package reported version 2.15.0 and
  `golangci-lint run` returned `0 issues.` If you install the manual v2.16.0
  instead, verify that version and run the same command.

#### D2. Docker/Compose — optional image smoke, not unit-test infrastructure

- **Already usable alternative:** Podman 6.2.1 can build/run one image without
  Compose. For Dockerfile `HEALTHCHECK` compatibility, use
  `podman build --format docker`; the audit found no Compose provider.
- **If Docker is wanted:** the Fedora candidates at audit were
  `docker-cli-29.10.2-1.fc45`, `docker-compose-5.8.1-1.fc45`,
  `docker-buildx-0.39.1-1.fc45`, and `docker-buildkit-0.35.2-1.fc45`.

  ```bash
  sudo dnf install docker-cli docker-compose docker-buildx docker-buildkit
  docker --version
  docker compose version
  ```

- **Verification:** after building the APK and supplying Morphe build args,
  `docker build -t tv-patcher-dev .` (or the Podman equivalent), then run the
  image on a non-production port and check `/api/health`, `/agent/ping`, and
  `/agent.apk`. Do not make Docker a prerequisite for `go test -race ./...`.

#### D3. Android platform-tools / adb — optional manual TV checks

- **Only needed for manual device installation**, not for the server or APK
  build. The server never connects to a TV; ADB is a hand-run debugging tool.

  ```bash
  "$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" \
    --sdk_root="$ANDROID_HOME" 'platform-tools'
  export PATH="$ANDROID_HOME/platform-tools:$PATH"
  adb version
  ```

- An emulator, system image, NDK, and Android Studio are not needed for the
  current scripts. Add them only if instrumented Android tests are introduced.

#### D4. FlareSolverr — optional Cloudflare fallback

- **Version:** CI's live checks use `ghcr.io/flaresolverr/flaresolverr:latest`;
  pin the image digest for a repeatable local setup. It is not needed for mocked
  Go tests or for apps already in the drop folder/cache.

  ```bash
  podman run -d --name flaresolverr -p 127.0.0.1:8191:8191 \
    ghcr.io/flaresolverr/flaresolverr:latest
  export FLARESOLVERR_URL='http://127.0.0.1:8191'
  # Force the fallback when testing it:
  export APKMIRROR_DIRECT_DISABLED=true
  curl -sf http://127.0.0.1:8191/ >/dev/null
  ```

#### D5. Tools to avoid unless the project grows

- **Gradle:** no wrapper/build files; `tvagent/build.sh` is the build.
- **Android Studio:** not needed; install the exact SDK packages in C1/C2.
- **NDK/emulator/real TVs:** no normal build or test dependency; fake agents and
  Go tests cover the update lifecycle without hardware.
- **qemu-user-static:** only for emulating an arm64 image on x86_64; CI builds
  arm64 natively on its arm runner, so it is not a core local requirement.

#### D6. Optional analysis/inspection tools

- `goimports`, `staticcheck`, `govulncheck`, and `pygount` are conveniences, not
  application dependencies. `gofmt` comes with Go; golangci-lint provides the
  CI lint path. Install them only when directly used.

## 5. Isolated local configuration

Source this from anywhere inside the checkout after the tools are installed.
The important property is that **all mutable state is below `.local`**, not that
the commands merely happen to use a different port.

```bash
cd ~/git/morphe-tv-patcher && export ROOT="$PWD"
export LOCAL="$ROOT/.local"
export ANDROID_HOME="$LOCAL/android-sdk"
export ANDROID_SDK_ROOT="$ANDROID_HOME"
export JAVA_HOME=/usr/lib/jvm/java-25-openjdk
export PATH="$JAVA_HOME/bin:$ANDROID_HOME/build-tools/35.0.0:/usr/bin:/usr/sbin:$PATH"

# Keep Go modules, binaries, Java/Morphe preferences, data, and keys in .local.
export GOPATH="$LOCAL/go"
export GOMODCACHE="$GOPATH/pkg/mod"
export GOBIN="$LOCAL/bin"
export GOTOOLCHAIN=local
export HOME="$LOCAL/home"
export DATA_DIR="$LOCAL/data"
export MORPHE_JAR="$LOCAL/morphe/morphe.jar"
export TVAGENT_APK="$ROOT/tvagent/out/tvagent.apk"
export TVAGENT_KEYSTORE="$LOCAL/keys/tvagent-dev.p12"
export TVAGENT_KEYSTORE_PASS='tvagent'   # local-only; .local is not committed

# Loopback only; no second public listener and no real Telegram chats.
export WEB_BIND='127.0.0.1'
export WEB_PORT='18093'
export PUBLIC_PORT='0'
export TELEGRAM_BOT_TOKEN=''
export TELEGRAM_CHAT_ID=''
export GITHUB_TOKEN=''
export FLARESOLVERR_URL=''
export ALLOW_UNVERIFIED_SIGNATURES='false'

mkdir -p "$LOCAL"/{data,home,keys,morphe,go,bin}
# Source patch repositories only on the first run with a fresh DATA_DIR.
# Leave PATCHES_REPO unset to use the code default, or choose one deliberately:
# export PATCHES_REPO='MorpheApp/morphe-patches'
```

Before using `.local`, add these ignore rules (recommended Phase 0 improvement,
not application code):

```gitignore
# .gitignore and .dockerignore
/.local/
```

`PATCHES_REPO` seeds sources only on the first run; subsequent source choices
live in `$DATA_DIR/state/settings.json`. The code default is
`ajstrick81/morphe-androidtv-patches`, while CI's Morphe smoke uses
`MorpheApp/morphe-patches`; choose deliberately rather than assuming they are
the same source. No production credentials are requested by this configuration.

### Persistent local TV-agent signing key

Use the Fedora Java 25 `keytool` (or Temurin 21 if you installed it for CI
parity), and use an absolute keystore path because `build.sh` changes directory:

```bash
cd ~/git/morphe-tv-patcher && export ROOT="$PWD"
export JAVA_HOME=/usr/lib/jvm/java-25-openjdk
mkdir -p "$ROOT/.local/keys"
if [ ! -f "$ROOT/.local/keys/tvagent-dev.p12" ]; then
  "$JAVA_HOME/bin/keytool" -genkeypair \
    -keystore "$ROOT/.local/keys/tvagent-dev.p12" -storetype PKCS12 \
    -alias k -keyalg RSA -keysize 2048 -validity 10000 \
    -dname 'CN=TV Patcher local dev' -storepass tvagent -keypass tvagent
fi
"$JAVA_HOME/bin/keytool" -list -keystore "$ROOT/.local/keys/tvagent-dev.p12" \
  -storepass tvagent
```

Keep this key for all local agent builds so a TV can take updates in place. It is
a development key, not the CI/production `TVAGENT_KEYSTORE_B64` secret.

## 6. Backend build, test, and lint instructions

```bash
cd "$ROOT"
export GOPATH="$ROOT/.local/go"
export GOMODCACHE="$GOPATH/pkg/mod"
export GOBIN="$ROOT/.local/bin"
export GOTOOLCHAIN=local

# Fast unit tests; external Java/network/Telegram dependencies are faked.
CGO_ENABLED=1 go test ./...
CGO_ENABLED=1 go test -race ./...

# CI-like compile check; the image build uses CGO_ENABLED=0.
CGO_ENABLED=0 go build -trimpath -o "$ROOT/.local/bin/tv-patcher" .
"$ROOT/.local/bin/tv-patcher" version

# Optional direct static analysis; golangci-lint is the CI lint path.
go vet ./...
# golangci-lint run
```

The audit's actual results were a successful scratch build with output
`tv-patcher dev (unknown)` and exit 0 for both Go test commands. With the host
JDK 27, these targeted Java parity tests passed:

```bash
go test -count=1 -run \
  'TestTheAppsContentIDMatchesTheServers|TestTheAppComparesTheAPKsOwnVersion|TestThePuppeteersClickRules' \
  -v ./internal/agentapi
```

Without an APK, the built-APK test intentionally skips:

```bash
env -u TVAGENT_APK go test -count=1 -run TestTheBuiltAPKIsTheAgent -v ./internal/agentapi
# TVAGENT_APK is not set
```

After building the agent, run it explicitly:

```bash
TVAGENT_APK="$ROOT/tvagent/out/tvagent.apk" \
  go test -count=1 -run TestTheBuiltAPKIsTheAgent -v ./internal/agentapi
```

## 7. Android build, test, and lint instructions

```bash
cd ~/git/morphe-tv-patcher && export ROOT="$PWD"
export ANDROID_HOME="$ROOT/.local/android-sdk"
export ANDROID_SDK_ROOT="$ANDROID_HOME"
export JAVA_HOME=/usr/lib/jvm/java-25-openjdk
export TVAGENT_PLATFORM=android-35
export PATH="$JAVA_HOME/bin:$ANDROID_HOME/build-tools/35.0.0:/usr/bin:/usr/sbin:$PATH"
export TVAGENT_KEYSTORE="$ROOT/.local/keys/tvagent-dev.p12"
export TVAGENT_KEYSTORE_PASS='tvagent'

# API 30 compatibility check; requires both platform jars installed in C2.
tvagent/check-min-sdk.sh

# Build and sign tvagent/out/tvagent.apk; no Gradle command is involved.
tvagent/build.sh

# Check package, permissions, version, and the agent API parity.
TVAGENT_APK="$ROOT/tvagent/out/tvagent.apk" \
  go test -count=1 -run TestTheBuiltAPKIsTheAgent -v ./internal/agentapi

# Optional direct signature inspection.
"$ANDROID_HOME/build-tools/35.0.0/apksigner" verify --print-certs \
  "$ROOT/tvagent/out/tvagent.apk"
```

There is no `./gradlew test` or `./gradlew lint` today. The local equivalents
are `check-min-sdk.sh`, the Go agent API/parity tests, and `apksigner verify`.
If Android instrumented tests are added later, an emulator/system image and ADB
become optional additional infrastructure; they are not Phase 0 requirements.

## 8. Local integration testing strategy

### Fast, hermetic unit tests

The existing Go tests already use `httptest` servers and fake dependencies for
GitHub release responses, APKMirror pages/downloads, Telegram, Morphe, and
verification. They cover repository failures, failed downloads, cached last-good
patch bundles, failed apps not holding back other apps, and notification
success/refusal. Run them with `go test -race ./...`; do not add Docker or real
Telegram chats for this level.

The patch bundle downloader writes `dest + ".part"`, checks the size, and renames
atomically. A dropped input file is written to a temporary file and renamed only
after verification, so an interrupted write is not picked up as complete.

### Full native app with isolated data

1. Install C1–C4 and source the isolated environment in section 5.
2. Build the server and agent as in sections 6–7.
3. Start the server in the background, not against production:

   ```bash
   cd "$ROOT"
   "$ROOT/.local/bin/tv-patcher" run >"$ROOT/.local/server.log" 2>&1 &
   echo $! >"$ROOT/.local/server.pid"
   # Web UI: http://127.0.0.1:18093
   curl -sf http://127.0.0.1:18093/api/health
   curl -sf http://127.0.0.1:18093/agent/ping
   curl -sf http://127.0.0.1:18093/agent.apk -o "$ROOT/.local/agent.apk"
   ```

   The health endpoint's expected body is `ok`; `/agent/ping` is expected to
   contain `tv-patcher`. The full native run was not started during Phase 0, so
   these are post-install checks, not audit claims.
4. Use **Run now**, `once`, or `once --no-device --abi armeabi-v7a,armeabi` for
   patch-only development. Use a drop folder under
   `$DATA_DIR/work/input/<package>/` or the cache to avoid repeated downloads.
   A cached last-good patch bundle lets a repository outage fall back to the
   last good release; it does not make a first run offline.
5. Telegram can be disabled with empty token/chat (only logs). For automated
   transport tests, the Go tests inject `Telegram.API` with `httptest`; no real
   chat is needed.

### Fake TV agents and full update lifecycle

The server never connects to TVs. Add a small `scripts/fake_agent.py` using
Python's standard library (or `curl` + jq) to exercise:

- `POST /agent/enroll`, then `GET /agent/enroll/{id}` to collect the token;
- `GET /agent/manifest` and `GET /agent/wait` with the bearer token;
- `GET /agent/apk/{sha}` to download a candidate;
- `POST /agent/report` and `POST /agent/log` for install/result/debug reports.

A fake agent can report success, failure, or an interrupted download without
installing on a real TV. Loopback enrollments are **not auto-approved** by the
current `autoApprove` rule; approve the fake device once in the local UI, or add
a dev-only auto-approve setting. This is a real local-workflow pitfall to solve
in the recommended script/config improvements.

For a complete hermetic E2E test, add env-wired endpoints (recommended):

- `APKMIRROR_BASE_URL` → `apkmirror.Options.Base`;
- `GITHUB_API_URL` → `patches.APIBase` (currently a test-only package variable);
- `TELEGRAM_API_URL` → `notify.Telegram.API` (currently a test-only field).

At present those hooks exist for unit tests but `main.setup` does not expose
all of them as environment configuration. Until that small wiring change is
made, unit tests are hermetic but a full native app can still use the real
APKMirror/GitHub endpoints (and Telegram when it is configured). A mock HTTP
fixture server plus fake agents then covers download failure, repository
failure, interrupted update, retry, and successful publication without real TVs.

### Optional container smoke

Use Docker or Podman only for the image/runtime boundary: Java 21, Morphe jar,
`apksigner`, the baked-in agent APK, healthcheck, `/api/health`, `/agent/ping`,
and `/agent.apk`. CI already does this for published amd64/arm64 images; local
Docker-based integration is useful but not necessary for routine Go development.

## 9. Recommended developer tooling (in priority order)

| Improvement | Why it materially helps | Priority |
|---|---|---|
| Idempotent `scripts/bootstrap.sh` + repo-local `.local` toolchain | One command installs/verifies pinned JDK, SDK, Morphe, and lint tools without system drift | Do first |
| `Makefile` targets `bootstrap`, `test`, `race`, `lint`, `agent`, `run`, `once`, `e2e`, `docker-smoke` | Standardizes the CI checks locally; `make` is already installed | Do first |
| `.local/dev.env` + `/.local/` ignore rules | Guarantees isolated data, caches, keys, and no production Telegram/devices | Do first |
| Persistent `.local/keys/tvagent-dev.p12` | Tests in-place TV updates instead of uninstall/reinstall | Do first |
| `scripts/fake_agent.py` + mock HTTP fixtures | Exercises enroll → manifest → download → report → retry without hardware | High |
| Env overrides for APKMirror/GitHub/Telegram base URLs | Makes the full native app as hermetic as its unit tests | High |
| Local test signing key and automated notification tests | Catches signing/transport regressions without production secrets/chats | High |
| Docker image smoke / optional Compose | Catches Java/Morphe/apksigner/image issues; not needed for unit tests | Medium |
| FlareSolverr sidecar | Only useful for Cloudflare/APKMirror fallback testing | Optional |
| Android Studio, Gradle, NDK, emulator | Avoid unless adding Gradle/instrumented tests | Skip for now |

A `Makefile` should only clean `.local/data` and `tvagent/out`; it should never
delete production `/data`, user SDKs, or keys outside the checkout.

## 10. Known blockers and unresolved questions

1. **Android SDK was the hard build blocker at audit; it is now installed and
   verified.** C1/C2 installed API 30/API 35 and build-tools 35.0.0, and
   `tvagent/build.sh` produced a signed APK. No Gradle, NDK, or emulator
   substitute is needed.
2. **Java version has two roles.** CI/Docker use Java 21 for exact runtime
   parity; the Go Java-22+ tests skip on older Java. Fedora Java 25 successfully
   ran a real Morphe v2.9.0 patch check with patches v2.8.0, so Temurin 21 is
   optional for local development rather than a blocker.
3. **Morphe and patch releases float in CI.** The audit pins Morphe v2.9.0 and
   its digest for a repeatable local tool, but the patch repository/latest
   release can still change. Record `MorpheApp/morphe-cli` → `morphe-desktop`
   redirect behavior and re-check the Docker smoke when updating CI.
4. **Lint version is not pinned in CI.** Fedora 2.15.0 was verified locally
   with `0 issues`; choose whether to keep that package or pin v2.16.0/update
   the CI action explicitly.
5. **Docker/Compose is optional.** Docker is absent and Podman has no Compose
   provider. Use native/Podman single-image smoke first; don't add Compose just
   for unit tests.
6. **Full-app mocks need small wiring improvements.** `patches.APIBase`,
   `apkmirror.Options.Base`, and `Telegram.API` are test hooks, not all exposed
   through production environment configuration. Add the three dev URL overrides
   for a fully offline E2E run.
7. **Loopback fake agents need manual pairing.** `autoApprove` rejects loopback;
   approve once in the UI or add a dev-only setting. No real TV is needed after
   that.
8. **Signing/version state matters.** Without a persistent `TVAGENT_KEYSTORE`,
   `build.sh` uses a throw-away key and TVs must uninstall. `tvagent/version`
   was 27 at audit and is now 28 for the Telegram-policy change; CI enforces this.
9. **No Android unit-test/lint tasks exist.** Don't report `./gradlew test` or
   `./gradlew lint` as required checks; use the scripts and Go parity tests until
   such tasks are added.
10. **Audit resource numbers are snapshots.** Disk/RAM were ample at audit, but
    repo-local `.local` ignores and a bootstrap script are what make the setup
    reproducible on another Fedora machine.

## 11. Post-install corrections and second verification

- Run `cd ~/git/morphe-tv-patcher` before setting `ROOT`. Running
  `git rev-parse --show-toplevel` from `~` failed, left `ROOT` empty, and made
  the paths `/.local`; the resulting permission, curl-write, unzip, mv, and
  sha256sum errors were all cascading effects. `cd` into the checkout and use
  `export ROOT="$PWD"`, or run `git rev-parse --show-toplevel` there.
- `/.local/` was added to `.gitignore` and `.dockerignore` in this checkout so
  the SDK, JDKs, caches, keys, and data stay out of commits and the Docker
  context. `tvagent/out/` was already ignored.
- The first APK build used `TVAGENT_KEYSTORE_PASS=***` while the dev key was
  created with `tvagent`, causing `keystore password was incorrect`. Use the
  matching password (`tvagent` for `.local/keys/tvagent-dev.p12`) or change both
  together. The corrected build succeeded.
- Fedora `golangci-lint` 2.15.0-2.fc45 was run against this checkout:
  `lint_exit=0`, `0 issues.` No manual v2.16.0 install is needed for the current
  config; CI still does not explicitly pin its lint version.
- Fedora `/usr/bin/go` 1.27.5 also passed `GOTOOLCHAIN=local /usr/bin/go test
  ./...` with exit 0. If you want Fedora's Go rather than the user-local tool,
  use `/usr/bin/go` explicitly or put `/usr/bin` before the user-local paths.
- With `JAVA_HOME=/usr/lib/jvm/java-25-openjdk`, `tvagent/check-min-sdk.sh`
  printed `ok: nothing newer than API 30 outside Newer.java`. `tvagent/build.sh`
  then built `tvagent/out/tvagent.apk` (90,740 bytes, versionCode 28) with
  build-tools 35.0.0 and the persistent local dev key. The JDK 25 restricted-
  method messages from `apksigner` were warnings; signing and verification
  exited 0.
- `TestTheBuiltAPKIsTheAgent` passed with `TVAGENT_APK` set, and the full
  `go test -race -count=1 ./...` run with that APK present also exited 0.
- The isolated `tv-patcher run` on `127.0.0.1:18093` returned `ok` from
  `/api/health`, returned `{"service":"tv-patcher","version":"dev"}` from
  `/agent/ping`, and served `/agent.apk`. `cmp` confirmed the served APK was
  byte-identical to `tvagent/out/tvagent.apk` (SHA-256
  `3659e31859c9cc06bfa2fd54504d0063e59a6dc68778097eefb72e587acc0fa1`).
- The Morphe v2.9.0 jar checksum passed. `.github/morphe-check.sh` with Morphe
  patches v2.8.0 printed `list-patches: ok` and `patch: ok` on Fedora Java 25;
  the patches asset SHA-256 also verified. Java 21 is therefore optional for
  exact CI runtime parity, not a local blocker.

## Sources

[1] https://dl.google.com/android/repository/repository2-3.xml — Android SDK repository XML
[2] https://api.adoptium.net/v3/assets/latest/21/hotspot?architecture=x64&os=linux&image_type=jdk — Adoptium Temurin 21 x64 latest JDK
[3] https://api.github.com/repos/MorpheApp/morphe-cli/releases/latest — Morphe CLI latest release
[4] https://developer.android.com/tools/sdkmanager — Android sdkmanager documentation
