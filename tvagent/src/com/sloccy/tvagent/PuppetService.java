package com.sloccy.tvagent;

import android.accessibilityservice.AccessibilityService;
import android.accessibilityservice.AccessibilityServiceInfo;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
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
 * Nothing in here may throw: an exception inside an accessibility service is one of the ways Android
 * drops it, so every entry point catches and writes what happened to the service's history.
 */
public final class PuppetService extends AccessibilityService {
    private static PuppetService instance;
    private static final long STEP_TIMEOUT_MS = 20_000L; // a way of reaching a setting is given up on when nothing has moved for this long
    private static final long SCREEN_OPEN_MS = 3_000L;

    private final Handler main = new Handler(Looper.getMainLooper());
    private BroadcastReceiver screenOn;
    private long lastWakeCheck;
    private static final long WAKE_GAP_MS = 10 * 60_000L;
    private boolean deepNow = true; // what the system was last told; the XML starts quiet, applyInfo() corrects it once connected
    private String lastLogged = "";
    private long lastEventLog;

    // the run of grants
    private static volatile boolean granting;
    private boolean thenApp;
    private int resumed;           // how often this run was cut off by a restart of the app
    private List<Accesses.Access> queue;
    private int qi;
    private long taskStart;
    private int stage;             // 0 = looking for our row, 1 = on our own page, 2 = pressed a switch, 3 = made a choice
    private boolean inList;        // the switch that was pressed is in our row of a list, not on a page of our own
    private int presses;
    private int navStep;
    private int scrolls;
    private int attemptNo;
    private List<SettingsMap.Attempt> attempts;
    private long attemptAt;
    private long clickedAt;
    private boolean screenSeen;
    private boolean ended;         // the current access is dealt with; more events from its screen are not about the next one
    private long progressAt;       // when something last moved
    private String lastList = "";  // what the list showed then
    private final List<String> report = new ArrayList<>();
    private String appLabel = "TV Patcher";

    @Override
    public void onCreate() {
        super.onCreate();
        granting = false; // whatever an earlier instance was doing ended with it
        Puppet.init(this);
        Puppet.line("service created");
    }

    @Override
    protected void onServiceConnected() {
        try {
            instance = this;
            Puppet.connected = true;
            Puppet.line("service connected (restricted settings: " + DeviceFacts.restrictedSettings(this) + ")");
            appLabel = getPackageManager().getApplicationLabel(getApplicationInfo()).toString();
            applyInfo();
            listenForScreenOn();
            new Prefs(this).remove("puppet_refused");
            if (resume()) return;
            if (MainActivity.settingUp) { // somebody is setting the app up and has just switched this on: do the rest for them
                main.postDelayed(() -> grant(this, Accesses.missing(this)), 1_000L);
            }
        } catch (Throwable t) {
            Puppet.line("onServiceConnected failed: " + t);
        }
    }

    /**
     * Goes on with a run of grants that ended with the process: Android 11 restarts an app the moment it may install apps.
     * Only shortly after, and only so many times, so an access that keeps ending the process cannot go round for ever.
     */
    private boolean resume() {
        Prefs prefs = new Prefs(this);
        String[] was = prefs.get("grant_left").split("\\|"); // when, how often resumed, open the app at the end, the accesses
        prefs.remove("grant_left");
        if (was.length != 4) return false;
        long ago = System.currentTimeMillis() - Long.parseLong(was[0]);
        int times = Integer.parseInt(was[1]) + 1;
        if (ago < 0 || ago > 60_000L || times > 3) return false;
        List<String> left = new ArrayList<>(java.util.Arrays.asList(was[3].split(" ")));
        Puppet.line("Android restarted the app while it was granting; going on with " + left);
        granting = true;
        main.postDelayed(() -> {
            try {
                thenApp = was[2].equals("1");
                resumed = times;
                begin(this, left);
            } catch (Throwable t) {
                granting = false;
                Puppet.line("could not go on: " + t);
            }
        }, 1_000L);
        return true;
    }

