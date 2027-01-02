package com.sloccy.tvagent;

import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.content.pm.Signature;
import android.content.pm.SigningInfo;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.File;
import java.text.SimpleDateFormat;
import java.util.ArrayList;
import java.util.Date;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;
import java.util.Set;
import java.util.concurrent.atomic.AtomicBoolean;

/**
 * One check: ask the server what this TV should have, install what differs, and report back.
 *
 * Everything a person would need to diagnose a failure is written to {@link AgentLog}. This app sends
 * no messages by itself: it reports to the server, which decides what is worth one. A debug log is
 * sent only when someone asks for it.
 */
final class Checker {
    static final String SELF = "com.sloccy.tvagent";
    private static final AtomicBoolean RUNNING = new AtomicBoolean();
    private static volatile String step = "";

    static boolean running() { return RUNNING.get(); }
    static String step() { return step; }

    private final Context ctx;
    private final Prefs prefs;
    private final AgentLog log;
    private final Telegram tg;
    private final PackageManager pm;
    private final boolean runNow;
    private String only;         // when set, a check of this one package, installed even if it is already current
    private boolean forceOnly;
    private boolean wakeOk = true; // until the apps are done: nothing later in a check may wake the device
    private final Set<String> offered = new HashSet<>(); // checksums of every file the server offers now
    private String setId = ""; // which set of apps the server offers now: changes when any app's build does
    private final Installer.Launcher launcher;
    /** Starts the system's confirmation screen from the background and waits only briefly for it to be answered. */
    private final Installer.Launcher background = new Installer.Launcher() {
        @Override
        public void launch(Intent confirm) {
            if (DeviceFacts.screenOn(ctx) && !Waker.active) {
                show(confirm);
                return;
            }
            // this arrives on the main thread, and waking takes a few seconds
            new Thread(() -> {
                if (Waker.allowed(ctx) && Waker.wake(ctx, log)) show(confirm);
            }, "wake").start();
        }

        private void show(Intent confirm) {
            try {
                ctx.startActivity(confirm);
            } catch (Exception e) {
                log.line("could not start the confirmation from the background: " + e);
            }
        }

        @Override
        public boolean allowed() {
            return !DeviceFacts.viewing(ctx); // never a dialog over what someone is watching
        }

        @Override
        public long patienceMs() {
            return 90_000L;
        }
    };
    private final List<Problem> problems = new ArrayList<>();
    private final List<String> installed = new ArrayList<>();
    private final JSONArray items = new JSONArray();
    private final JSONArray pending = new JSONArray();

    private static final class Problem {
        final String key;      // one alert per key
        final String summary;  // the one-line caption
        final boolean withLog;

        Problem(String key, String summary, boolean withLog) {
            this.key = key;
            this.summary = summary;
            this.withLog = withLog;
        }
    }

    private Checker(Context c, boolean runNow, Installer.Launcher launcher) {
        ctx = c.getApplicationContext();
        prefs = new Prefs(ctx);
        log = new AgentLog(ctx);
        hideSecrets();
        tg = new Telegram(prefs, log);
        pm = ctx.getPackageManager();
        this.runNow = runNow;
        this.launcher = launcher;
    }

    private void hideSecrets() {
        log.hide(prefs.token());
        log.hide(prefs.telegramToken());
        log.hide(prefs.get("enroll_secret"));
    }

    /**
     * Runs one check and returns whether it went through. At most one runs at a time; a second
     * request while one is running returns at once.
     *
     * @param runNow ignore "something is playing": the person asked for it
     * @param launcher where to show the system's confirmation screens; null in the background
     */
    static boolean run(Context c, String why, boolean runNow, Installer.Launcher launcher) {
        return run(c, why, runNow, launcher, null, false);
    }

    /**
     * A check of one app only, installed again whatever it already has: for trying the install flow, and for
     * putting right an app that misbehaves. Everything else about the check is as usual.
     */
    static boolean reinstall(Context c, String pkg, Installer.Launcher launcher) {
        return run(c, "reinstall " + pkg + " (chosen on the TV)", true, launcher, pkg, true);
    }

    private static boolean run(Context c, String why, boolean runNow, Installer.Launcher launcher, String only, boolean force) {
        if (!RUNNING.compareAndSet(false, true)) return false;
        Checker k = new Checker(c, runNow, launcher);
        k.only = only;
        k.forceOnly = force;
        Puppet.sink = k.log; // what the accessibility service sees and presses lands in this check's log
        try {
            new Prefs(c).remove("put_off");
            boolean ok = k.check(why);
            if (launcher != null) Scheduler.putOff(c, new Prefs(c)); // a scheduled check does this itself, at its very end
            return ok;
        } finally {
            Waker.finish(k.ctx, k.log, k.installed.size()); // only does something if the check died while the device was awake
            Puppet.sink = null;
            step = "";
            RUNNING.set(false);
        }
    }

    // ------------------------------------------------------------------------------------------

