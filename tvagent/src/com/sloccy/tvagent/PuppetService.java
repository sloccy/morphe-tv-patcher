package com.sloccy.tvagent;

import android.accessibilityservice.AccessibilityService;
import android.content.Context;
import android.content.Intent;
import android.os.Handler;
import android.os.Looper;
import android.view.accessibility.AccessibilityEvent;
import android.view.accessibility.AccessibilityNodeInfo;

import java.util.ArrayList;
import java.util.List;

/**
 * Operates the TV on the app's behalf, within narrow limits:
 *
 * - presses the system installer's confirmation for an install or uninstall the app itself has just
 *   started, when the window names that app (the rules are in {@link PuppetRules});
 * - walks Android's settings screens for this app's own accesses and switches them on, when asked;
 * - notes which app is in front, which is all it takes from windows of other apps.
 *
 * It reads the contents of installer and settings windows only, and only while it has a reason to.
 */
public final class PuppetService extends AccessibilityService {
    private static PuppetService instance;
    private static final long STEP_TIMEOUT_MS = 20_000L;
    private static final long SCREEN_OPEN_MS = 3_000L;

    private final Handler main = new Handler(Looper.getMainLooper());
    private String lastLogged = "";

    // the run of grants
    private List<Accesses.Access> queue;
    private int qi;
    private long taskStart;
    private int stage;
    private int attemptNo;
    private List<SettingsMap.Attempt> attempts;
    private long attemptAt;
    private long clickedAt;
    private boolean screenSeen;
    private final List<String> report = new ArrayList<>();
    private String appLabel = "TV Patcher";

    @Override
    protected void onServiceConnected() {
        instance = this;
        Puppet.connected = true;
        Puppet.line("service connected");
        try {
            appLabel = getPackageManager().getApplicationLabel(getApplicationInfo()).toString();
        } catch (Exception ignored) {
            // keep the default
        }
    }

    @Override
    public boolean onUnbind(Intent i) {
        instance = null;
        Puppet.connected = false;
        Puppet.line("service disconnected");
        return super.onUnbind(i);
    }

    @Override
    public void onInterrupt() {
        // nothing to stop: every step is a single click
    }

    /** Starts switching on every access in keys that is off. Called from the app's screen. */
    static boolean grant(Context c, List<String> keys) {
        PuppetService s = instance;
        if (s == null) return false;
        s.main.post(() -> s.begin(c, keys));
        return true;
    }

    // ---- events ----

    private static boolean ignoredFront(String pkg) {
        return pkg.equals("android") || pkg.equals("com.android.systemui") || pkg.contains("inputmethod")
                || pkg.equals("com.google.android.tv.remote.service") || pkg.equals("com.google.android.katniss");
    }

    @Override
    public void onAccessibilityEvent(AccessibilityEvent ev) {
        CharSequence cs = ev.getPackageName();
        if (cs == null) return;
        String pkg = cs.toString();
        if (ev.getEventType() == AccessibilityEvent.TYPE_WINDOW_STATE_CHANGED && !ignoredFront(pkg)) {
            Puppet.front = pkg;
            Puppet.frontAt = System.currentTimeMillis();
        }
        if (!PuppetRules.readable(pkg)) return; // every other app's window: its package name and nothing else
        if (Puppet.expecting() == null && queue == null) return;
        if (queue != null && PuppetRules.isSettings(pkg)) screenSeen = true;
        main.removeCallbacks(tick);
        main.postDelayed(tick, 200);
    }

    private final Runnable tick = this::process;

    // ---- reading a window ----

    private static final class Snap {
        final String pkg;
        final List<String> texts = new ArrayList<>();
        final List<AccessibilityNodeInfo> textNodes = new ArrayList<>();
        final List<String> btnTexts = new ArrayList<>();
        final List<String> btnIds = new ArrayList<>();
        final List<AccessibilityNodeInfo> btnNodes = new ArrayList<>();
        final List<Boolean> checkable = new ArrayList<>();
        final List<Boolean> checked = new ArrayList<>();
        final List<AccessibilityNodeInfo> checkNodes = new ArrayList<>();
        int count;