    /**
     * The TV just turned on: look for updates, at most every ten minutes. This receiver can only be registered at run time,
     * and this service is the one thing that stays resident anyway, so it lives here and nothing else runs in between checks.
     */
    private void listenForScreenOn() {
        if (screenOn != null) return;
        screenOn = new BroadcastReceiver() {
            @Override
            public void onReceive(Context c, Intent in) {
                try {
                    Prefs p = new Prefs(c);
                    long now = System.currentTimeMillis();
                    if (Waker.active || !p.paired() || now - lastWakeCheck < WAKE_GAP_MS) return; // our own wake is already inside a check
                    lastWakeCheck = now;
                    Scheduler.now(c, Scheduler.NOW, 0); // the job scheduler runs it off the main thread, and the same way as every other check
                } catch (Throwable t) {
                    Puppet.line("screen-on check failed: " + t);
                }
            }
        };
        IntentFilter f = new IntentFilter(Intent.ACTION_SCREEN_ON);
        if (android.os.Build.VERSION.SDK_INT >= 33) Newer.registerNotExported(this, screenOn, f);
        else registerReceiver(screenOn, f);
    }

    private void stopListeningForScreenOn() {
        if (screenOn == null) return;
        try {
            unregisterReceiver(screenOn);
        } catch (Exception ignored) {
            // already gone
        }
        screenOn = null;
    }

    @Override
    public boolean onUnbind(Intent i) {
        stopListeningForScreenOn();
        instance = null;
        Puppet.connected = false;
        Puppet.line("service unbound by Android");
        return super.onUnbind(i);
    }

    @Override
    public void onDestroy() {
        stopListeningForScreenOn();
        instance = null;
        Puppet.connected = false;
        Puppet.line("service destroyed");
        super.onDestroy();
    }

    @Override
    public void onInterrupt() {
        // nothing to stop: every step is a single click
    }

    /**
     * Re-reads what the service needs to hear, after a delay. Idle, it only needs to know which app came to the front
     * (window changes); every UI change of every app would wake this process for nothing. While an install or a grant
     * run is under way it also hears content changes, because that is how it sees a dialog's buttons appear.
     */
    static void listen(long delayMs) {
        PuppetService s = instance;
        if (s == null) return;
        s.main.postDelayed(s::applyInfo, delayMs);
    }

    private void applyInfo() {
        try {
            boolean deep = Puppet.expecting() != null || queue != null;
            if (deep == deepNow) {
                PuppetRules.Expect e = Puppet.expecting();
                if (deep && e != null && queue == null) { // look again when the expectation runs out
                    main.postDelayed(this::applyInfo, Math.max(1000L, e.until - System.currentTimeMillis() + 10_000L));
                }
                return;
            }
            AccessibilityServiceInfo i = getServiceInfo();
            if (i == null) return;
            if (deep) {
                i.eventTypes = AccessibilityEvent.TYPE_WINDOW_STATE_CHANGED | AccessibilityEvent.TYPE_WINDOW_CONTENT_CHANGED;
                i.flags = AccessibilityServiceInfo.FLAG_REPORT_VIEW_IDS | AccessibilityServiceInfo.FLAG_RETRIEVE_INTERACTIVE_WINDOWS
                        | AccessibilityServiceInfo.FLAG_INCLUDE_NOT_IMPORTANT_VIEWS;
                i.notificationTimeout = 150;
            } else {
                i.eventTypes = AccessibilityEvent.TYPE_WINDOW_STATE_CHANGED;
                i.flags = 0;
                i.notificationTimeout = 500;
            }
            setServiceInfo(i);
            deepNow = deep;
            PuppetRules.Expect e = Puppet.expecting();
            if (deep && queue == null && e != null) main.postDelayed(this::applyInfo, Math.max(1000L, e.until - System.currentTimeMillis() + 10_000L));
        } catch (Throwable t) {
            Puppet.line("could not change what it listens to: " + t);
        }
    }

    static boolean home() {
        PuppetService s = instance;
        return s != null && s.performGlobalAction(GLOBAL_ACTION_HOME);
    }