    private boolean check(String why) {
        log.begin(why, DeviceFacts.header(ctx, prefs));
        long now = System.currentTimeMillis();
        prefs.putLong("last_check_at", now);
        if (!why.startsWith("manual") && !why.startsWith("confirm")) noteLateness(now);
        try {
            if (!prefs.paired()) {
                log.line("not paired with a server: nothing to do");
                return false;
            }
            String crash = App.takeCrash(ctx);
            if (crash != null) {
                log.line("THE APP CRASHED BEFORE THIS CHECK:\n" + crash);
                problems.add(new Problem("crash", "TV Patcher crashed earlier: " + Http.clip(crash.replace('\n', ' '), 300), true));
            }
            // Once the accessibility service has been on, finding it off is a problem: installs that need a button
            // pressed would wait for someone. A TV where it was never switched on says nothing.
            if (Accesses.puppetEnabled(ctx)) prefs.putInt("puppet_was_on", 1);
            else if (prefs.getInt("puppet_was_on", 0) == 1 && Accesses.reenablePuppet(ctx)) {
                log.line("the accessibility service had been switched off: switched it back on (WRITE_SECURE_SETTINGS is granted)");
            } else if (prefs.getInt("puppet_was_on", 0) == 1) {
                problems.add(new Problem("puppet", "The accessibility service (\"Operate the TV for you\") is switched off, so installs that need a button pressed will wait until it is switched on again in Settings → Accessibility, or from TV Patcher's Settings.", false));
            }
            repairAccess();
            flushOutbox();
            step("Asking the server");
            JSONObject m;
            try {
                Http.Reply r = Http.getJson(log, prefs.server() + "/agent/manifest", prefs.token());
                if (r.code == 401) {
                    return failed("server", "The server no longer accepts this TV: pair it again from Settings.");
                }
                if (!r.ok()) return failed("server", "The server answered " + r.code + ": " + Http.clip(r.body, 200));
                m = new JSONObject(r.body);
            } catch (Exception e) {
                log.error("cannot reach the server", e);
                int n = prefs.getInt("server_fails", 0) + 1;
                prefs.putInt("server_fails", n);
                prefs.put("last_result", "Cannot reach the server: " + e.getMessage());
                // one missed check is not worth a message: a TV that just woke up has no network for a moment
                if (n >= 3) problems.add(new Problem("server", "Cannot reach the server " + prefs.server() + " (" + n + " checks in a row): " + e, true));
                finish(false);
                return false;
            }
            prefs.putInt("server_fails", 0);
            m = awaitPreparing(m);
            takeSettings(m);
            long runSeq = m.optLong("run_seq", 0);
            boolean forced = runSeq > prefs.getLong("last_run_seq", 0);
            if (forced) log.line("Run now was pressed on the server (" + runSeq + "): installing without waiting for the TV to be idle");
            boolean skipPlaying = runNow || forced;

            JSONArray pk = m.optJSONArray("packages");
            setId = setIdOf(pk);
            noteOffered(pk, m.optJSONObject("agent"));
            if (only != null) keepOthers(); // one app is being redone: the rest of the list stays as it was
            for (int i = 0; pk != null && i < pk.length(); i++) {
                JSONObject e = pk.getJSONObject(i);
                if (only != null && !only.equals(e.optString("package"))) continue;
                try {
                    process(e, skipPlaying);
                } catch (Download.Later ex) {
                    String pkg = e.optString("package");
                    log.line("    " + ex.getMessage() + ": asking again in " + ex.seconds + " s");
                    item(pkg, e.optString("name", pkg), "deferred", ex.getMessage() + "; it comes by itself");
                    // scheduled once this check is over: it may be running as that very job, which scheduling it again would stop
                    int soonest = prefs.getInt("put_off", 0);
                    prefs.putInt("put_off", (int) (soonest == 0 ? ex.seconds : Math.min(soonest, ex.seconds)));
                    if (forceOnly && pkg.equals(only)) prefs.putInt("again_" + pkg, 1); // the person's wish outlives this check
                } catch (Exception ex) {
                    String pkg = e.optString("package");
                    log.error("checking " + pkg, ex);
                    item(pkg, e.optString("name", pkg), "failed", plain(ex));
                    problems.add(new Problem("app:" + pkg, e.optString("name", pkg) + ": " + plain(ex), true));
                }
            }
            oldHelper();
            wakeOk = false;
            Waker.finish(ctx, log, installed.size());
            if (only == null) prefs.putLong("last_run_seq", runSeq); // redoing one app does not answer Run now for the others
            prefs.put("items_json", items.toString());
            prefs.put("pending_json", pending.toString());

            boolean sentLog = false;
            if (m.optBoolean("send_log")) sentLog = sendRequestedLog();
            report(sentLog, problems.isEmpty() ? "ok" : problems.get(0).summary);
            selfUpdate(m.optJSONObject("agent"));
            finish(problems.isEmpty());
            return problems.isEmpty();
        } catch (Throwable t) {
            log.error("the check crashed", t);
            problems.add(new Problem("crash", "The check crashed: " + t, true));
            finish(false);
            return false;
        }
    }

    /** Switches back on what a restart made Android forget, before anything needs it. */
    private void repairAccess() throws InterruptedException {
        List<String> lost = Accesses.lost(ctx, prefs);
        if (lost.isEmpty()) {
            Accesses.remember(ctx, prefs);
            return;
        }
        log.line("off since the restart: " + lost);
        if (!Puppet.connected || !DeviceFacts.screenOn(ctx) || (launcher == null && DeviceFacts.viewing(ctx))) return; // the next check looks again
        step("Switching on what Android forgot in the restart");
        // right after a restart the TV's own home screen still has to come up, and it would cover the settings
        long early = 30_000L - android.os.SystemClock.elapsedRealtime();
        if (early > 0) Thread.sleep(early);
        if (!PuppetService.grant(ctx, lost, launcher != null)) return;
        long until = System.currentTimeMillis() + 3 * 60_000L;
        while (PuppetService.granting() && System.currentTimeMillis() < until) Thread.sleep(500);
        log.line("access now: still off " + Accesses.missing(ctx));
    }

