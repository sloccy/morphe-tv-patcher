package com.sloccy.tvagent;

import android.app.PendingIntent;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInstaller;

import java.io.File;
import java.io.FileInputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;

/**
 * Installs and uninstalls through PackageInstaller. The system answers each request with a broadcast
 * to {@link ResultReceiver}, which hands the answer back here by the request's token.
 *
 * An update of an app this app installed itself is silent (Android 12+). Anything else comes back
 * as "needs the person to confirm": a check running in the background records that and moves on,
 * and a check the person started from the app shows the system's own dialog on the TV.
 */
final class Installer {
    private Installer() {}

    /** Shows the system's confirmation screen. Null in a background check. */
    interface Launcher {
        void launch(Intent confirm);

        /** Whether a screen may be shown right now. A background launcher says no while someone is watching. */
        default boolean allowed() {
            return true;
        }

        /** How long to wait for the person (or the puppeteer) to answer a screen it started. */
        default long patienceMs() {
            return 10 * 60_000L;
        }
    }

    static final class Result {
        int status = Integer.MIN_VALUE; // PackageInstaller.STATUS_*
        String message = "";
        int legacy = Integer.MIN_VALUE; // Android's older, finer number for the same, when it gives one
        String other = "";              // EXTRA_OTHER_PACKAGE_NAME: the app that is in the way
        boolean timedOut;
        boolean needsUser;              // it wanted a confirmation, and nobody was there to give it
        boolean deferred;               // ...because someone is watching, so it was held back on purpose

        boolean ok() { return status == PackageInstaller.STATUS_SUCCESS; }

        /** Android refuses to replace the installed app, and only an uninstall gets past it. */
        boolean needsUninstall() {
            return PuppetRules.needsUninstall(status == PackageInstaller.STATUS_FAILURE_CONFLICT, message);
        }

        /** Somebody answered Android's question with Cancel. */
        boolean cancelled() {
            return status == PackageInstaller.STATUS_FAILURE_ABORTED && PuppetRules.saidNo(message);
        }

        /** Why it failed, for a person; the log has Android's own words. */
        String plain() {
            return PuppetRules.installFailure(status == PackageInstaller.STATUS_FAILURE_STORAGE, message, toString());
        }

        @Override public String toString() {
            return "status=" + status + " (" + name(status) + ") message=\"" + message + "\"" + (legacy != Integer.MIN_VALUE ? " legacy=" + legacy : "") + (other.isEmpty() ? "" : " other=" + other)
                    + (timedOut ? " TIMED OUT" : "") + (needsUser ? " needsUser" : "");
        }
    }

    static String name(int s) {
        switch (s) {
            case PackageInstaller.STATUS_SUCCESS: return "SUCCESS";
            case PackageInstaller.STATUS_PENDING_USER_ACTION: return "PENDING_USER_ACTION";
            case PackageInstaller.STATUS_FAILURE: return "FAILURE";
            case PackageInstaller.STATUS_FAILURE_BLOCKED: return "FAILURE_BLOCKED";
            case PackageInstaller.STATUS_FAILURE_ABORTED: return "FAILURE_ABORTED";
            case PackageInstaller.STATUS_FAILURE_INVALID: return "FAILURE_INVALID";
            case PackageInstaller.STATUS_FAILURE_CONFLICT: return "FAILURE_CONFLICT";
            case PackageInstaller.STATUS_FAILURE_STORAGE: return "FAILURE_STORAGE";
            case PackageInstaller.STATUS_FAILURE_INCOMPATIBLE: return "FAILURE_INCOMPATIBLE";
            default: return "?";
        }
    }

    private static final class Wait {
        final CompletableFuture<Result> done = new CompletableFuture<>();
        final Launcher launcher;
        final AgentLog log;
        final int session; // -1 for an uninstall

        Wait(Launcher l, AgentLog log, int session) {
            launcher = l;
            this.log = log;
            this.session = session;
        }
    }