    static boolean sleepDevice() {
        PuppetService s = instance;
        return s != null && s.performGlobalAction(GLOBAL_ACTION_LOCK_SCREEN);
    }

    /** Starts switching on every access in keys that is off, and opens the app again at the end. Called from the app's screen. */
    static boolean grant(Context c, List<String> keys) {
        return grant(c, keys, true);
    }

    static boolean granting() {
        return granting;
    }

    static boolean grant(Context c, List<String> keys, boolean thenApp) {
        PuppetService s = instance;
        if (s == null || granting) return false;
        granting = true;
        s.main.post(() -> {
            try {
                s.thenApp = thenApp;
                s.resumed = 0;
                s.begin(c, keys);
            } catch (Throwable t) {
                granting = false;
                Puppet.line("could not start: " + t);
            }
        });
        return true;
    }

    // ---- events ----

    private static boolean ignoredFront(String pkg) {
        return pkg.equals("android") || pkg.equals("com.android.systemui") || pkg.contains("inputmethod")
                || pkg.equals("com.google.android.tv.remote.service") || pkg.equals("com.google.android.katniss")
                || pkg.equals("com.google.android.tvrecommendations");
    }

    /**
     * The app in front at this moment: the package of the active window, and nothing else of it. The last window event is only
     * the second choice. Helpers without a screen send such events too (the home screen's recommendations do after a restart),
     * the home screen sends none afterwards, and an idle TV then counted as watched until someone opened another app.
     */
    static String frontNow() {
        PuppetService s = instance;
        if (s != null) {
            try {
                AccessibilityNodeInfo root = s.getRootInActiveWindow();
                CharSequence pkg = root == null ? null : root.getPackageName();
                if (pkg != null && !ignoredFront(pkg.toString())) return pkg.toString();
            } catch (RuntimeException e) {
                // the service is being switched off: what it saw last will do
            }
        }
        return Puppet.front;
    }

    @Override
    public void onAccessibilityEvent(AccessibilityEvent ev) {
        try {
            CharSequence cs = ev.getPackageName();
            if (cs == null) return;
            String pkg = cs.toString();
            if (ev.getEventType() == AccessibilityEvent.TYPE_WINDOW_STATE_CHANGED && !ignoredFront(pkg)) {
                if (PuppetRules.isSettings(Puppet.front) && !PuppetRules.isSettings(pkg) && queue == null) Accesses.noteChange(this, new Prefs(this));
                Puppet.front = pkg;
                Puppet.frontAt = System.currentTimeMillis();
            }
            if (!PuppetRules.readable(pkg)) return; // every other app's window: its package name and nothing else
            if (Puppet.expecting() == null && queue == null) return;
            if (PuppetRules.isInstaller(pkg) && System.currentTimeMillis() - lastEventLog > 2000) {
                lastEventLog = System.currentTimeMillis();
                Puppet.line("event " + AccessibilityEvent.eventTypeToString(ev.getEventType()) + " from " + pkg);
            }
            if (queue != null && PuppetRules.isSettings(pkg)) screenSeen = true;
            main.removeCallbacks(tick);
            main.postDelayed(tick, 200);
        } catch (Throwable t) {
            Puppet.line("event failed: " + t);
        }
    }