    /**
     * A scheduled check should come about once per interval. When the system defers them (an app
     * nobody opens is filed under "rare"), the gap shows here, in the log and on the page.
     */
    private void noteLateness(long now) {
        long last = prefs.getLong("last_scheduled_at", 0);
        prefs.putLong("last_scheduled_at", now);
        if (last == 0) {
            prefs.putInt("late_minutes", 0);
            return;
        }
        long gap = (now - last) / 60000;
        long late = Math.max(0, gap - prefs.intervalMinutes());
        // a few minutes of slack is normal for an inexact schedule
        prefs.putInt("late_minutes", late > 10 ? (int) Math.min(late, 100000) : 0);
        log.line("minutes since the last scheduled check: " + gap + " (interval " + prefs.intervalMinutes() + ")"
                + (late > 10 ? "  LATE by " + late : ""));
    }

    private static final long WAIT_MS = 30 * 60_000L;

    /**
     * While the server is still building this TV's apps the manifest keeps the last complete set, so
     * nothing is half installed. A person who pressed Check now wants the new set, so wait for the
     * server to publish it (up to half an hour); a background check just uses what is there.
     */
    private JSONObject awaitPreparing(JSONObject m) {
        JSONObject p = m.optJSONObject("preparing");
        prefs.putInt("preparing", p == null ? 0 : 1);
        if (p == null) return m;
        if (!runNow) {
            log.line("the server is still preparing this TV's apps (" + p.optInt("done") + " of " + p.optInt("total")
                    + " done): using the last complete set");
            return m;
        }
        long until = System.currentTimeMillis() + WAIT_MS;
        long nextLog = 0;
        int fails = 0;
        while (p != null && System.currentTimeMillis() < until) {
            String what = p.optString("step");
            step = "Waiting for the server: " + p.optInt("done") + " of " + p.optInt("total") + " apps ready"
                    + (what.isEmpty() ? "" : " (" + what + ")");
            if (System.currentTimeMillis() >= nextLog) {
                log.line("waiting for the server to finish preparing this TV's apps: " + step);
                nextLog = System.currentTimeMillis() + 60_000L;
            }
            try {
                Thread.sleep(10_000L);
                Http.Reply r = Http.getJsonQuiet(log, prefs.server() + "/agent/manifest", prefs.token());
                if (!r.ok()) throw new Exception("HTTP " + r.code);
                m = new JSONObject(r.body);
                p = m.optJSONObject("preparing");
                fails = 0;
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
                break;
            } catch (Exception e) {
                if (++fails >= 3) {
                    log.line("could not ask the server again (" + e + "): going on with the last answer");
                    break;
                }
            }
        }
        log.line(p == null ? "the server has published this TV's apps" : "gave up waiting for the server after 30 minutes: using what it has now");
        return m;
    }

    /** Remembers which files are worth keeping, and removes what is left of any other. */
    private void noteOffered(JSONArray pk, JSONObject agent) {
        for (int i = 0; pk != null && i < pk.length(); i++) {
            JSONObject e = pk.optJSONObject(i);
            if (e != null) offered.add(e.optString("sha256").toLowerCase(Locale.ROOT));
        }
        if (agent != null) offered.add(agent.optString("sha256").toLowerCase(Locale.ROOT));
        dropFiles(Download.leftovers(ctx.getCacheDir(), offered));
    }

    private static void dropFiles(List<File> files) {
        for (File f : files) //noinspection ResultOfMethodCallIgnored
            f.delete();
    }

    private static String setIdOf(JSONArray pk) {
        List<String> l = new ArrayList<>();
        for (int i = 0; pk != null && i < pk.length(); i++) {
            JSONObject e = pk.optJSONObject(i);
            if (e != null) l.add(e.optString("package") + ":" + e.optString("content_id"));
        }
        java.util.Collections.sort(l);
        return Integer.toHexString(String.join("|", l).hashCode());
    }

    /**
     * Updates come in sets (what the server offers at one moment). A new set is taken at most once per cooldown, so a source
     * that releases often does not keep restarting the apps, and Android's own background updates are left alone in between.
     * Returns why this update must wait, or null to go on. A person's request, a missing app and the one-time adoption never wait.
     */
    private String coolingDown(boolean bypass) {
        long now = System.currentTimeMillis();
        if (setId.isEmpty() || setId.equals(prefs.get("applying_set"))) return null; // the set already under way
        long wait = prefs.cooldownMinutes() * 60_000L - Clock.elapsed(prefs.getLong("applying_set_at", 0), now);
        if (!bypass && wait > 0) {
            return "next update after " + new SimpleDateFormat("EEE HH:mm", Locale.US).format(new Date(now + wait));
        }
        prefs.put("applying_set", setId);
        prefs.putLong("applying_set_at", now);
        return null;
    }

    /** Whether Android should let this update through without a screen, and if not, why: so a dialog that appears explains itself in the log. */
    private void logSilent(String ip, PackageInfo arc) {
        try {
            String by = pm.getInstallSourceInfo(ip).getInstallingPackageName();
            int sdk = android.os.Build.VERSION.SDK_INT;
            if (!PuppetRules.silentUpdates(sdk)) {
                log.line("    silent update expected: false (this TV is on Android " + android.os.Build.VERSION.RELEASE + ", which asks before every update)");
                return;
            }
            int need = sdk >= 36 ? 34 : sdk >= 35 ? 33 : sdk >= 34 ? 31 : sdk >= 33 ? 30 : 29;
            int target = arc.applicationInfo == null ? 0 : arc.applicationInfo.targetSdkVersion;
            boolean self = ctx.getPackageName().equals(by);
            log.line("    silent update expected: " + (self && target >= need) + " (installed by " + by + ", app targets " + target
                    + ", this Android needs " + need + " or more)");
        } catch (Exception e) {
            log.line("    could not work out whether the update is silent: " + e);
        }
    }

