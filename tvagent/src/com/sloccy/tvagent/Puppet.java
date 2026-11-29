package com.sloccy.tvagent;

import android.content.Context;

import java.io.File;
import java.io.FileWriter;
import java.nio.file.Files;
import java.util.ArrayDeque;

/**
 * State shared between the app and its accessibility service: the install or uninstall the app is
 * waiting for the system to ask about, whether the service is running, which app is in front, and a
 * short memory of what the service has seen, which goes into the debug log.
 */
final class Puppet {
    private Puppet() {}

    /** Whether the service is switched on in Android's Accessibility settings and running. */
    static volatile boolean connected;
    /** The package whose window came to the front last (system bars and keyboards are not counted). */
    static volatile String front;
    static volatile long frontAt;
    /** The log of the check in progress, so what the service sees lands in it. */
    static volatile AgentLog sink;

    private static volatile PuppetRules.Expect expectation;
    private static final ArrayDeque<String> RING = new ArrayDeque<>();
    private static final int RING_MAX = 300;
    private static final java.text.SimpleDateFormat STAMP = new java.text.SimpleDateFormat("MM-dd HH:mm:ss", java.util.Locale.US);
    private static final long FILE_MAX = 64 * 1024;
    private static volatile File file;

    /** Where the service's history is kept, so it survives the process being restarted (which is when it is most wanted). */
    static void init(Context c) {
        if (file == null) file = new File(c.getApplicationContext().getFilesDir(), "puppet.log");
    }

    /** The app is about to ask the system to install (or uninstall) pkg: its confirmation may be pressed for the next 3 minutes. */
    static void expect(String kind, String pkg, String label) {
        expectation = new PuppetRules.Expect(kind, pkg, label, System.currentTimeMillis() + 3 * 60_000L);
        line("expecting the system to ask about " + kind + " of " + pkg + " (\"" + label + "\")");
        PuppetService.listen(0); // listen closely before the system's dialog can appear
    }

    static void clear() {
        expectation = null;
        PuppetService.listen(10_000L); // a little grace, then back to listening only for which app is in front
    }

    /** The live expectation, or null (none, or it ran out). */
    static PuppetRules.Expect expecting() {
        PuppetRules.Expect e = expectation;
        return e != null && System.currentTimeMillis() <= e.until ? e : null;
    }

    static void line(String s) {
        android.util.Log.i("TVPatcher", "puppet: " + s); // visible to `adb logcat -s TVPatcher` while troubleshooting
        AgentLog l = sink;
        if (l != null) l.line("puppet: " + s);
        synchronized (RING) {
            String stamped = STAMP.format(new java.util.Date()) + " " + s; // inside the lock: SimpleDateFormat is not thread-safe
            RING.addLast(stamped);
            while (RING.size() > RING_MAX) RING.removeFirst();
            File f = file;
            if (f == null) return;
            try {
                if (f.length() > FILE_MAX) { // keep the newest half
                    byte[] all = Files.readAllBytes(f.toPath());
                    Files.write(f.toPath(), java.util.Arrays.copyOfRange(all, all.length / 2, all.length));
                }
                try (FileWriter w = new FileWriter(f, true)) {
                    w.write(stamped + "\n");
                }
            } catch (Exception ignored) {
                // the history is a convenience; losing a line is better than failing
            }
        }
    }

    /** What the service has seen and done since the app last asked, oldest first. */
    static String recent() {
        synchronized (RING) {
            File f = file;
            if (f != null && f.exists()) {
                try {
                    return new String(Files.readAllBytes(f.toPath()), java.nio.charset.StandardCharsets.UTF_8);
                } catch (Exception ignored) {
                    // fall back to what this process remembers
                }
            }
            StringBuilder b = new StringBuilder();
            for (String s : RING) b.append(s).append('\n');
            return b.toString();
        }
    }
}
