package com.sloccy.tvagent;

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

    /** The app is about to ask the system to install (or uninstall) pkg: its confirmation may be pressed for the next 3 minutes. */
    static void expect(String kind, String pkg, String label) {
        expectation = new PuppetRules.Expect(kind, pkg, label, System.currentTimeMillis() + 3 * 60_000L);
        line("expecting the system to ask about " + kind + " of " + pkg + " (\"" + label + "\")");
    }

    static void clear() {
        expectation = null;
    }

    /** The live expectation, or null (none, or it ran out). */
    static PuppetRules.Expect expecting() {
        PuppetRules.Expect e = expectation;
        return e != null && System.currentTimeMillis() <= e.until ? e : null;
    }

    static void line(String s) {
        AgentLog l = sink;
        if (l != null) l.line("puppet: " + s);
        synchronized (RING) {
            RING.addLast(System.currentTimeMillis() + " " + s);
            while (RING.size() > RING_MAX) RING.removeFirst();
        }
    }

    /** What the service has seen and done since the app last asked, oldest first. */
    static String recent() {
        StringBuilder b = new StringBuilder();
        synchronized (RING) {
            for (String s : RING) b.append(s).append('\n');
        }
        return b.toString();
    }
}