    /** Starts this check's lists from what the last full check found for every app but the one being redone. */
    private void keepOthers() {
        try {
            JSONArray old = new JSONArray(prefs.get("items_json").isEmpty() ? "[]" : prefs.get("items_json"));
            for (int i = 0; i < old.length(); i++) {
                if (!only.equals(old.getJSONObject(i).optString("package"))) items.put(old.getJSONObject(i));
            }
            JSONArray oldPending = new JSONArray(prefs.get("pending_json").isEmpty() ? "[]" : prefs.get("pending_json"));
            for (int i = 0; i < oldPending.length(); i++) {
                if (!only.equals(oldPending.getJSONObject(i).optString("package"))) pending.put(oldPending.getJSONObject(i));
            }
        } catch (Exception ignored) {
            // a bad cache just means the others are rebuilt at the next full check
        }
    }

    private boolean failed(String key, String why) {
        prefs.put("last_result", why);
        problems.add(new Problem(key, why, true));
        finish(false);
        return false;
    }

    private void finish(boolean ok) {
        if (ok) prefs.putLong("last_ok_at", System.currentTimeMillis());
        prefs.put("last_result", ok ? "ok" : (problems.isEmpty() ? prefs.get("last_result") : problems.get(0).summary));
        logOutcome();
        log.line("=== check finished: " + (ok ? "ok" : "PROBLEMS: " + problems.size()));
    }

    private void step(String s) {
        step = s;
        log.line("-- " + s);
    }

    private void takeSettings(JSONObject m) {
        JSONObject s = m.optJSONObject("settings");
        if (s != null) {
            prefs.putInt("interval_server", s.optInt("interval_minutes", 0));
            prefs.putInt("playing_server", s.optBoolean("install_while_playing") ? 1 : 0);
            if (s.has("update_cooldown_minutes")) prefs.putInt("cooldown_server", Math.max(0, s.optInt("update_cooldown_minutes")));
            JSONObject w = s.optJSONObject("wake"); // a server too old to say leaves waking off
            prefs.putInt("wake_enabled", w != null && w.optBoolean("enabled") ? 1 : 0);
            prefs.putInt("wake_quiet", w == null || w.optBoolean("quiet", true) ? 1 : 0);
            prefs.put("wake_from", w == null ? "" : w.optString("from"));
            prefs.put("wake_to", w == null ? "" : w.optString("to"));
        }
        JSONObject t = m.optJSONObject("telegram");
        if (t != null) {
            prefs.put("tg_token_server", t.optString("token"));
            prefs.put("tg_chat_server", t.optString("chat"));
            log.hide(prefs.telegramToken());
        }
        String name = m.optString("name");
        if (!name.isEmpty()) prefs.put("name", name);
        Scheduler.schedule(ctx, prefs);
    }

    /**
     * Who can answer Android's confirmation screens for this check: the person's screen when the app is open, or
     * the app itself in the background, which works when it may start a screen from the background (Display over
     * other apps) and the accessibility service is on to press the button. Null when neither is possible, and the
     * change waits until the app is opened or the TV turns on, unless this device may be woken for it.
     */
    private Installer.Launcher confirmLauncher() {
        if (launcher != null) return launcher;
        // only once the puppeteer has really pressed a confirmation, or while somebody is still setting the TV up and can press it
        // instead: otherwise a dialog nobody presses would just sit on the screen
        if (Puppet.connected && (prefs.getLong("puppet_pressed_at", 0) > 0 || prefs.justPaired()) && DeviceFacts.canDrawOverlays(ctx)
                && (DeviceFacts.screenOn(ctx) || (wakeOk && Waker.allowed(ctx)))) return background;
        return null;
    }

    // ---- the boot helper this app replaces ----

    private static final String OLD_HELPER = "com.sloccy.bootadb";

    /**
     * The earlier way of updating needed a small helper app on the TV. Nothing needs it now. When
     * the person presses Confirm, Android's own uninstall dialog is shown; otherwise it is only
     * listed (and never sent to Telegram: it is optional).
     */
    private void oldHelper() {
        try {
            pm.getPackageInfo(OLD_HELPER, 0);
        } catch (PackageManager.NameNotFoundException e) {
            return;
        }
        String why = "Optional: remove the old “TV settings helper” app. TV Patcher replaces it, and nothing needs it any more.";
        if (launcher == null) return; // optional, so never queued: it goes when a check is started from the app
        try {
            step("Removing the old helper");
            Installer.Result u = Installer.uninstall(ctx, OLD_HELPER, launcher, log);
            log.line("old helper uninstall result: " + u);
        } catch (Exception e) {
            log.error("removing the old helper", e);
        }
    }

    // ---- one app ----

    private static final class Installed {
        String versionName = "";
        long versionCode;
        String contentId = "";
        String signer = "";
        String error = "";
    }

    private Installed readInstalled(String pkg) {
        Installed in = new Installed();
        try {
            PackageInfo pi = pm.getPackageInfo(pkg, PackageManager.GET_SIGNING_CERTIFICATES);
            in.versionName = pi.versionName == null ? "" : pi.versionName;
            in.versionCode = pi.getLongVersionCode();
            in.signer = signerOf(pi);
            in.contentId = contentIdOf(pkg, new File(pi.applicationInfo.sourceDir), in.versionCode, in.signer);
            return in;
        } catch (PackageManager.NameNotFoundException e) {
            return null;
        } catch (Exception e) {
            in.error = e.toString();
            log.error("cannot read the installed " + pkg, e);
            return in;
        }
    }

