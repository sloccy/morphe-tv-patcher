# TV Patcher

Keeps Morphe-patched apps (Prime Video, Netflix, Disney+, and anything else the
[morphe-androidtv-patches](https://github.com/ajstrick81/morphe-androidtv-patches) support) installed
on your Google TVs. A small web page lets you add devices and tick apps; a scheduler does the rest:

1. find the newest patches release and the newest stable app version it supports;
2. get that exact Android TV bundle (your drop folder, the cache, APKMirror, APKMirror through
   FlareSolverr) and verify it;
3. patch it once with the Morphe CLI for the TV's CPU;
4. hand it to every device that needs it (the **TV app** downloads and installs it itself); successful installs stay in the TV's log and page and do not send Telegram messages. A new patches
   release that does not change a given app is noticed and that app is not re-installed at all. The TV app leaves a TV alone while something is playing on it and tries again later;
   **Run now** always installs. After a successful update the older versions' downloads and patched files are deleted.
   If the patches ever
   roll the target back to a version older than the one installed, the older build is still installed (the app is uninstalled first, so you log in again; `allow_uninstall: false` opts an app out). Only a patched app identical to the one already on the TV is left alone.
   A bundle already on disk is never downloaded again: the cache is not size-capped, and a cached file
   is used without visiting APKMirror whenever the release offers no better build for the TV.

Written in Go; the image adds the Java runtime and `apksigner`. The server never connects to a TV: no ADB, no ports to find.

## Run it

```yaml
services:
  tv-patcher:
    image: ghcr.io/sloccy/morphe-tv-patcher:latest
    network_mode: host            # the page is on :8093 and the TVs reach it by LAN IP
    restart: unless-stopped
    env_file: /srv/secrets/telegram.env   # TELEGRAM_BOT_TOKEN, TELEGRAM_CHAT_ID (optional)
    environment:
      FLARESOLVERR_URL: "http://127.0.0.1:8191"   # optional Cloudflare fallback
    volumes:
      - tv_patcher:/data
volumes:
  tv_patcher:
```

Open `http://<host>:8093`, then install the TV app on each TV (next section); the TV appears as a device. Tick apps and
press **Save**. That is all: about a minute after the last change the server builds what is needed, each TV takes it at its next check,
and from then on new versions are found (every 6 hours by default), patched and installed without you. A run
that could not get something (APKMirror turned it away, GitHub was down) is tried again after half an hour, or as soon as the pause is over that APKMirror asked for. **Run now** only skips the wait.

**No login.** Like your other LAN tools, the page is meant for the LAN/Tailscale only: anyone who can
reach it can approve TVs and trigger installs. Do not expose it publicly. (For TVs elsewhere, see
[TVs outside your network](#tvs-outside-your-network-optional).) Requests from other web
pages are refused (JSON-only, matching `Origin`, and a `Host` allow-list: set
`ALLOWED_HOST_SUFFIXES=.example.com` if you reach it by a name).

## The TV app

The server still finds releases,
downloads and patches (it has the RAM and the network for it); a small app on each TV **asks the
server** which apps it should have, downloads what differs, installs it with Android's own installer
and reports back. Nothing ever connects to the TV, so there is no port to find, nothing to keep
switched on and no pairing key that expires. (An earlier version pushed installs over wireless ADB; that was
unreliable on TVs that sleep and has been removed. ADB is only ever something you run by hand for testing.)

The app needs **Android 11 or newer**, which includes the NVIDIA Shield (see [On Android 11](#on-android-11-nvidia-shield)).

**Set up a TV (once).**

1. On the TV open its web browser and go to `tv.sloccy.com/d` (or `http://<server>:8093/d`, which needs
   nothing else running). Download and install **TV Patcher**; Android asks once to allow installs from
   the browser.
2. Open **TV Patcher** on the TV. The wizard has three short steps. *One switch*: the first button opens Android's
   Accessibility settings, where you switch **TV Patcher** on (on Android 11 it opens Settings, and the way there is shown);
   it then switches on everything else it needs by itself, in under a minute, and comes back. *The server*: found by itself, one press.
   *The name*: press **Start pairing**. If the switch goes off again by itself, press **Go on without this switch**: two others then do instead
   (see [Restricted settings](#what-was-learned-on-a-real-tv-onn-4k-pro-android-14)).
3. That is all: a TV on your network **pairs itself**. It becomes the device already at its address, else
   the one with its name, else a new one. Then tick its apps and press **Save**. Under **Pairing** on
   the page you can switch this off, and a TV then shows a 6-digit code to type under **Waiting TVs**
   (**Dismiss** forgets a request). While pairing is automatic, any device on your network can pair and is
   handed the Telegram bot token; the page has no login either, so keep the network trusted.
   For an hour after that the TV looks for its apps every minute or two, so they come while you are still ticking them.

An existing device keeps its apps: the TV app is matched to it by address or name, and
the first update of each app needs one confirmation from Android (it only updates silently what the
app installed itself; TV Patcher reinstalls each app once so that it is). There is no button for that: TV Patcher starts Android's own screen itself, and with
**Operate the TV for you** on, presses it.

**What happens after that.** Every hour (set `AGENT_INTERVAL`, or change it on the TV) the app asks the
server for its list. For each app it works out what is installed with the same identity the server
uses (`tv-patcher digest`: every file's name, checksum and size plus the signing key) and installs only
what is different, so an app you removed by hand comes back within the hour and a release that
changes nothing for an app is not installed at all. It never updates the app you are
using: with **usage access** granted (Settings on the TV, if it has that screen) only the app in front waits and
everything else updates at once; without it, updates wait while anything is playing. The page's **Run now**
and **Check now** on the TV install regardless. **Run now** on the page tells the server
to build the apps; when a TV's whole set is ready it is published to it, and the TV installs it at its next
check: about once per interval (an hour by default; Android may let a sleeping TV be up to three quarters of that late), when the TV is turned on (while the accessibility service is
on), or at once when you press **Check now** in the app. Nothing is kept open between checks, so the app uses
nothing in the background in the meantime. The page shows when each TV last checked in and what it said.

**Never over what you are watching.** The confirmation screens above are only ever started by TV Patcher on its own while
nobody is watching: the screen is off, or nothing is playing and the home screen, the screensaver, Settings or TV Patcher is in
front. If something is playing, or any other app is in front, the change is held back (quietly, with no message) and tried again
at the next check or when the TV is turned on. The one exception is something you press on the TV yourself (**Check now**, or OK
on an app). Updates Android allows silently never show anything; only the app in front is skipped.

**What Android still insists on asking.** Android always shows a screen before an uninstall and before an app's
first install. TV Patcher starts it by itself (from the background when it has **Display over other apps**, or
whenever the app is open or the TV is turned on) and, with **Operate the TV for you** on, presses it. An app
that has to be removed first (the older build is installed, or it was signed with another key: the usual case
for an app installed by Morphe Manager) is removed this way, which logs you out of it; `allow_uninstall: false` still keeps an app from ever being removed.

**Updates arrive at most once a day.** A TV takes a new set of updates at most once per `AGENT_UPDATE_COOLDOWN`
(default 24 h), so a source that releases often does not keep restarting the apps. In between, the apps wait as
"next update after ..." on the TV and the page. **Run now** and **Check now** ignore the wait, and an app that is not
installed yet never waits.

**When you get a Telegram message.** Silence means everything works. Installs, updates, restarts, TVs that are off for a few days
and problems that went away by themselves are never messages; the page shows them. You get **one** message, and no more until the
problem has cleared and come back, when:

- a TV has not checked in for `AGENT_ALERT_AFTER` (default **7 days**). Its return is silent. Time during which the server itself was off does not count;
- a TV reports the same failure (no space, a refused install, a download that keeps failing, TV Patcher crashing) at three checks or more over at least six hours;
- something has waited three days for a button press on the TV, or an update has not been installed for `AGENT_STALE_AFTER`. That wait starts again after a TV has been away for a day;
- an app cannot be downloaded in three runs in a row, its version is only on Google Play (at once), or a file has the wrong signature (at once);
- a patch does not apply (at once), the signing key is missing, the disk is almost full, or a run crashed.

A message that Telegram does not take is kept in `state/outbox.json` and tried again for up to a week, also after a restart; the page says when
messages are stuck. The TV app sends nothing by itself: it reports to the server, and sends its debug log only when you ask for it. The server gives
each TV the bot token and chat id for that when you approve it; the token is stored in the app's private storage.

**On the TV.** Status (what is installed, what was wanted, the last check), **Check now**,
Settings (check interval, install while playing, Telegram on/off/test/own bot, permissions, server,
unpair) and Logs. The page and the TV both show the setting in force; one set on the TV wins. Press OK on an
app in the list to install it again from the server's copy (to try the flow, or to put an app right).

**Operating the TV (optional, the deep access).** Android only lets an app press buttons in other screens
through an **Accessibility Service**, and there is no way to switch one on without a person: in the TV app,
Settings → All permissions and access → **Operate the TV for you** opens Android's Accessibility screen
(the first step of the wizard is the same switch; some TVs refuse it to an app installed from a browser, see *Restricted settings* below).
Once on, it:

- presses the system installer's confirmation for an install or uninstall **TV Patcher itself just started**
  (so nothing to confirm, including the first update of apps installed the old way, which Android only
  updates silently once the updating app is the one that installed them); it does this only while it is
  expecting that dialog, only if the dialog names that app, and never presses Open, Cancel or Don't install;
- walks Android's own settings screens for this app and switches its accesses on (**Switch everything on by
  itself**), finding the screens this TV really has instead of assuming the standard ones;
- knows which app is in front without usage access, and reinstalls each up-to-date app once so TV Patcher
  becomes its installer.

It is the most trusted permission Android has, so the limits are in the code: it sees which app is in front but
reads the *contents* of installer and Settings windows only, and only while it has one of those jobs. What it
sees and presses while doing them is in the debug log (`Send the debug log`), together with the settings screens
the TV offers, so a dialog it does not recognise shows up there.

### What was learned on a real TV (onn 4K Pro, Android 14)

Worth knowing before trusting any phone-oriented assumption on a Google TV:

- **Settings screens.** The standard actions for battery optimisation, data saver and default apps open a no-op stub
  (`EmptyStubActivity`) that closes at once. Install-unknown-apps, usage access, display-over-other-apps
  have real screens under `com.android.tv.settings/.device.apps.specialaccess`. Battery optimisation is **"Energy
  optimization"** under Settings → Apps → Special app access (a list of every app; OK on a row toggles *Optimizing energy
  use* ↔ *Not optimized*), and the unused-app setting is Settings → Apps → **Unused apps**. The app finds these by clicking
  through the menus (the lists only move with the D-pad), using this TV's own names.
- **Restricted settings.** Android can block an app installed from a browser from being an accessibility service: the switch silently
  turns itself off. Google's Android TV 14 does; its Android TV 13 did not when tried, and 11 and 12 do not have the block. An app cannot
  read or change that state, a phone's *Allow restricted settings* menu is not on the TV's app page, and reinstalling does not lift it. Only ADB does, once:
  `adb shell appops set com.sloccy.tvagent ACCESS_RESTRICTED_SETTINGS allow`, then press the switch again.
  **TV Patcher works without it:** press **Go on without this switch** in the wizard, which then asks for **Install apps** and **Usage access**. Android asks you once for each new
  app, when TV Patcher is open, and updates still come by themselves on Android 12 and newer.
- **A restart right after setup** can make Android forget the switches, as it writes them to disk late. TV Patcher remembers which were on
  and switches them on again. One you switch off yourself stays off; its home screen then has a button for it.
- **Idle cost.** Between checks nothing runs: no foreground service, no notification, no open connection. A check is a
  scheduled job (hourly) with an inexact alarm as backup, and one more when the TV turns on. The accessibility
  service listens only for which app comes to the front (no content changes, no view contents); it listens closely only while an
  install it started or a grant run is under way, and goes quiet ten seconds after. An installed app's identity is read once
  and remembered until its file changes.
- **If the accessibility service gets switched off,** the next check switches it back on if it can (see `WRITE_SECURE_SETTINGS` below), else shows it on the TV's Status screen,
  but only for a TV where it had been on. A force-stop also cancels the app's scheduled checks, so the app cannot say so itself; the
  server's "has not checked in" message (`AGENT_ALERT_AFTER`) covers that.
- **Updates keep the accessibility service on;** force-stopping the app turns it off.
- **Installer of record.** Apps installed over ADB have none, so Android asks before updating them. Reinstalling each once from
  TV Patcher ("adopt", done by the puppeteer) makes TV Patcher their installer; after that updates are silent (no screen at all, so they also work with the TV off).
  Android needs all of: TV Patcher is the app's installer, the app targets a recent enough API, and TV Patcher declares
  `UPDATE_PACKAGES_WITHOUT_USER_ACTION` (app 24 and later; earlier versions did not, so Android asked every time).
  Android's own limit between two silent updates of one app is 30 seconds. The debug log says, for every update, whether
  Android is expected to take it silently and why not.
- **An optional one-time ADB setup per TV** (nothing in normal operation needs it, and the server never runs ADB: run these from your own
  machine, with Wireless debugging on; `adb connect <tv-ip>:<port>` and accept the prompt on the TV, ticking "Always allow"). Each line is
  independent and survives reboots and in-place updates of the app:

  ```
  adb install -r -i com.sloccy.tvagent tvagent.apk      # TV Patcher becomes its own installer, so its updates can be silent
                                                         # (the file is served at http://<server>:8093/agent.apk)
  adb shell appops set com.sloccy.tvagent ACCESS_RESTRICTED_SETTINGS allow     # lets the accessibility switch stay on (Android 13+)
  adb shell dumpsys deviceidle whitelist +com.sloccy.tvagent                   # battery allowlist: checks still run in standby
  adb shell pm grant com.sloccy.tvagent android.permission.WRITE_SECURE_SETTINGS   # see below
  ```

  **What `WRITE_SECURE_SETTINGS` buys.** It is the one permission a person cannot grant on any screen, only over ADB. With it, if the
  accessibility service ("Operate the TV for you") is ever switched off (force-stop, an Android update, a stray click), the next check
  switches it back on by itself instead of waiting for you. The app uses it for that one setting
  (adding itself to the enabled accessibility services, keeping the others) and nothing else. It does not make installs silent and
  it is not root. Without the grant the page says it is off, and you switch it on by hand. The grant is kept across reboots
  and updates; it is lost if the app is uninstalled or its data is cleared (run the line again). Needs app version 19 or later,
  since the app has to declare the permission before Android lets ADB grant it. Check it with
  `adb shell dumpsys package com.sloccy.tvagent | grep WRITE_SECURE` (`granted=true`); take it back with `pm revoke` on the same line.
- **Troubleshooting.** `adb logcat -s TVPatcher` shows what the accessibility service sees and presses. Running
  `uiautomator dump` briefly unbinds every accessibility service, which looks like a crash loop in that log but is not.

### Waking a device to finish installs

A confirmation can only be pressed while the screen is on, so on a device that sleeps (a Shield on Android 11 asks
before every update) installs wait for someone to turn it on. **Wake for installs**, per device on the page, lets the
app do that itself: when Android asks, it wakes the device, goes to the home screen and pauses media so nothing plays,
presses the button, and puts the device back to sleep. It is off until switched on, and each device has its own
no-wake hours (22:00 to 08:00 to start with, on the device's clock). Waking can turn the TV on over HDMI-CEC. After a
wake in which nothing could be installed it waits six hours before trying again. TV Patcher's own update never wakes
a device. To see what it does on a particular TV, use **Test waking** in the app's Settings.

### On Android 11 (NVIDIA Shield)

Shields run Android 11 (SHIELD Experience 9.x is NVIDIA's own version number). Updates with no screen are new in Android 12,
so on an 11 TV **every install and update shows Android's confirmation**. Switch on **Operate the TV for you** and
**Display over other apps** (the wizard's one switch does both) and TV Patcher presses it, while the TV is on and nobody is watching;
on a TV that sleeps, the update waits until it is turned on. The one-time
"adopt" reinstall is skipped there, since it buys nothing.

This is decided by the Android version alone. A TV on 12 or newer takes the silent path.

For development: anything newer than API 30 goes in `tvagent/.../Newer.java`, behind a version check at the call site.
`tvagent/check-min-sdk.sh` (run by CI) fails otherwise.

**Trust.** The app downloads over plain HTTP on your LAN, so a fixed address on a trusted network is
the assumption (the same one as the page). Each TV has its own token; the page can unpair it. A
download is only accepted if its SHA-256 matches the list, its package is the expected one, and
Android itself refuses an update signed with a different key than the installed app. To go through
TLS, put the server behind a reverse proxy and use its `https://` address in the app.

## TVs outside your network (optional)

A TV somewhere else (family, say) can use this server if you put a reverse proxy or tunnel in front of it. TV Patcher
does not set that up and does not need it: it only offers a second port that is safe to point one at. Off by default.

1. Set `PUBLIC_PORT=8094` and restart. It listens on `127.0.0.1`; if your proxy or tunnel runs somewhere that cannot
   reach that, set `PUBLIC_BIND` to an address it can.
2. Point your proxy or tunnel at that port, with HTTPS in front. **Never at 8093**: that is the page, and it has no login.
3. On the TV, download the app from `https://tv.example.com/agent.apk`, install it, and when it asks for the server type
   `https://tv.example.com` (with the `https://`).
4. The TV shows a 6-digit code. Get it from whoever is at the TV and type it on your page, under **Internet pairing
   requests**. Then pick its apps and press **Save** as usual.

With a Cloudflare Tunnel, for example, the ingress rules are:

```yaml
ingress:
  - hostname: tv.example.com
    path: ^/agent(/|\.apk$)
    service: http://127.0.0.1:8094
  - service: http_status:404
```

The app cannot solve a browser challenge, so leave that hostname out of Bot Fight Mode, challenge rules and Access logins.

What the public port does and does not do:

- It serves the app's own endpoints (`/agent/...`) and `/agent.apk`. There is no page, no `/api` and no `/d`; anything else is a 404.
- Everything except the APK, the ping and asking to pair needs the token of a TV you approved. **Unpair** on the page revokes it.
- A TV that asks to pair there is never paired by itself, whatever **Pair TVs by themselves** says, and is never matched
  to an existing device by address or name.
- Its pairing requests are listed separately and collapsed, at most 5 waiting and 20 an hour, and do not use up the places
  for TVs on your network. **Dismiss all** clears them.
- An approved TV is given the Telegram bot token and chat id like any other, so only approve people you would give those
  to (or leave Telegram unset, or use a bot and chat made for this).

## Apps that were installed another way

Apps first installed by Morphe Manager are signed with Manager's key, so Android refuses to update
them; the TV app removes the app and installs the patched one (you log in again). The same goes for a
downgrade, which Android refuses without an uninstall. Set `allow_uninstall` to `false` for an app in
`settings.json` to opt out. Stock Netflix is never uninstalled; the patched copy installs beside it as a clone. Keep the stock one: in our tests the clone did not open without it.

## Several TVs and app sets

Each TV pairs once through its app, which also reports its CPU (the card shows "TV app ✓" and, for example,
"32-bit · armeabi-v7a, armeabi"). Every TV is checked and updated on its own.

To give the same apps to several TVs, create an **app set** (a name plus apps, each with its patch
repository) and tick the TVs that use it, either in the set's editor (**TVs** tab) or on a TV's card. Edit the
set once and every TV using it follows on its next run. A set can also have **its own patches** for any of
its apps (the **Patches** tab); apps it has no choice for get the app's default patches. When two of a TV's
sets contain the same app, the first one wins, and the TV's card says which. A TV can use several sets and also have its own
extra apps (those win if they clash); apps that come from a set show locked with "from <set>". "Make a
set from these apps" turns a TV you have already configured into a set.

**Saves are refused when a TV cannot run an app.** Before a set or a TV's apps are saved, each affected
TV is checked against the CPU builds the app offers at its newest supported version, which are read from
APKMirror's release page (no download) and remembered. If the page says, for example, that Netflix only
has 32-bit builds and a TV runs arm64 only, the save is rejected with that reason and nothing changes.
When something cannot be checked (a TV that has never been reached, or APKMirror not answering) the save
goes through, the page says what was not checked, and a mismatch then appears as the usual "no build for
this CPU" message on that TV. Dropping an app from a set never uninstalls it.

## Which patches an app gets

Under **Default patches**, **Edit** an app to switch optional patches on or default ones off, for every TV
except those that get the app from a set with its own patches. Only your differences from the patch
repository's defaults are saved, so as the repository changes:

- a new patch that is on by default is switched on by itself; a new optional one stays off (the editor marks both **new**);
- a patch made for other versions than the one being built is not used; the editor lists those apart, folded in;
- a patch that disappears is hidden and no longer passed to Morphe;
- a patch the repository turns into a default, or demotes to optional, follows it unless your saved choice says otherwise, and is marked in the editor;
- an app whose patches you never touched follows the repository exactly;
- if an optional patch you switched on fails to apply, the app is built without it and you get one message; it is tried again with the next release.

Changing patches (the default ones or a set's) rebuilds the app on the next run.

## More patch repositories

No repository is built in as a requirement. On the very first run the **Patch sources** list is seeded
from `PATCHES_REPO` (default `ajstrick81/morphe-androidtv-patches`, the Android TV patches; a comma
separated list is fine). After that the list lives in `settings.json`, every source can be removed
or added from the page, and a removed one stays removed across restarts. The page adds any GitHub
repository that publishes Morphe bundles (`.mpp` release assets), for example `MorpheApp/morphe-patches`
(YouTube, YouTube Music, Reddit). Its apps then appear on every device card.

**If a repository disappears** (renamed, deleted, down), nothing breaks: each source's last good bundle
is kept in `/data/patches/<source>/` and used while the repository is unreachable. The page shows a
warning on that source, you get one Telegram message after the failure repeats, and you can remove it.
Apps already on the TVs keep working; only updates from that repository stop. Because `/data` is the
small state volume that is backed up, `settings.json` (your repositories, devices and apps), the signing
keystore and those last good bundles all come back from a restore. If two repositories
support the same app, a dropdown on that app picks which repository's patches a device uses (one per
app per device; bundles are never combined). Apps from a repository that is marked "allow phone apps"
skip the Android TV check (they may install but not show in the TV launcher); everything else keeps it.

**Trust model.** Patches are code that runs in the Morphe JVM on this server, which holds the signing
key, and the patched apps are then installed on your TVs. The page has no
login, so anyone who can reach it can add a repository; adding one requires ticking a trust
confirmation, and every addition and removal is logged. To limit who can be added, set
`PATCH_SOURCES_ALLOWED_OWNERS=ajstrick81,MorpheApp` (comma separated GitHub owners); empty allows any.
Bundles are only taken from GitHub release assets, at most 100 MB.

## CPU architectures

Each device reports its CPU list (for example `arm64-v8a,armeabi-v7a,armeabi` for a 64-bit TV box,
`armeabi-v7a,armeabi` for a 32-bit one) and the page shows it on the card. Builds are chosen to match:
a native 64-bit build is preferred for a 64-bit-capable device, a 32-bit build is used when that is all
there is, and a device only gets a build it can run. Devices with the same list share one download and
one patched file; a different list gets its own. If an app has no build for a device's CPU (for example
Netflix on an arm64-only box, since the patches only exist for 32-bit builds) the page says so once.

## Where APKs come from

In order, the first file that passes every check wins:

1. your drop folder `/data/work/input/<package>/` (any `.apkm`, `.xapk`, `.apk`);
2. the cache;
3. APKMirror, directly. Every APKMirror request (from runs and from background CPU checks) goes through one shared gate: one request at a time, a few seconds apart, and a shared pause (5 minutes, doubling up to an hour) as soon as the site says "slow down";
4. APKMirror through a FlareSolverr sidecar (`FLARESOLVERR_URL`);

APKMirror's page only narrows the choice; the downloaded file's manifest decides. When the patches name
a build (`13.2.2 build 27250`), a variant showing another version code is never downloaded. A file that
turns out to be a different version or CPU is remembered so it is not downloaded again, and the next
variant is tried (at most 3 downloads per app per run). When nothing fits, the message lists what the
release offered and the page is kept in `/data/work/debug/<package>.html`.

**When a download fails.** Some versions are not on APKMirror at all, only a link to Google Play (BBC iPlayer 1.0.1, for example): the page says so at once. Google Play gives no file either, so it has to be copied from a device that has that version and added by hand. APKMirror puts a browser check on some apps' pages, and a few apps are not
there at all; neither can be solved from the server. Under **Last run** on the web page, a failed app
has a link to the APKMirror page: download it in your own browser and add the file with the picker
beside the link. It is checked on arrival (package, version, TV build, signature), put in the drop
folder, and a run starts. Anyone who can reach the web page can do this, as with adding a patch source.

Which CPU builds an app offers is learned in the background, one app at a time, only for apps you selected. Saving waits a few seconds for it; anything still unknown is saved anyway and shows up as a warning on the TV if it turns out the TV cannot run it. The page says "Checking which CPUs…" while this runs.

The APKMirror page for an app is found automatically (search by package name, an Android TV page
first) and cached; `settings.json` can override a wrong guess. Nothing is downgraded: if the newest
supported version cannot be found you are told, with the exact file to drop in.

**A patches release that changes nothing is not re-installed.** A new bundle usually only changes the
patches of one or two apps, but its release tag changes for all of them, and nothing in the bundle says
which app a change belongs to. So every selected app is still patched once per release, and the result
is then compared with what the TV already has. Not by hashing the file: the patcher rebuilds the archive
and signs it again every run, so two identical builds are never byte-identical. What is hashed is what
the APK *installs* — every entry's name, checksum and size, plus the signing certificate. If that matches,
the TV is left alone: no notice on the screen, no restart of the app, no Telegram message.
The record is updated with the new release, so the next scheduled run does not even download. A different
signing key (a regenerated keystore) counts as a different build and is installed. Because the comparison
goes by the record, an app taken off a TV by hand is noticed on the next **Run now** (or when the TV app next reports what it has), not immediately. `tv-patcher digest FILE [FILE...]` prints that identity for any APK, which
is how you can check for yourself that patching the same input twice really does produce the same app.
Some bundles keep every app's extra code in one shared extension, so a change made for one app changes the
build of every app that uses that extension. Those apps are reinstalled at the same version, and the run's
message says so.

**The same inputs are not patched twice.** What a build depends on — the app file, the patch bundle, the
CPU list, the keystore and the per-app `enable`/`disable`/`options_file` — is remembered
together with the file it produced. A later run with the same inputs (a dry run, a TV that was unreachable
last cycle, a newly added TV) reuses that file instead of spending minutes patching again; `--force`
always rebuilds. Changing an override now rebuilds, where before it changed nothing.

**Nothing is stripped:** patched apps keep every native-library architecture (no `--striplibs`), because
dropping one can leave an app that will not install or starts and closes. The files are larger.

**Every file is verified:** right package and version, an Android TV launcher (rejects phone builds),
`armeabi-v7a`, and the publisher's signing certificate: learned from the first APKMirror download,
or pinned with `signer_sha256`; `apksigner` checks it cryptographically. **Every APK inside a bundle**
is checked, not just `base.apk`: Morphe merges the splits into the patched app, so each one must carry
the base's certificate and pass `apksigner`, or the bundle is refused. A bundle that names the same
entry twice is refused outright (Go would read the first copy and the Java patcher the last, so the
file verified need not be the file patched). Without `apksigner` on `PATH` nothing can be checked
cryptographically and files are refused; `ALLOW_UNVERIFIED_SIGNATURES=true` accepts them anyway
(certificates are still compared), for runs outside the image.

Temporary download failures alert on Telegram only after 3 cycles in a row (then once, until it has worked again); a
wrong signature or a phone build alerts at once, even if the download problem was reported already, and so does a version
that APKMirror only links to on Google Play, since waiting does not help. A patch that does not
apply alerts once, until that build has worked again; a patcher that crashed or ran out of memory gets 3 cycles first;
and an app its patch repository stops supporting is reported once after 3 cycles.

## Configuration (environment)

| Variable | Default | |
|---|---|---|
| `DATA_DIR` | `/data` | settings, state, keystore, cache |
| `INTERVAL` | `6h` | time between scheduled runs |
| `WEB_PORT` / `WEB_BIND` | `8093` / `0.0.0.0` | |
| `ALLOWED_HOST_SUFFIXES` | | extra `Host` names the page answers to (whole labels: `example.com` and `.example.com` both match `tv.example.com`, never `evil-example.com`) |
| `FLARESOLVERR_URL` | | e.g. `http://127.0.0.1:8191` |
| `APKMIRROR_MIN_INTERVAL` | `4s` | minimum gap between APKMirror requests |
| `APKMIRROR_COOLDOWN` | `5m` | first pause after APKMirror pushes back (doubles, up to 1h) |
| `AGENT_INTERVAL` | `1h` | how often the TV app asks the server for work (min 15m; the TV can override it) |
| `AGENT_UPDATE_COOLDOWN` | `24h` | a TV takes a new set of app updates at most this often, so a source that releases daily does not keep restarting its apps (`0` = none; Run now and Check now ignore it) |
| `AGENT_ALERT_AFTER` | `168h` | one message after this long without a check-in; reconnecting clears it silently (`0` = never) |
| `AGENT_STALE_AFTER` | `168h` | a TV that has been told to take an update and has not installed it for this long gets one message (`0` = never) |
| `TVAGENT_APK` | `/opt/tvagent/tvagent.apk` | the TV app the image carries, served at `/agent.apk` |
| `PATCHES_REPO` / `PATCHES_PRERELEASE` | `ajstrick81/morphe-androidtv-patches` / `false` | seeds the patch sources on the first run only |
| `PATCH_SOURCES_ALLOWED_OWNERS` | | limit repositories added from the page to these GitHub owners |
| `FETCH_FAILURES_BEFORE_ALERT` | `3` | |
| `ALLOW_UNVERIFIED_SIGNATURES` | `false` | accept app files when `apksigner` is not installed |
| `TELEGRAM_BOT_TOKEN` / `TELEGRAM_CHAT_ID` | | notifications |
| `GITHUB_TOKEN` | | optional, avoids API rate limits |

`/data/state/settings.json` holds your patch sources, devices and apps (edited by the page) plus optional per-app
`overrides`: `apkmirror` (publisher/app path), `sources`, `signer_sha256`, `enable`/`disable` (Morphe
patch names), `options_file`, `allow_uninstall`. `enable`/`disable` are set from the **Default patches** section of
the page, which lists every patch an app has and which are on by default (a patch that is off by default, such as
Disney+'s *Suppress Household Prompt*, only goes into the app once you turn it on there). The rest is edited by hand.

**Back up the signing keystore** (`/data/keystore/morphe.keystore`, in the data volume). Lose it and
every app has to be uninstalled before it can update.

## Commands

```
tv-patcher run                  web page + scheduler (default)
tv-patcher once [--device ID] [--app PKG,PKG] [--force] [--dry-run] [--no-device [--source ID] [--abi LIST]]
tv-patcher fetch --package PKG [--version V] [--source ID] [--abi LIST]   download and verify one app
tv-patcher resolve [--package PKG] [--source ID] find apps on APKMirror, no download
tv-patcher digest FILE [FILE...]  what an APK installs; with two files, whether they are the same app
tv-patcher healthcheck | version
```

Force a run in a container: `docker compose exec tv-patcher tv-patcher once --force`
(or press **Run now** with "reinstall everything" ticked). While the server is running, `once`
asks it for the run and prints the results; `--dry-run`, `--no-device` and the debugging commands work beside it without changing its state or the files the TVs download.
Two servers cannot use the same data folder: the second waits 30 seconds for the first to stop, then gives up.

### If something happens to the data folder

- Each file in `state/` has a `.bak`, the version before its last change. A file that is damaged or missing is replaced by it at start-up (the
  damaged one is kept as `.damaged`). With no usable copy the server refuses to start instead of forgetting your TVs.
- If `keystore/morphe.keystore` disappears, updates pause and you get a message: with a new key every app would have to be uninstalled, logins
  included. Restore the file. If it is lost for good, delete `state/signing-key.sha256` and press Run now to start over with a new key.
- Everything under `work/` can be deleted: files the TVs still need are built again at the next run.

## Development

```
make check     # lint and unit tests, as CI does (real saved APKMirror pages and real app manifests)
make agent     # the TV app, signed with a local key that is made on first use, and its checks
make e2e       # the real thing: APKMirror, signature check, Morphe, and a pretend TV that takes the app
```

Needed: Go, `golangci-lint`, and a JDK of 22 or newer (with an older one the tests that run the TV app's own Java classes skip). `make agent` and
`make e2e` also need the Android SDK (in `.local/android-sdk` or `ANDROID_HOME`), and `make e2e` the
[Morphe CLI](https://github.com/MorpheApp/morphe-cli/releases) as `.local/morphe/morphe.jar`; `make tools` fetches both (with `curl` and `jq`).
`.local` is ignored by git and Docker. Any change to the TV app needs a higher number in `tvagent/version`.
`GITHUB_API_URL`, `TELEGRAM_API_URL` and `APKMIRROR_BASE_URL` point the whole program at stand-ins for tests.

CI (`build.yml`) lints, tests, builds amd64+arm64 natively, publishes to GHCR and smoke-tests the
image. `security.yml` calls `sloccy/shared-ci` (nightly govulncheck fixes, weekly rebuild that picks
up new Morphe releases); it needs the repo secret `WORKFLOW_TOKEN`. `live-checks.yml` is
a manual workflow that proves FlareSolverr and app discovery work from a runner.