    private final Runnable tick = () -> {
        try {
            process();
        } catch (Throwable t) {
            Puppet.line("step failed: " + t);
        }
    };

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
        AccessibilityNodeInfo scrollable;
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
            else if (n.isClickable() && text.isEmpty() && !n.isCheckable()) {
                // a row whose label is a child text view (Android TV's own uninstall screen: "OK" and "Cancel" are rows like this)
                String inner = firstText(n, 0);
                if (!inner.isEmpty()) {
                    btnTexts.add(inner);
                    btnIds.add("");
                    btnNodes.add(n);
                }
            }
            if (n.isCheckable()) {
                checkable.add(true);
                checked.add(n.isChecked());
                checkNodes.add(n);
            }
            if (scrollable == null && n.isScrollable()) scrollable = n;
            for (int i = 0; i < n.getChildCount(); i++) read(n.getChild(i), depth + 1);
        }
    }

    /** The first text found under a node (not the node's own), or "". */
    private static String firstText(AccessibilityNodeInfo n, int depth) {
        if (n == null || depth > 4) return "";
        for (int i = 0; i < n.getChildCount(); i++) {
            AccessibilityNodeInfo c = n.getChild(i);
            if (c == null) continue;
            CharSequence t = c.getText() != null ? c.getText() : c.getContentDescription();
            if (t != null && !t.toString().trim().isEmpty()) return t.toString().trim();
            String deeper = firstText(c, depth + 1);
            if (!deeper.isEmpty()) return deeper;
        }
        return "";
    }

    private static boolean click(AccessibilityNodeInfo n) {
        AccessibilityNodeInfo t = n;
        for (int i = 0; t != null && !t.isClickable() && i < 6; i++) t = t.getParent();
        if (t == null) return false;
        t.performAction(AccessibilityNodeInfo.ACTION_FOCUS);
        return t.performAction(AccessibilityNodeInfo.ACTION_CLICK);
    }

    /**
     * Presses a row the way a TV list wants it: focus it, click it, and if the setting has not changed a moment later press
     * OK on it (Android 13+), which is what a remote does. Only done while the setting is still off, so it can never flip it back.
     */
    private void press(AccessibilityNodeInfo n) {
        AccessibilityNodeInfo t = n;
        for (int i = 0; t != null && !t.isClickable() && i < 6; i++) t = t.getParent();
        final AccessibilityNodeInfo target = t != null ? t : n;
        final int task = qi;
        target.performAction(AccessibilityNodeInfo.ACTION_FOCUS);
        main.postDelayed(() -> {
            try {
                boolean ok = target.performAction(AccessibilityNodeInfo.ACTION_CLICK);
                Puppet.line("  clicked the row: " + ok);
            } catch (Throwable e) {
                Puppet.line("  click failed: " + e);
            }
        }, 300);
        main.postDelayed(() -> {
            try {
                if (queue != null && !ended && qi == task && qi < queue.size() && !queue.get(qi).granted.test(this)
                        && android.os.Build.VERSION.SDK_INT >= 33) {
                    Puppet.line("  not changed yet: pressing OK on the focused row");
                    Newer.pressOk(this);
                }
            } catch (Throwable e) {
                Puppet.line("  OK press failed: " + e);
            }
        }, 1800);
    }

    private void process() {
        AccessibilityNodeInfo root = getRootInActiveWindow();
        if (root == null || root.getPackageName() == null) {
            if (Puppet.expecting() != null) Puppet.line("an event came but Android gave no window to read");
            return;
        }
        String pkg = root.getPackageName().toString();
        if (!PuppetRules.readable(pkg)) {
            if (Puppet.expecting() != null) Puppet.line("the window in front is " + pkg + ", which is not an installer or settings window");
            return;
        }
        Snap s = new Snap(pkg);
        s.read(root, 0);
        if (Puppet.expecting() != null && PuppetRules.isInstaller(pkg) && s.texts.isEmpty()) {
            Puppet.line("read " + pkg + " but it showed no text (" + s.count + " nodes): Android may be withholding its contents");
        }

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
                if (ok) new Prefs(this).putLong("puppet_pressed_at", System.currentTimeMillis()); // proof that background confirmations work
            } else {
                Puppet.line("no button to press: window names the app = " + PuppetRules.namesApp(e, s.texts) + " (expecting \"" + e.label + "\" / " + e.pkg + ")");
            }
            return;
        }
        if (queue != null && PuppetRules.isSettings(pkg)) grantStep(s);
    }

    // ---- switching on the app's own accesses ----

    private void begin(Context c, List<String> keys) {
        queue = new ArrayList<>();
        report.clear();
        for (String k : keys) {
            Accesses.Access a = Accesses.byKey(c, k);
            if (a == null || !a.puppetable) continue;
            if (!a.granted.test(c)) queue.add(a);
            else if (resumed > 0) report.add("✓ " + a.name); // the one that restarted the app
        }
        qi = -1;
        applyInfo();
        Puppet.line("granting " + queue.size() + " accesses by itself");
        next();
    }

    private void next() {
        qi++;
        stage = 0;
        navStep = 0;
        scrolls = 0;
        screenSeen = false;
        ended = false;
        if (queue == null || qi >= queue.size()) {
            finishRun();
            return;
        }
        Accesses.Access a = queue.get(qi);
        attempts = SettingsMap.attempts(this, a, true);
        attemptNo = -1;
        taskStart = System.currentTimeMillis();
        StringBuilder left = new StringBuilder();
        for (int i = qi; i < queue.size(); i++) left.append(i > qi ? " " : "").append(queue.get(i).key);
        new Prefs(this).putNow("grant_left", taskStart + "|" + resumed + "|" + (thenApp ? 1 : 0) + "|" + left);
        Puppet.line("opening settings for " + a.name);
        openNextAttempt();
    }

    private void openNextAttempt() {
        if (queue == null) return;
        attemptNo++;
        presses = 0;
        inList = false;
        navStep = 0;
        stage = 0;
        scrolls = 0;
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
        progressAt = attemptAt;
        watch(qi, attemptNo);
    }

    /** Gives up on a way that stopped getting anywhere, so a screen that goes nowhere cannot hold things up. */
    private void watch(int task, int attempt) {
        main.postDelayed(() -> {
            try {
                if (queue == null || ended || qi != task || attemptNo != attempt) return;
                if (queue.get(qi).granted.test(this)) {
                    endTask("on", true); // switched on, and the screen said nothing more
                } else if (System.currentTimeMillis() - progressAt < STEP_TIMEOUT_MS) {
                    watch(task, attempt);
                    process(); // a press that did nothing makes no event either, so look again without one
                } else {
                    Puppet.line("  nothing has moved for " + STEP_TIMEOUT_MS / 1000 + " s, trying another way");
                    openNextAttempt();
                }
            } catch (Throwable t) {
                Puppet.line("watchdog failed: " + t);
            }
        }, 3_000L);
    }

    /** A screen that opens shows up as a settings window; one that does not gets the next way. */
    private void checkOpened() {
        try {
            if (queue == null || ended || qi >= queue.size()) return;
            if (!screenSeen && System.currentTimeMillis() - attemptAt >= SCREEN_OPEN_MS) {
                Puppet.line("  nothing appeared, trying another way");
                openNextAttempt();
            }
        } catch (Throwable t) {
            Puppet.line("check failed: " + t);
        }
    }

    private void grantStep(Snap s) {
        if (ended || attemptNo >= attempts.size()) return;
        Accesses.Access a = queue.get(qi);
        long now = System.currentTimeMillis();
        if (a.granted.test(this)) {
            endTask("on", true);
            return;
        }
        SettingsMap.Attempt at = attempts.get(attemptNo);
        // clicking through the menus: Apps, Special app access, this access's entry
        if (at.nav != null && navStep < at.nav.length) {
            int i = PuppetRules.pickLabel(s.texts, at.nav[navStep]);
            if (i >= 0) {
                Puppet.line("  menu: \"" + s.texts.get(i) + "\"");
                click(s.textNodes.get(i));
                navStep++;
                scrolls = 0;
                progressAt = now;
            } else if (scrolls < 160) { // further down the list
                scrolls++;
                moveDown(s);
            }
            return;
        }
        if (a.key.equals("battery")) {
            int c = PuppetRules.pickUnrestricted(s.texts);
            if (c >= 0) {
                Puppet.line("  choosing \"" + s.texts.get(c) + "\"");
                press(s.textNodes.get(c));
                stage = 3;
                return;
            }
        }
        if (stage == 2 && now - clickedAt > 3_000L) stage = inList ? 0 : 1; // it did not take: look again
        // The battery list says nothing certain: on means "may be put to sleep" on Android 14 and "may not" on 11. Only Android's own
        // answer (granted, above) counts there.
        boolean wrong = a.key.equals("battery");
        int row = PuppetRules.pickRow(s.texts, appLabel);
        if (row >= 0 && stage == 0) {
            AccessibilityNodeInfo rowNode = s.textNodes.get(row);
            AccessibilityNodeInfo target = rowNode;
            for (int i = 0; target != null && !target.isClickable() && i < 6; i++) target = target.getParent();
            AccessibilityNodeInfo sw = target == null ? null : firstCheckable(target, 0);
            if (sw != null && sw.isChecked() && !wrong) {
                endTask("already on", true);
                return;
            }
            if (presses++ >= 3) return; // it does nothing here; the watchdog goes on to another way
            // press the row itself, not a switch inside it: on a TV the row is what takes the click
            Puppet.line("  pressing the row for " + appLabel);
            press(target != null ? target : rowNode);
            clickedAt = progressAt = now;
            inList = sw != null;
            stage = inList ? 2 : 1;
            return;
        }
        if (row < 0 && stage == 0 && scrolls < 160) { // our app is further down the list
            scrolls++;
            moveDown(s);
            return;
        }
        // On a page for this app alone (opened from its row, or by a screen made for one app) a lone switch is ours to flip.
        // Never on a list of apps: the first switch there belongs to some other app.
        boolean onOurPage = stage == 1 || s.checkable.size() == 1;
        int off = onOurPage ? PuppetRules.pickSwitch(s.checkable, s.checked, wrong) : -1;
        if (off >= 0 && stage != 2 && presses++ < 4) {
            inList = false;
            Puppet.line("  pressing the switch on this page");
            press(s.checkNodes.get(off));
            clickedAt = progressAt = now;
            stage = 2;
        }
    }

    /**
     * One step down a list. A TV's lists move with the D-pad, and the accessibility "scroll" command often does nothing on
     * them, so press down (Android 13+); the scroll command is the fallback.
     */
    private void moveDown(Snap s) {
        String list = s.texts.toString();
        if (!list.equals(lastList)) progressAt = System.currentTimeMillis();
        lastList = list;
        if (android.os.Build.VERSION.SDK_INT >= 33) {
            // fewer than a screenful, so no row goes by unseen
            for (int i = 0; i < 5; i++) main.postDelayed(() -> Newer.pressDown(this), i * 60L);
        } else if (s.scrollable != null) {
            s.scrollable.performAction(AccessibilityNodeInfo.ACTION_SCROLL_FORWARD);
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
        if (ended) return;
        ended = true;
        Accesses.Access a = queue.get(qi);
        Puppet.line(a.name + ": " + result);
        report.add((ok ? "✓ " : "✗ ") + a.name + (ok ? "" : " (" + result + ")"));
        backOut(8);
    }

    /** Leaves the settings screens that were opened, and only those: one press too many would land on what was there before. */
    private void backOut(int most) {
        AccessibilityNodeInfo root = getRootInActiveWindow();
        boolean unknown = root == null || root.getPackageName() == null; // between two screens
        if (most > 0 && (unknown || PuppetRules.isSettings(root.getPackageName().toString()))) {
            if (!unknown) performGlobalAction(GLOBAL_ACTION_BACK);
            main.postDelayed(() -> backOut(most - 1), 500L);
            return;
        }
        main.postDelayed(this::next, 500L);
    }

    private void finishRun() {
        StringBuilder b = new StringBuilder();
        for (String r : report) b.append(r).append('\n');
        Prefs prefs = new Prefs(this);
        prefs.put("grant_report", b.toString().trim());
        prefs.remove("grant_left");
        Accesses.remember(this, prefs);
        Puppet.line("finished granting:\n" + b);
        queue = null;
        granting = false;
        listen(10_000L);
        // what was waiting for this can go on, and so can a check that ended with the process
        if (prefs.paired() && (thenApp || resumed > 0)) Scheduler.now(this, Scheduler.NOW, 0);
        if (!thenApp) return;
        Intent back = new Intent(this, MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_REORDER_TO_FRONT);
        try {
            startActivity(back);
        } catch (Exception ignored) {
            // the person can come back by hand
        }
    }
}