    /**
     * What an installed APK installs. Reading it means opening the file and listing every entry, which for a big app
     * is real work, and the answer only changes when the file does: so it is remembered against the file's path, size,
     * modification time, version and signer, and any difference at all works it out again.
     */
    private String contentIdOf(String pkg, File apk, long versionCode, String signer) throws Exception {
        String key = apk.getPath() + "|" + apk.length() + "|" + apk.lastModified() + "|" + versionCode + "|" + signer;
        String saved = prefs.get("cid_" + pkg);
        int nl = saved.indexOf('\n');
        if (nl > 0 && saved.substring(0, nl).equals(key)) return saved.substring(nl + 1);
        String id = ContentId.of(apk, signer);
        prefs.put("cid_" + pkg, key + "\n" + id);
        return id;
    }

    private static String signerOf(PackageInfo pi) throws Exception {
        SigningInfo si = pi.signingInfo;
        if (si == null) return "";
        Signature[] s = si.getApkContentsSigners();
        return s == null || s.length == 0 ? "" : ContentId.sha256Hex(s[0].toByteArray());
    }

    private void process(JSONObject e, boolean skipPlaying) throws Exception {
        String pkg = e.getString("package");
        String ip = e.optString("installed_package", "");
        if (ip.isEmpty()) ip = pkg;
        String name = e.optString("name", pkg);
        if (name.isEmpty()) name = pkg;
        String want = e.getString("content_id");
        String version = e.optString("version");
        String wantName = e.optString("version_name", "");
        long wantCode = e.optLong("version_code", 0);
        String patchesTag = e.optString("patches", "");
        String sha = e.getString("sha256").toLowerCase(Locale.ROOT);
        long size = e.optLong("size");
        int forceSeq = e.optInt("force_seq", 0);
        boolean allowUninstall = e.optBoolean("allow_uninstall", true);
        String url = prefs.server() + e.getString("url");

        step("Checking " + name);
        prefs.put("ip_" + pkg, ip); // the report names what is installed, which a clone patch renames
        Installed have = readInstalled(ip);
        log.line(name + " (" + ip + "): wanted " + version + " " + want);
        log.line("    installed: " + (have == null ? "not installed" : have.versionName + " (code " + have.versionCode + ") "
                + (have.error.isEmpty() ? have.contentId : "identity unreadable: " + have.error)));
        // Android's name for the installed version, in the server's words when it is the wanted one
        final String haveShown = have == null ? "" : Versions.shown(have.versionName, have.versionCode, wantName, wantCode, version);
        boolean forcedAgain = forceSeq > prefs.getInt("force_" + pkg, 0) || (forceOnly && pkg.equals(only)) || prefs.getInt("again_" + pkg, 0) == 1;
        boolean adopt = false;
        if (have != null && have.error.isEmpty() && have.contentId.equals(want) && !forcedAgain) {
            if (shouldAdopt(ip, pkg)) {
                // Android only updates an app silently when the app that installed it is the one asking.
                // Reinstalling the very same build once makes TV Patcher that installer (the dialog is
                // pressed by the puppeteer), so every later update of this app is silent.
                adopt = true;
                log.line("    up to date, but not installed by TV Patcher: reinstalling the same build once so it can update it silently from now on");
            } else {
                offered.remove(sha); // nothing to download for it
                dropFiles(Download.leftovers(ctx.getCacheDir(), offered));
                item(pkg, name, "current", "up to date", haveShown, version);
                return;
            }
        }
        if (have != null && !have.error.isEmpty() && Versions.same(have.versionName, have.versionCode, wantName, wantCode, version) && !forcedAgain) {
            item(pkg, name, "current", "same version; its identity could not be read, so it is left alone", haveShown, version);
            return;
        }
        if (forcedAgain) log.line("    the server asked for it to be installed again (force " + forceSeq + ")");

        if (have != null && !adopt && !pkg.equals(SELF)) {
            String cool = coolingDown(skipPlaying || forcedAgain);
            if (cool != null) {
                log.line("    " + cool + ": " + name + " keeps what it has until then (Check now, or Run now on the page, updates it anyway)");
                item(pkg, name, "deferred", cool, haveShown, version);
                return;
            }
        }
        if (!skipPlaying) {
            String busy = inUse(ip, pkg);
            if (busy != null) {
                log.line("    " + busy + ": leaving " + name + " for the next check (Check now, or Run now on the page, updates it anyway)");
                item(pkg, name, "deferred", "waiting, " + busy, haveShown, version);
                return;
            }
        }
        if (!DeviceFacts.canInstall(ctx)) {
            String why = "“Install apps” is switched off for TV Patcher on this TV. Open TV Patcher there to switch it on.";
            item(pkg, name, "pending", why, haveShown, version);
            addPending(pkg, ip, name, "permission", why);
            return;
        }

        File apk = fetch(url, sha, size, name);
        prefs.remove("again_" + pkg);
        // what Android would refuse is known before asking it
        PackageInfo arc = pm.getPackageArchiveInfo(apk.getPath(), PackageManager.GET_SIGNING_CERTIFICATES);
        if (arc == null || !ip.equals(arc.packageName)) {
            //noinspection ResultOfMethodCallIgnored
            apk.delete();
            throw new Exception("the downloaded file is not " + ip + " (it says " + (arc == null ? "nothing readable" : arc.packageName) + ")");
        }
        if (have != null) logSilent(ip, arc);
        boolean blocked = false;
        String blockedWhy = "";
        if (have != null && !have.signer.isEmpty()) {
            String newSigner = signerOf(arc);
            if (!newSigner.isEmpty() && !newSigner.equals(have.signer)) {
                blocked = true;
                blockedWhy = "it is signed with a different key than the installed copy";
            } else if (arc.getLongVersionCode() < have.versionCode) {
                blocked = true;
                blockedWhy = "the installed copy is newer (" + have.versionCode + ") than this build (" + arc.getLongVersionCode() + ")";
            }
        }

        Installer.Result r = null;
        if (!blocked) {
            step("Installing " + name);
            r = Installer.install(ctx, apk, ip, confirmLauncher(), log);
            log.line("    install result: " + r);
            if (adopt) prefs.put("adopted_" + pkg, "1"); // once, whatever the answer: never a loop
            if (r.ok()) {
                done(pkg, name, have, version, wantName, wantCode, patchesTag, forceSeq, apk);
                return;
            }
            if (r.deferred) { // held back on purpose while someone watches: quiet, and tried again at the next check
                log.line("    " + name + " waits until the TV is not being watched");
                item(pkg, name, "deferred", "waiting until you are not watching", haveShown, version);
                return;
            }
            if (r.cancelled()) {
                String why = name + " was not installed: Cancel was pressed when Android asked. TV Patcher asks again when it is opened. "
                        + "If it should not be on this TV, untick it on the server's page.";
                item(pkg, name, "pending", why, haveShown, version);
                addPending(pkg, ip, name, "confirm", why);
                return;
            }
            if (r.needsUser) {
                String why = name + " is waiting for Android's confirmation. TV Patcher finishes it by itself when it is opened or the TV is turned on"
                        + helpful(" (switch on “Operate the TV for you” to finish in the background)") + ".";
                item(pkg, name, "pending", why, haveShown, version);
                addPending(pkg, ip, name, "confirm", why);
                return;
            }
            if (have != null && r.needsUninstall()) {
                blocked = true;
                blockedWhy = r.message;
            }
        }
        if (blocked) {
            log.line("    Android cannot replace the installed app: " + blockedWhy);
            if (!allowUninstall) {
                String why = name + ": " + blockedWhy + ", and uninstalling is switched off for it on the server (allow_uninstall). Uninstall " + ip + " on the TV by hand; you will have to log in again.";
                item(pkg, name, "failed", why, haveShown, version);
                problems.add(new Problem("app:" + pkg, why, true));
                return;
            }
            if (confirmLauncher() == null) {
                String why = name + " must be uninstalled first (" + blockedWhy + "), and you will have to log in again. TV Patcher does it by itself when it is opened or the TV is turned on"
                        + helpful(" (switch on “Operate the TV for you” to do it in the background)") + ".";
                item(pkg, name, "pending", why, haveShown, version);
                addPending(pkg, ip, name, "uninstall", why);
                return;
            }
            step("Uninstalling " + name);
            Installer.Result u = Installer.uninstall(ctx, ip, confirmLauncher(), log);
            log.line("    uninstall result: " + u);
            if (u.deferred) {
                item(pkg, name, "deferred", "waiting until you are not watching", haveShown, version);
                return;
            }
            if (!u.ok()) {
                String why = name + ": the uninstall did not happen (" + u.message + ")";
                item(pkg, name, "failed", why, haveShown, version);
                problems.add(new Problem("app:" + pkg, why, true));
                return;
            }
            step("Installing " + name);
            r = Installer.install(ctx, apk, ip, confirmLauncher(), log);
            log.line("    install result after the uninstall: " + r);
            if (r.ok()) {
                done(pkg, name, null, version, wantName, wantCode, patchesTag, forceSeq, apk);
                return;
            }
        }
        String why = name + ": install failed. " + (r == null ? "" : r.plain());
        item(pkg, name, "failed", why, haveShown, version);
        problems.add(new Problem("app:" + pkg, why, true));
    }