    private static final ConcurrentHashMap<Integer, Wait> WAITING = new ConcurrentHashMap<>();
    private static final AtomicInteger TOKENS = new AtomicInteger(1000);
    static final String ACTION = "com.sloccy.tvagent.RESULT";
    private static final long PATIENCE_MINUTES = 10;

    /** Installs apk as pkg. Blocks until the system has answered (or ten minutes pass). */
    static Result install(Context c, File apk, String pkg, Launcher launcher, AgentLog log) throws Exception {
        PackageInstaller pi = c.getPackageManager().getPackageInstaller();
        PackageInstaller.SessionParams p = new PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL);
        p.setAppPackageName(pkg);
        p.setSize(apk.length());
        // Android 12 added updates with no screen. Before that there is nothing to ask for, and every install is confirmed.
        boolean mayBeSilent = PuppetRules.silentUpdates(android.os.Build.VERSION.SDK_INT);
        if (mayBeSilent) Newer.noUserAction(p);
        // say it came from an app store, which is also how Android decides whether to restrict what an app may ask for
        if (android.os.Build.VERSION.SDK_INT >= 33) Newer.fromStore(p);
        int session = pi.createSession(p);
        int token = TOKENS.incrementAndGet();
        Puppet.expect("install", pkg, labelOf(c, apk, pkg));
        Wait w = new Wait(launcher, log, session);
        WAITING.put(token, w);
        log.line("install session " + session + " for " + pkg + ": " + apk.length() + " bytes, " + (mayBeSilent ? "user action not required" : "Android will ask") + ", token " + token);
        try {
            try (PackageInstaller.Session s = pi.openSession(session)) {
                try (InputStream in = new FileInputStream(apk); OutputStream out = s.openWrite("base.apk", 0, apk.length())) {
                    byte[] buf = new byte[256 * 1024];
                    int n;
                    while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
                    s.fsync(out);
                }
                s.commit(callback(c, token).getIntentSender());
            }
            return await(w, token, pi);
        } finally {
            WAITING.remove(token);
            Puppet.clear();
        }
    }

    /** What the system calls the app in its dialogs: the label of the file being installed, else of the installed app. */
    private static String labelOf(Context c, File apk, String pkg) {
        try {
            android.content.pm.PackageManager pm = c.getPackageManager();
            // a path that is not a file (an uninstall has none) must not be asked: Android answers with the bare package name
            android.content.pm.PackageInfo info = apk.isFile() ? pm.getPackageArchiveInfo(apk.getPath(), 0) : null;
            if (info != null && info.applicationInfo != null) {
                info.applicationInfo.sourceDir = apk.getPath();
                info.applicationInfo.publicSourceDir = apk.getPath();
                return info.applicationInfo.loadLabel(pm).toString();
            }
            return pm.getApplicationLabel(pm.getApplicationInfo(pkg, 0)).toString();
        } catch (Exception e) {
            return pkg;
        }
    }

    /** Uninstalls pkg. Always shows the system's confirmation, so it needs a launcher. */
    static Result uninstall(Context c, String pkg, Launcher launcher, AgentLog log) throws Exception {
        PackageInstaller pi = c.getPackageManager().getPackageInstaller();
        int token = TOKENS.incrementAndGet();
        Wait w = new Wait(launcher, log, -1);
        WAITING.put(token, w);
        log.line("uninstalling " + pkg + ", token " + token);
        Puppet.expect("uninstall", pkg, labelOf(c, new File(""), pkg));
        try {
            pi.uninstall(pkg, callback(c, token).getIntentSender());
            Result r = await(w, token, pi);
            if (r.ok()) confirmGone(c, pkg, r, log);
            return r;
        } finally {
            WAITING.remove(token);
            Puppet.clear();
        }
    }

    /**
     * Android can say an uninstall succeeded a moment before the app is really gone, and on at least one TV it said so while the app stayed.
     * Installing on top of a copy that is still there fails with a confusing signature conflict, so wait (up to 15 s) until the
     * package is gone, and if it never goes say exactly that instead.
     */
    private static void confirmGone(Context c, String pkg, Result r, AgentLog log) throws InterruptedException {
        android.content.pm.PackageManager pm = c.getPackageManager();
        for (int i = 0; i < 30; i++) {
            try {
                pm.getPackageInfo(pkg, 0);
            } catch (android.content.pm.PackageManager.NameNotFoundException gone) {
                if (i > 0) log.line("the app was gone " + (i * 500) + " ms after Android said the uninstall had worked");
                return;
            }
            Thread.sleep(500);
        }
        r.status = PackageInstaller.STATUS_FAILURE;
        r.message = "Android said the uninstall worked, but " + pkg + " is still installed after 15 seconds. Its own uninstall screen may be stuck: "
                + "remove the app by hand in Settings → Apps, or press Check now again.";
        log.line(r.message);
    }

    private static PendingIntent callback(Context c, int token) {
        Intent i = new Intent(ACTION).setClass(c, ResultReceiver.class).putExtra("token", token);
        // mutable: the system adds the status, message and confirmation intent to it
        // (before Android 12 there is no flag for it: a PendingIntent is mutable unless it says otherwise)
        int mutable = android.os.Build.VERSION.SDK_INT >= 31 ? Newer.mutableFlag() : 0;
        return PendingIntent.getBroadcast(c, token, i, mutable | PendingIntent.FLAG_UPDATE_CURRENT);
    }

    private static Result await(Wait w, int token, PackageInstaller pi) throws Exception {
        long patience = w.launcher == null ? PATIENCE_MINUTES * 60_000L : w.launcher.patienceMs();
        try {
            return w.done.get(patience, TimeUnit.MILLISECONDS);
        } catch (java.util.concurrent.TimeoutException e) {
            Result r = new Result();
            r.timedOut = true;
            r.message = "no answer from Android after " + (patience / 1000) + " seconds";
            if (w.session >= 0) {
                try { pi.abandonSession(w.session); } catch (Exception ignored) { /* already gone */ }
            }
            return r;
        }
    }

    /** Called by {@link ResultReceiver} with what the system said. */
    static void answer(Context c, Intent i) {
        int token = i.getIntExtra("token", -1);
        Wait w = WAITING.get(token);
        int status = i.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE);
        String msg = i.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE);
        String other = i.getStringExtra(PackageInstaller.EXTRA_OTHER_PACKAGE_NAME);
        int legacy = i.getIntExtra("android.content.pm.extra.LEGACY_STATUS", Integer.MIN_VALUE);
        if (w == null) return; // nobody is waiting (the process was restarted): nothing to tell
        w.log.line("system answered: status=" + status + " (" + name(status) + ") message=\"" + msg + "\" other=" + other
                + " legacy=" + legacy + " session=" + i.getIntExtra(PackageInstaller.EXTRA_SESSION_ID, -1));
        if (status == PackageInstaller.STATUS_PENDING_USER_ACTION) {
            @SuppressWarnings("deprecation") // the typed form needs Android 13; this app runs on 11
            Intent confirm = (Intent) i.getParcelableExtra(Intent.EXTRA_INTENT);
            boolean watching = w.launcher != null && !w.launcher.allowed();
            if (watching) w.log.line("someone is watching: not showing the confirmation over it, it waits until they are not");
            if (w.launcher != null && confirm != null && !watching) {
                w.log.line("showing the confirmation on the TV");
                confirm.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                w.launcher.launch(confirm); // the real answer follows after the person decides
                return;
            }
            Result r = new Result();
            r.status = status;
            r.message = msg == null ? "" : msg;
            r.needsUser = true;
            r.deferred = watching;
            if (w.session >= 0) {
                try { c.getPackageManager().getPackageInstaller().abandonSession(w.session); } catch (Exception ignored) { /* gone */ }
            }
            w.done.complete(r);
            return;
        }
        Result r = new Result();
        r.status = status;
        r.message = msg == null ? "" : msg;
        r.legacy = legacy;
        r.other = other == null ? "" : other;
        w.done.complete(r);
    }
}