        Snap(String pkg) {
            this.pkg = pkg;
        }

        void read(AccessibilityNodeInfo n, int depth) {
            if (n == null || count > 700 || depth > 40) return;
            count++;
            CharSequence t = n.getText() != null ? n.getText() : n.getContentDescription();
            String text = t == null ? "" : t.toString().trim();
            CharSequence cls = n.getClassName();
            String c = cls == null ? "" : cls.toString();
            if (!text.isEmpty()) {
                texts.add(text);
                textNodes.add(n);
            }
            if (c.endsWith("Button") || (n.isClickable() && !text.isEmpty() && !n.isCheckable())) {
                btnTexts.add(text);
                String id = n.getViewIdResourceName();
                btnIds.add(id == null ? "" : id);
                btnNodes.add(n);
            }
            if (n.isCheckable()) {
                checkable.add(true);
                checked.add(n.isChecked());
                checkNodes.add(n);
            }
            for (int i = 0; i < n.getChildCount(); i++) read(n.getChild(i), depth + 1);
        }
    }

    private static boolean click(AccessibilityNodeInfo n) {
        AccessibilityNodeInfo t = n;
        for (int i = 0; t != null && !t.isClickable() && i < 6; i++) t = t.getParent();
        if (t == null) return false;
        t.performAction(AccessibilityNodeInfo.ACTION_FOCUS);
        return t.performAction(AccessibilityNodeInfo.ACTION_CLICK);
    }

    private void process() {
        AccessibilityNodeInfo root = getRootInActiveWindow();
        if (root == null || root.getPackageName() == null) return;
        String pkg = root.getPackageName().toString();
        if (!PuppetRules.readable(pkg)) return;
        Snap s = new Snap(pkg);
        s.read(root, 0);

        PuppetRules.Expect e = Puppet.expecting();
        if (e != null && PuppetRules.isInstaller(pkg)) {
            String sig = pkg + "|" + s.texts + "|" + s.btnTexts;
            if (!sig.equals(lastLogged)) { // what the system is asking, so a dialog we do not know shows up in the log
                lastLogged = sig;
                Puppet.line("window " + pkg + " texts=" + s.texts + " buttons=" + s.btnTexts + " ids=" + s.btnIds);
            }
            int i = PuppetRules.pickButton(e, System.currentTimeMillis(), pkg, s.texts, s.btnTexts, s.btnIds);
            if (i >= 0) {
                boolean ok = click(s.btnNodes.get(i));
                Puppet.line("pressed \"" + s.btnTexts.get(i) + "\" for " + e.kind + " of " + e.pkg + ": " + (ok ? "done" : "the click did not go through"));
            }
            return;
        }
        if (queue != null && PuppetRules.isSettings(pkg)) grantStep(s);
    }

    // ---- switching on the app's own accesses ----

    private void begin(Context c, List<String> keys) {
        queue = new ArrayList<>();
        for (String k : keys) {
            Accesses.Access a = Accesses.byKey(c, k);
            if (a != null && a.puppetable && !a.granted.test(c)) queue.add(a);
        }
        report.clear();
        qi = -1;
        Puppet.line("granting " + queue.size() + " accesses by itself");
        next();
    }

    private void next() {
        qi++;
        stage = 0;
        screenSeen = false;
        if (queue == null || qi >= queue.size()) {
            finishRun();
            return;
        }
        Accesses.Access a = queue.get(qi);
        attempts = SettingsMap.attempts(this, a);
        attemptNo = -1;
        taskStart = System.currentTimeMillis();
        Puppet.line("opening settings for " + a.name);
        openNextAttempt();
    }