    /**
     * Why this app must wait, or null when it can be updated now. Updating an app closes it, so the
     * only thing that matters is whether the person is in it. With "usage access" that is exact: the
     * screen is on and this app is the one in front. Without it, the safe old rule: wait while anything
     * plays. The setting "update the app I'm using" switches the wait off.
     */
    private String inUse(String installedPkg, String pkg) {
        if (prefs.installWhilePlaying()) return null;
        if (Puppet.connected || DeviceFacts.usageAccess(ctx)) {
            if (!DeviceFacts.screenOn(ctx)) return null;
            String front = DeviceFacts.foregroundPackage(ctx);
            log.line("    app in front: " + front);
            return front != null && (front.equals(installedPkg) || front.equals(pkg)) ? "you are using it" : null;
        }
        return DeviceFacts.playing(ctx) ? "something is playing (give TV Patcher usage access to wait only for the app you are in)" : null;
    }

    /** Whether to reinstall an up-to-date app once so that TV Patcher becomes its installer. Needs the puppeteer, once per app. */
    private boolean shouldAdopt(String installedPkg, String pkg) {
        // where every update asks anyway, being the installer buys nothing
        if (!PuppetRules.silentUpdates(android.os.Build.VERSION.SDK_INT)) return false;
        // adopting means a confirmation per app, so it waits until the puppeteer has proved it can press them
        if (!Puppet.connected || prefs.getLong("puppet_pressed_at", 0) == 0 || !prefs.get("adopted_" + pkg).isEmpty()) return false;
        try {
            String by = pm.getInstallSourceInfo(installedPkg).getInstallingPackageName();
            if (ctx.getPackageName().equals(by)) {
                prefs.put("adopted_" + pkg, "1");
                return false;
            }
            log.line("    installed by: " + by);
            return true;
        } catch (Exception e) {
            return false;
        }
    }

    private void done(String pkg, String name, Installed before, String version, String wantName, long wantCode, String patchesTag, int forceSeq, File apk) {
        prefs.putInt("force_" + pkg, forceSeq);
        prefs.put("adopted_" + pkg, "1");
        //noinspection ResultOfMethodCallIgnored
        apk.delete();
        boolean sameVersion = before != null && Versions.same(before.versionName, before.versionCode, wantName, wantCode, version);
        String from = before == null ? "new" : Versions.shown(before.versionName, before.versionCode, wantName, wantCode, version);
        item(pkg, name, "installed", before == null ? "newly installed" : sameVersion ? "installed again" : "updated from " + from, version, version);
        // the same version again means new patches, and saying "13.2.2 → 13.2.2" would read as an update that did nothing
        String line;
        if (sameVersion) line = name + " " + version + (patchesTag.isEmpty() ? ", rebuilt" : ", new patches " + patchesTag);
        else line = name + " " + (before == null || before.versionName.isEmpty() ? "" : from + " → ") + version;
        installed.add(line);
        // The install stays in the item list and log; successful installs do not send Telegram messages.
    }

    /** A hint about the accessibility service, for TVs where it is off and can be switched on. */
    private String helpful(String hint) {
        return Puppet.connected || Accesses.refused(ctx) ? "" : hint;
    }

    private void addPending(String pkg, String ip, String name, String kind, String why) throws Exception {
        pending.put(new JSONObject().put("package", pkg).put("installed_package", ip).put("name", name).put("kind", kind).put("reason", why));
        problems.add(new Problem("pending:" + pkg, why, false));
    }

    private void item(String pkg, String name, String state, String message) {
        item(pkg, name, state, message, "", "");
    }

    private void item(String pkg, String name, String state, String message, String have, String want) {
        try {
            items.put(new JSONObject().put("package", pkg).put("name", name).put("state", state).put("message", message)
                    .put("installed", have).put("wanted", want));
        } catch (Exception ignored) { /* a string key cannot fail */ }
    }

    // ---- download ----

    private File fetch(String url, String sha, long size, String name) throws Exception {
        File dir = ctx.getCacheDir();
        File f = new File(dir, sha + ".apk");
        if (f.exists() && sha.equals(Download.sha256(f))) {
            log.line("    already downloaded: " + f.getName());
            return f;
        }
        File part = Download.part(f); // what an interrupted download left, to go on from
        long free = new android.os.StatFs(dir.getPath()).getAvailableBytes();
        long need = size * 2 - Math.min(part.length(), size);
        if (size > 0 && free < need) { // what other apps have downloaded so far gives way
            dropFiles(Download.leftovers(dir, java.util.Collections.singleton(sha)));
            free = new android.os.StatFs(dir.getPath()).getAvailableBytes();
        }
        if (size > 0 && free < need) {
            throw new Exception("not enough free space for " + name + ": " + (free / (1024 * 1024)) + " MB free, " + (need / (1024 * 1024)) + " MB needed");
        }
        step("Downloading " + name);
        Download.fetch(log::line, url, prefs.token(), f, sha, 4, 3000);
        return f;
    }

    // ---- report ----

    private void report(boolean sentLog, String result) {
        try {
            step("Reporting to the server");
            JSONArray pk = new JSONArray();
            JSONArray its = items;
            for (int i = 0; i < its.length(); i++) {
                JSONObject it = its.getJSONObject(i);
                String ip = it.getString("package");
                // the installed package may carry another name (a clone), so look at what the server called it
                String name = prefs.get("ip_" + ip);
                Installed in = readInstalled(name.isEmpty() ? ip : name);
                if (in != null) { // one that is there but could not be read has no content_id: it is not gone
                    pk.put(new JSONObject().put("package", name.isEmpty() ? ip : name).put("version_name", in.versionName).put("content_id", in.contentId));
                }
            }
            JSONObject settings = new JSONObject().put("interval_minutes", prefs.intervalMinutes())
                    .put("install_while_playing", prefs.installWhilePlaying()).put("telegram", prefs.telegramConfigured());
            JSONObject body = new JSONObject().put("agent_version", DeviceFacts.ownVersionCode(ctx))
                    .put("name", DeviceFacts.name(ctx)).put("model", android.os.Build.MANUFACTURER + " " + android.os.Build.MODEL)
                    .put("android", android.os.Build.VERSION.RELEASE).put("sdk", android.os.Build.VERSION.SDK_INT)
                    .put("abis", new JSONArray(android.os.Build.SUPPORTED_ABIS)).put("result", result).put("settings", settings)
                    .put("late_minutes", prefs.getInt("late_minutes", 0)).put("standby_bucket", DeviceFacts.standbyBucket(ctx))
                    .put("battery_exempt", DeviceFacts.batteryExempt(ctx)).put("wake", prefs.get("wake_result"))
                    .put("packages", pk).put("items", slimItems()).put("pending", slimPending()).put("sent_log", sentLog)
                    .put("self_update", prefs.get("self_problem"));
            Http.Reply r = Http.postJson(log, prefs.server() + "/agent/report", prefs.token(), body.toString());
            if (!r.ok()) log.line("the server did not take the report: " + r.code);
        } catch (Exception e) {
            log.error("could not report to the server", e);
        }
    }