    private void openNextAttempt() {
        if (queue == null) return;
        attemptNo++;
        if (attemptNo >= attempts.size()) {
            endTask("no screen to open", false);
            return;
        }
        SettingsMap.Attempt at = attempts.get(attemptNo);
        screenSeen = false;
        attemptAt = System.currentTimeMillis();
        try {
            startActivity(SettingsMap.newTask(at.intent));
            Puppet.line("  tried " + at.how);
        } catch (Exception ex) {
            Puppet.line("  " + at.how + " would not open: " + ex);
            main.post(this::openNextAttempt);
            return;
        }
        main.postDelayed(this::checkOpened, SCREEN_OPEN_MS);
    }

    /** A screen that opens shows up as a settings window; one that does not gets the next way. */
    private void checkOpened() {
        if (queue == null || qi >= queue.size()) return;
        if (!screenSeen && System.currentTimeMillis() - attemptAt >= SCREEN_OPEN_MS) {
            Puppet.line("  nothing appeared, trying another way");
            openNextAttempt();
        }
    }

    private void grantStep(Snap s) {
        Accesses.Access a = queue.get(qi);
        long now = System.currentTimeMillis();
        if (a.granted.test(this)) {
            endTask("on", true);
            return;
        }
        if (now - taskStart > STEP_TIMEOUT_MS) {
            endTask("timed out after " + STEP_TIMEOUT_MS / 1000 + " s", false);
            return;
        }
        if (a.key.equals("battery")) {
            int c = PuppetRules.pickUnrestricted(s.texts);
            if (c >= 0) {
                Puppet.line("  choosing \"" + s.texts.get(c) + "\"");
                click(s.textNodes.get(c));
                stage = 3;
                return;
            }
        }
        if (stage == 2 && now - clickedAt > 3_000L) stage = 1; // it did not take: look again
        int row = PuppetRules.pickRow(s.texts, appLabel);
        if (row >= 0 && stage == 0) {
            AccessibilityNodeInfo rowNode = s.textNodes.get(row);
            AccessibilityNodeInfo target = rowNode;
            for (int i = 0; target != null && !target.isClickable() && i < 6; i++) target = target.getParent();
            AccessibilityNodeInfo sw = target == null ? null : firstCheckable(target, 0);
            if (sw != null && sw.isChecked()) {
                endTask("already on", true);
                return;
            }
            Puppet.line("  pressing the row for " + appLabel + (sw != null ? " (its switch)" : " (to open its page)"));
            click(sw != null ? sw : rowNode);
            clickedAt = now;
            stage = sw != null ? 2 : 1;
            return;
        }
        int off = PuppetRules.pickSwitchOff(s.checkable, s.checked);
        if (off >= 0 && stage != 2) {
            Puppet.line("  switching on a switch on this screen");
            click(s.checkNodes.get(off));
            clickedAt = now;
            stage = 2;
        }
    }

    private static AccessibilityNodeInfo firstCheckable(AccessibilityNodeInfo n, int depth) {
        if (n == null || depth > 8) return null;
        if (n.isCheckable()) return n;
        for (int i = 0; i < n.getChildCount(); i++) {
            AccessibilityNodeInfo f = firstCheckable(n.getChild(i), depth + 1);
            if (f != null) return f;
        }
        return null;
    }

    private void endTask(String result, boolean ok) {
        Accesses.Access a = queue.get(qi);
        Puppet.line(a.name + ": " + result);
        report.add((ok ? "✓ " : "✗ ") + a.name + (ok ? "" : " (" + result + ")"));
        // back out of the screens that were opened: the list, and the page opened from it
        performGlobalAction(GLOBAL_ACTION_BACK);
        if (stage >= 1) main.postDelayed(() -> performGlobalAction(GLOBAL_ACTION_BACK), 400);
        main.postDelayed(this::next, 1200);
    }

    private void finishRun() {
        StringBuilder b = new StringBuilder();
        for (String r : report) b.append(r).append('\n');
        new Prefs(this).put("grant_report", b.toString().trim());
        Puppet.line("finished granting:\n" + b);
        queue = null;
        Intent back = new Intent(this, MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_REORDER_TO_FRONT);
        try {
            startActivity(back);
        } catch (Exception ignored) {
            // the person can come back by hand
        }
    }
}