    private JSONArray slimItems() throws Exception {
        JSONArray o = new JSONArray();
        for (int i = 0; i < items.length(); i++) {
            JSONObject it = items.getJSONObject(i);
            o.put(new JSONObject().put("package", it.getString("package")).put("state", it.getString("state"))
                    .put("message", Http.clip(it.optString("message"), 400)));
        }
        return o;
    }

    private JSONArray slimPending() throws Exception {
        JSONArray o = new JSONArray();
        for (int i = 0; i < pending.length(); i++) {
            JSONObject p = pending.getJSONObject(i);
            o.put(new JSONObject().put("package", p.getString("package")).put("reason", Http.clip(p.optString("reason"), 400)));
        }
        return o;
    }

    // ---- the agent updates itself last, after it has reported ----

    private void selfUpdate(JSONObject a) {
        if (a == null) return;
        try {
            long have = DeviceFacts.ownVersionCode(ctx);
            long want = a.optLong("version_code");
            if (want <= have) {
                prefs.remove("self_problem");
                return;
            }
            log.line("a newer TV Patcher is offered: " + want + " (this is " + have + ")");
            if (!DeviceFacts.canInstall(ctx)) {
                String why = "TV Patcher cannot update itself: “Install apps” is switched off for it on this TV. Open TV Patcher there to switch it on.";
                addPending(SELF, SELF, "TV Patcher", "permission", why);
                prefs.put("pending_json", pending.toString());
                prefs.put("self_problem", why);
                return;
            }
            step("Updating TV Patcher itself");
            File apk = fetch(prefs.server() + a.getString("url"), a.getString("sha256").toLowerCase(Locale.ROOT), a.optLong("size"), "TV Patcher");
            Installer.Result r = Installer.install(ctx, apk, SELF, confirmLauncher(), log);
            log.line("self-update result: " + r);
            if (r.needsUser) {
                String why = "TV Patcher has a newer version and is waiting for Android's confirmation; it finishes by itself when it is opened or the TV is turned on.";
                addPending(SELF, SELF, "TV Patcher", "confirm", why);
                prefs.put("pending_json", pending.toString());
                prefs.put("self_problem", why);
            } else if (!r.ok()) {
                problems.add(new Problem("self", "Updating TV Patcher itself failed: " + r, true));
                prefs.put("self_problem", Http.clip(r.toString(), 300));
            }
        } catch (Exception e) {
            log.error("updating TV Patcher itself", e);
            problems.add(new Problem("self", "Updating TV Patcher itself failed: " + e, true));
            prefs.put("self_problem", Http.clip(e.toString(), 300)); // the report has gone out already: the next one says it
        }
    }

    // ---- messages ----

    /** What went wrong without Java's name for it, unless the message says nothing on its own. */
    private static String plain(Exception e) {
        String m = e.getMessage();
        return m == null || m.length() < 20 ? e.toString() : m;
    }

    private static String stamp() {
        return new SimpleDateFormat("yyyyMMdd-HHmmss", Locale.US).format(new Date());
    }

    private String tvName() {
        String n = prefs.get("name");
        return n.isEmpty() ? DeviceFacts.name(ctx) : n;
    }

    /** Keep successful installs and problems in the log; only an explicitly requested debug log is sent. */
    private void logOutcome() {
        for (Problem p : problems) log.line("not sent to Telegram: " + p.summary);
        prefs.remove("batch_installed"); // clear a batch left by an older app version
    }

    private static String safe(String s) { return s.replaceAll("[^A-Za-z0-9._-]", "_"); }

    // ---- an earlier version kept a log that could not be sent; nothing is sent by itself now ----

    private void flushOutbox() {
        File f = new File(ctx.getFilesDir(), "outbox.txt");
        //noinspection ResultOfMethodCallIgnored
        if (f.exists()) f.delete();
    }

    private boolean sendRequestedLog() {
        log.line("the page asked for the debug log");
        String text = log.allText();
        boolean ok = false;
        try {
            Http.Reply r = Http.request(log, "POST", prefs.server() + "/agent/log", prefs.token(), text, "text/plain");
            ok = r.ok();
        } catch (Exception e) {
            log.error("uploading the log", e);
        }
        if (tg.ready()) {
            String err = tg.document("tvagent-" + safe(tvName()) + "-" + stamp() + ".txt", text, tvName() + ": debug log you asked for");
            if (err != null) log.line("could not send the log to Telegram: " + err);
            else ok = true;
        }
        return ok;
    }

    /** "Send debug log" on the TV: no check, just the logs so far. Returns null when sent, else why not. */
    static String sendLogNow(Context c) {
        Prefs p = new Prefs(c);
        AgentLog l = new AgentLog(c);
        l.hide(p.token());
        l.hide(p.telegramToken());
        Telegram t = new Telegram(p, l);
        String n = p.get("name");
        if (n.isEmpty()) n = DeviceFacts.name(c);
        String text = DeviceFacts.header(c, p) + "\n" + SettingsMap.describe(c, true) + "\nwhat the accessibility service saw and did:\n"
                + Puppet.recent() + "\n" + l.allText();
        return t.document("tvagent-" + safe(n) + "-" + stamp() + ".txt", text, n + ": debug log");
    }

    /** "Send test message" in Settings. Null when sent. */
    static String testMessage(Context c) {
        Prefs p = new Prefs(c);
        AgentLog l = new AgentLog(c);
        l.hide(p.telegramToken());
        Telegram t = new Telegram(p, l);
        String n = p.get("name");
        return t.message((n.isEmpty() ? DeviceFacts.name(c) : n) + ": this is a test message from TV Patcher on the TV.");
    }
}
