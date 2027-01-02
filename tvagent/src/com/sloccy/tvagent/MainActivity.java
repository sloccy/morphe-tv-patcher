package com.sloccy.tvagent;

import android.app.Activity;
import android.content.Intent;
import android.graphics.Color;
import android.graphics.Typeface;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.os.SystemClock;
import android.provider.Settings;
import android.text.InputType;
import android.view.Gravity;
import android.view.KeyEvent;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONArray;
import org.json.JSONObject;

import java.text.DateFormat;
import java.util.ArrayList;
import java.util.Date;
import java.util.List;
import java.util.function.Supplier;

/**
 * The screens on the TV, built from plain views and driven with the D-pad: a setup wizard
 * (permission, server, pairing), then the status page, settings and logs.
 *
 * A screen is built once. Anything that changes while it is showing (a check running, a result
 * arriving) updates the views already on screen, so focus and scroll position are never lost.
 */
public final class MainActivity extends Activity {
    private enum Screen { PERMISSION, SERVER, PAIR, HOME, SETTINGS, LOGS, TELEGRAM, ACCESS }

    private final Handler ui = new Handler(Looper.getMainLooper());
    private Prefs prefs;
    private AgentLog log;
    private Screen screen = Screen.HOME;
    /** The first setup screen sent somebody to Android's settings: once the service is on, it does the rest and comes back. */
    static volatile boolean settingUp;
    private LinearLayout page;
    private Discovery discovery;
    private final List<String> servers = new ArrayList<>();
    private LinearLayout serverList;
    private EditText serverField;
    private TextView serverResult;
    private boolean pairing;

    // what the home screen keeps hold of, so a refresh can change it in place
    private TextView homeMain;
    private TextView homeSub;
    private TextView homeNext;
    private LinearLayout homeApps;
    private LinearLayout homePending;
    private TextView homePendingText;
    private Button homeFix;
    private ScrollView leftScroll;     // the status and the buttons; null when the page stacks
    private ScrollView appsScroll;     // the list on the right of the home screen; null when the page stacks
    private final List<Button> homeButtons = new ArrayList<>();
    private Button without;            // "Go on without this switch", while it is offered
    private Button lastLeft;           // the button D-pad left returns to
    private String homeSig = "";
    private String appsSig = "";

    // settings and permission rows whose labels follow the state
    private final List<Runnable> labels = new ArrayList<>();
    private boolean confirmUnpair;

    private final Installer.Launcher launcher = intent -> ui.post(() -> {
        try {
            startActivity(intent);
        } catch (Exception e) {
            toast("Could not show the confirmation: " + e.getMessage());
        }
    });

    private final Runnable tick = new Runnable() {
        @Override public void run() {
            if (screen == Screen.HOME && homeMain != null) {
                refreshHome(false);
                maybeFinish();
            }
            ui.postDelayed(this, 1000);
        }
    };

    @Override
    protected void onCreate(Bundle b) {
        super.onCreate(b);
        prefs = new Prefs(this);
        log = new AgentLog(this);
        log.hide(prefs.token());
        log.hide(prefs.telegramToken());
        if (prefs.paired()) {
            Scheduler.schedule(this, prefs);
            if (b == null) prefs.remove("finish_at"); // opened by a person: ask now what is waiting
            showHome();
        } else {
            showPermission();
        }
    }

    @Override
    protected void onResume() {
        super.onResume();
        checkLaunch();
        refreshLabels(); // a permission may have been granted on the screen we just came back from
        if (screen == Screen.PERMISSION && Accesses.missing(this).isEmpty()) afterPermission();
        settingUp = false;
        ui.postDelayed(tick, 1000);
    }

    @Override
    protected void onPause() {
        super.onPause();
        ui.removeCallbacks(tick);
        settingUp = screen == Screen.PERMISSION && launching != null;
    }

    @Override
    protected void onDestroy() {
        stopDiscovery();
        pairing = false;
        super.onDestroy();
    }

    @SuppressWarnings("deprecation") // the TV remote's Back; the new callback needs Android 13
    @Override
    public void onBackPressed() {
        pairing = false;
        switch (screen) {
            case PAIR: showServer(); return;
            case SERVER: showPermission(); return;
            case TELEGRAM:
            case ACCESS: showSettings(); return;
            case SETTINGS:
            case LOGS: showHome(); return;
            case PERMISSION:
                if (prefs.paired()) {
                    showHome();
                    return;
                }
                break;
            default: break;
        }
        super.onBackPressed();
    }

    // ---- building blocks ----

    private int dp(int v) { return Ui.dp(this, v); }

    /** Starts a screen: the dark background, a centred column, and a title block. */
    private void screen(Screen s, String title, String subtitle) {
        screen = s;
        labels.clear();
        homeMain = null;
        appsScroll = null;
        leftScroll = null;
        ScrollView sv = new ScrollView(this);
        sv.setBackgroundColor(Ui.BG);
        sv.setFillViewport(true);
        sv.setVerticalScrollBarEnabled(false);
        Ui.noClip(sv);
        LinearLayout outer = Ui.noClip(new LinearLayout(this));
        outer.setGravity(Gravity.CENTER_HORIZONTAL);
        page = Ui.column(this);
        int width = Math.min(getResources().getDisplayMetrics().widthPixels - dp(96), dp(1180));
        page.setPadding(dp(12), dp(36), dp(12), dp(40));
        outer.addView(page, new LinearLayout.LayoutParams(width, ViewGroup.LayoutParams.WRAP_CONTENT));
        sv.addView(outer, new ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        setContentView(sv);
        page.addView(header(title, subtitle));
        space(24);
    }

    /**
     * A screen that does not scroll as a whole, for the home screen: the page is as tall as the TV,
     * so parts of it (the apps list) can scroll on their own while the rest stays where it is.
     */
    private void fixedScreen(Screen s, String title, String subtitle) {
        screen = s;
        labels.clear();
        homeMain = null;
        LinearLayout root = Ui.noClip(new LinearLayout(this));
        root.setBackgroundColor(Ui.BG);
        root.setGravity(Gravity.CENTER_HORIZONTAL);
        page = Ui.column(this);
        int width = Math.min(getResources().getDisplayMetrics().widthPixels - dp(96), dp(1180));
        page.setPadding(dp(12), dp(36), dp(12), dp(28));
        root.addView(page, new LinearLayout.LayoutParams(width, ViewGroup.LayoutParams.MATCH_PARENT));
        setContentView(root);
        page.addView(header(title, subtitle));
        space(24);
    }

    private View header(String title, String subtitle) {
        LinearLayout head = Ui.row(this);
        TextView mark = Ui.text(this, "↑", 30, Color.WHITE, true);
        mark.setGravity(Gravity.CENTER);
        mark.setBackground(Ui.rect(this, Ui.ACCENT, 14, 0, 0));
        head.addView(mark, new LinearLayout.LayoutParams(dp(56), dp(56)));
        LinearLayout titles = Ui.column(this);
        titles.setPadding(dp(20), 0, 0, 0);
        titles.addView(Ui.text(this, title, 32, Ui.FG, true));
        if (subtitle != null && !subtitle.isEmpty()) titles.addView(Ui.text(this, subtitle, 18, Ui.MUTED, false));
        head.addView(titles);
        return head;
    }

    private TextView text(String s, int sp, int color, boolean bold) {
        TextView t = Ui.text(this, s, sp, color, bold);
        t.setPadding(0, dp(4), 0, dp(4));
        page.addView(t);
        return t;
    }

    private void space(int dp) {
        View v = new View(this);
        page.addView(v, new LinearLayout.LayoutParams(1, dp(dp)));
    }

    private Button button(String label, Runnable r) { return button(label, false, r); }

    private Button button(String label, boolean primary, Runnable r) {
        Button b = Ui.button(this, label, primary, r);
        page.addView(b, Ui.gap(this, 10));
        return b;
    }

    /** A settings button whose label is recomputed from the state after it is pressed. */
    private Button row(Supplier<String> label, Runnable onClick) {
        final Button b = Ui.button(this, label.get(), false, () -> {});
        b.setOnClickListener(v -> {
            onClick.run();
            refreshLabels();
        });
        labels.add(() -> b.setText(label.get()));
        page.addView(b, Ui.gap(this, 10));
        return b;
    }

    private void refreshLabels() {
        for (Runnable r : labels) r.run();
    }

    private EditText field(String hint, String value) {
        EditText e = new EditText(this);
        e.setHint(hint);
        e.setText(value);
        e.setTextSize(22);
        e.setTextColor(Ui.FG);
        e.setHintTextColor(Ui.MUTED);
        e.setSingleLine(true);
        e.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        e.setBackground(Ui.rect(this, Ui.SURFACE_HI, 12, 0, 0));
        e.setPadding(dp(20), dp(14), dp(20), dp(14));
        page.addView(e, Ui.gap(this, 6));
        return e;
    }

    private void toast(String s) { Toast.makeText(this, s, Toast.LENGTH_LONG).show(); }

    private void focusFirst() {
        for (int i = 0; i < page.getChildCount(); i++) {
            View c = page.getChildAt(i);
            if (c.isFocusable()) {
                c.requestFocus();
                return;
            }
        }
    }

    private static String when(long ms) {
        return DateFormat.getDateTimeInstance(DateFormat.SHORT, DateFormat.SHORT).format(new Date(ms));
    }

    // ---- permissions and access ----

    private Accesses.Access launching; // the access whose screen was just opened, until we know it stayed open
    private List<SettingsMap.Attempt> tries;
    private int tryNo;
    private int cameBack;              // how often somebody came back from the accessibility screen with the switch still off
    private long launchedAt;

    /**
     * Opens the Android screen for an access. TV firmware often has a screen for the standard intent
     * that closes the moment it opens, so if the app is back in front within a moment the next way
     * is tried (the other standard screen, then what this TV was found to have, then App info), and
     * the way that worked is remembered.
     */
    private void openAccess(Accesses.Access a) {
        tries = SettingsMap.attempts(this, a);
        if (tries.isEmpty()) {
            toast(a.name + ": this TV has no screen for it.");
            return;
        }
        launching = a;
        String worked = prefs.get("way_" + a.key); // by its name: another version may have other ways, or another order
        int from = 0;
        for (int i = tries.size() - 1; i >= 0; i--) if (tries.get(i).how.equals(worked)) from = i; // the first of that name
        launchFrom(from);
    }

    private void launchFrom(int from) {
        for (int i = from; i < tries.size(); i++) {
            try {
                startActivity(tries.get(i).intent);
                tryNo = i;
                launchedAt = SystemClock.elapsedRealtime();
                log.line("opened " + launching.name + " via " + tries.get(i).how);
                String how = tries.get(i).how;
                if (!launching.path.isEmpty() && (how.startsWith("Settings (") || how.startsWith("the Apps page"))) {
                    String path = launching.path; // read while walking through the menus, so it stays for a while
                    for (int k = 0; k < 4; k++) ui.postDelayed(() -> toast(path), k * 3_500L);
                }
                return;
            } catch (Exception e) {
                log.line("could not open " + launching.name + " via " + tries.get(i).how + ": " + e);
            }
        }
        toast(launching.name + ": none of this TV's screens would open.");
        launching = null;
    }

    private void checkLaunch() {
        if (launching == null) return;
        if (SystemClock.elapsedRealtime() - launchedAt < 800) {
            String how = tries.get(tryNo).how;
            log.line(launching.name + " via " + how + " closed by itself");
            if (tryNo + 1 < tries.size()) {
                toast(launching.name + ": that screen closed by itself, trying another way");
                launchFrom(tryNo + 1);
            } else {
                toast(launching.name + ": this TV has no screen that stays open for it.");
                launching = null;
            }
        } else {
            prefs.put("way_" + launching.key, tries.get(tryNo).how);
            boolean still = launching.key.equals("puppet") && !launching.granted.test(this);
            launching = null;
            if (still && screen == Screen.PERMISSION && !Accesses.refused(this)) {
                cameBack++;
                showPermission();
            }
        }
    }

    private void accessRow(Accesses.Access a) {
        row(() -> a.granted.test(this) ? "✓  " + a.name + "   — " + a.why
                : a.name + "  (off)   — " + a.why + (a.path.isEmpty() ? "" : "\nBy hand: " + a.path), () -> openAccess(a));
        if (a.key.equals("puppet")) puppetHelp();
    }

    /** Why the accessibility service is off, in plain words, and the one thing the app can do about it. */
    private String puppetStatus() {
        if (Puppet.connected) return "Running.";
        if (Accesses.puppetEnabled(this)) return "Switched on in Android's list, but not running yet. Give it a few seconds.";
        if (Accesses.refused(this) && Build.VERSION.SDK_INT >= 33) {
            return "If this switch turns itself off again, Android blocks it for apps installed from a browser or a file. Only a computer can allow it, with ADB: "
                    + "adb shell appops set " + getPackageName() + " ACCESS_RESTRICTED_SETTINGS allow";
        }
        return "Not on." + (prefs.paired() ? " If it turns itself off again, press “Send the debug log” on the Logs screen: it records why." : "");
    }

    private void puppetHelp() {
        final TextView t = text(puppetStatus(), 16, Ui.MUTED, false);
        labels.add(() -> t.setText(puppetStatus()));
    }

    /** The accesses that matter most, shared by the wizard and the settings. */
    private void permissionRows() {
        if (!PuppetRules.silentUpdates(Build.VERSION.SDK_INT)) {
            text("This TV is on Android " + Build.VERSION.RELEASE + ", which asks before every install and update. Switch on "
                    + "“Operate the TV for you” and TV Patcher presses those for you; without it, someone has to press Install.", 17, Ui.WARN, false);
        }
        List<String> keys = new ArrayList<>(java.util.Arrays.asList(Accesses.ESSENTIAL));
        if (Accesses.refused(this)) { // what a person can still do comes first
            keys.remove("puppet");
            keys.remove("overlay");
            keys.add("puppet");
        }
        without = null;
        for (String k : keys) {
            Accesses.Access a = Accesses.byKey(this, k);
            if (a != null) accessRow(a);
            if (k.equals("puppet") && cameBack > 0 && screen == Screen.PERMISSION && !Puppet.connected && !Accesses.refused(this)) {
                without = button("Go on without this switch", () -> {
                    prefs.putInt("puppet_refused", 1);
                    showPermission();
                });
            }
        }
    }

    // ---- every access the app could use ----

    private void showAccess() {
        screen(Screen.ACCESS, "Permissions and access", "Everything TV Patcher can use. Each row opens Android's own screen for it, trying every way this TV has.");
        boolean puppet = Puppet.connected;
        if (puppet) {
            button("Switch everything on by itself", true, () -> {
                List<String> keys = new ArrayList<>();
                for (Accesses.Access a : Accesses.all(this)) if (a.puppetable) keys.add(a.key);
                if (PuppetService.grant(this, keys)) toast("Working through the settings screens. It comes back here when it is done.");
                else toast("Switch on “Operate the TV for you” first.");
            });
        } else {
            text("Switch on “Operate the TV for you” (the first row) and TV Patcher can press the install confirmations and switch on "
                    + "its own settings by itself. It only reads the installer and Settings screens, and only while doing that.", 17, Ui.MUTED, false);
        }
        String report = prefs.get("grant_report");
        if (!report.isEmpty()) text("Last run:\n" + report, 16, Ui.MUTED, false);
        space(6);
        for (Accesses.Access a : Accesses.all(this)) accessRow(a);
        space(6);
        space(8);
        button("Back", true, this::showSettings);
        focusFirst();
    }

    // ---- setup wizard ----

    private void showPermission() {
        screen(Screen.PERMISSION, "Set up TV Patcher", prefs.paired() ? "One switch" : "Step 1 of 3 · One switch");
        if (Accesses.refused(this)) {
            text("TV Patcher works without that switch. Switch on “Install apps” and “Usage access” "
                    + "below. Android then asks you once for each new app" + (PuppetRules.silentUpdates(Build.VERSION.SDK_INT)
                    ? ", and updates come by themselves." : " and for each update. If this TV closes TV Patcher along the way, open it again."), 20, Ui.FG, false);
        } else if (cameBack > 0) {
            text("The switch is still off. If you did switch it on and it went off again by itself, this TV does not allow it: "
                    + "go on without it. Otherwise choose the first button again, then TV Patcher at the end of the list.", 20, Ui.FG, false);
        } else {
            text("Choose the first button, then TV Patcher at the end of the list, and switch it on. TV Patcher switches on the others "
                    + "itself and comes back here. From then on it updates your apps without asking you anything.", 20, Ui.FG, false);
        }
        space(8);
        permissionRows();
        space(8);
        Button next = button(prefs.paired() ? "Done" : "Next", true, this::afterPermission);
        if (Accesses.missing(this).isEmpty()) next.requestFocus();
        else if (without != null && cameBack > 1) without.requestFocus();
        else focusFirst();
    }

    private void afterPermission() {
        if (prefs.paired()) showHome();
        else showServer();
    }

    private void showServer() {
        screen(Screen.SERVER, "Set up TV Patcher", "Step 2 of 3 · Which server?");
        text("TV Patcher servers on your network show up here:", 18, Ui.MUTED, false);
        serverList = Ui.column(this);
        page.addView(serverList);
        space(12);
        text("Or type its address, for example http://192.168.1.20:8093", 18, Ui.MUTED, false);
        serverField = field("http://192.168.1.20:8093", prefs.server());
        serverResult = text("", 18, Ui.MUTED, false);
        Button next = button("Next", true, () -> connect(serverField.getText().toString()));
        button("Back", this::showPermission);
        startDiscovery();
        next.requestFocus(); // not the field: that opens a keyboard over everything
    }

    private void renderServers() {
        if (serverList == null) return;
        serverList.removeAllViews();
        for (String s : servers) {
            serverList.addView(Ui.button(this, "Use " + s, true, () -> {
                serverField.setText(s);
                connect(s);
            }), Ui.gap(this, 10));
        }
        if (!servers.isEmpty() && serverField.getText().length() == 0) serverList.getChildAt(0).requestFocus();
    }

    private void startDiscovery() {
        servers.clear();
        stopDiscovery();
        discovery = new Discovery(this, url -> ui.post(() -> {
            if (!servers.contains(url)) {
                servers.add(url);
                renderServers();
            }
        }));
        discovery.start();
    }

    private void stopDiscovery() {
        if (discovery != null) discovery.stop();
        discovery = null;
    }

    private static String normalize(String s) {
        s = s.trim();
        if (s.isEmpty()) return "";
        if (!s.startsWith("http://") && !s.startsWith("https://")) s = "http://" + s;
        while (s.endsWith("/")) s = s.substring(0, s.length() - 1);
        String rest = s.substring(s.indexOf("//") + 2);
        if (!rest.contains(":") && s.startsWith("http://")) s += ":8093";
        return s;
    }

    /** Goes on to pairing if TV Patcher answers at the address, and says what is wrong if it does not. */
    private void connect(String raw) {
        final String url = normalize(raw);
        if (url.isEmpty()) {
            serverResult.setText("Choose or type the server's address first.");
            serverResult.setTextColor(Ui.BAD);
            return;
        }
        serverResult.setTextColor(Ui.MUTED);
        serverResult.setText("Connecting to " + url + " …");
        new Thread(() -> {
            String msg = null;
            try {
                Http.Reply r = Http.getJson(log, url + "/agent/ping", null);
                JSONObject j = r.ok() ? new JSONObject(r.body) : null;
                if (j == null || !"tv-patcher".equals(j.optString("service"))) {
                    msg = "Something answered (HTTP " + r.code + ") but it is not TV Patcher: " + Http.clip(r.body, 120);
                }
            } catch (Exception e) {
                msg = "Could not connect to " + url + ": " + e + ". Check the address and the port, and that the TV and the server are on the same network.";
            }
            final String m = msg;
            ui.post(() -> {
                if (screen != Screen.SERVER) return; // gone back in the meantime
                if (m != null) {
                    serverResult.setText(m);
                    serverResult.setTextColor(Ui.BAD);
                    return;
                }
                prefs.put("server", url);
                stopDiscovery();
                showPair();
            });
        }).start();
    }

    private void showPair() {
        screen(Screen.PAIR, "Set up TV Patcher", "Step 3 of 3 · Pair this TV with " + prefs.server());
        text("What should this TV be called?", 18, Ui.MUTED, false);
        final EditText name = field("Living room", prefs.get("name").isEmpty() ? DeviceFacts.name(this) : prefs.get("name"));
        space(8);
        final LinearLayout codeCard = Ui.card(this);
        codeCard.setVisibility(View.GONE);
        final TextView code = Ui.text(this, "", 56, Ui.FG, true);
        code.setLetterSpacing(0.15f);
        codeCard.addView(code);
        final TextView hint = Ui.text(this, "", 20, Ui.MUTED, false);
        codeCard.addView(hint);
        page.addView(codeCard, Ui.gap(this, 4));
        final TextView status = text("", 20, Ui.MUTED, false);
        Button start = button("Start pairing", true, () -> startPairing(name.getText().toString().trim(), status, codeCard, code, hint));
        button("Back", () -> {
            pairing = false;
            showServer();
        });
        start.requestFocus();
    }

    private void startPairing(final String name, final TextView status, final View codeCard, final TextView code, final TextView hint) {
        if (pairing) return;
        pairing = true;
        status.setTextColor(Ui.MUTED);
        status.setText("Asking the server…");
        new Thread(() -> {
            try {
                JSONObject body = new JSONObject().put("name", name).put("model", Build.MANUFACTURER + " " + Build.MODEL)
                        .put("abis", new JSONArray(Build.SUPPORTED_ABIS)).put("sdk", Build.VERSION.SDK_INT);
                Http.Reply r = Http.postJson(log, prefs.server() + "/agent/enroll", null, body.toString());
                if (!r.ok()) throw new Exception("the server said " + r.code + ": " + Http.clip(r.body, 200));
                JSONObject j = new JSONObject(r.body);
                final String id = j.getString("id");
                final String secret = j.getString("secret");
                log.hide(secret);
                final String digits = j.getString("code");
                final boolean auto = j.optBoolean("approved");
                ui.post(() -> {
                    if (auto) {
                        status.setTextColor(Ui.GOOD);
                        status.setText("Approved by the server. Finishing…");
                        return;
                    }
                    status.setText("");
                    codeCard.setVisibility(View.VISIBLE);
                    code.setText(digits.substring(0, 3) + " " + digits.substring(3));
                    hint.setText("On the TV Patcher page, find “Waiting TVs”, type this code and press Approve. This screen finishes by itself.");
                });
                long until = System.currentTimeMillis() + 15 * 60_000L;
                while (pairing && System.currentTimeMillis() < until) {
                    Thread.sleep(3000);
                    Http.Reply p = Http.getJson(log, prefs.server() + "/agent/enroll/" + id, null, "X-Enroll-Secret", secret);
                    if (p.code == 404) throw new Exception("the request expired or was dismissed on the page: start it again");
                    if (!p.ok()) continue;
                    JSONObject pj = new JSONObject(p.body);
                    if ("approved".equals(pj.optString("state"))) {
                        prefs.put("token", pj.getString("token"));
                        prefs.put("device_id", pj.optString("device_id"));
                        prefs.put("name", name);
                        JSONObject t = pj.optJSONObject("telegram");
                        if (t != null) {
                            prefs.put("tg_token_server", t.optString("token"));
                            prefs.put("tg_chat_server", t.optString("chat"));
                        }
                        log.hide(prefs.token());
                        log.hide(prefs.telegramToken());
                        prefs.putLong("paired_at", System.currentTimeMillis());
                        log.line("paired as " + prefs.get("device_id"));
                        pairing = false;
                        Scheduler.schedule(this, prefs);
                        Scheduler.now(this, Scheduler.NOW, 0);
                        ui.post(this::showHome);
                        return;
                    }
                }
                if (pairing) throw new Exception("nobody approved it in time: start it again");
            } catch (final Exception e) {
                log.error("pairing", e);
                ui.post(() -> {
                    codeCard.setVisibility(View.GONE);
                    status.setTextColor(Ui.BAD);
                    status.setText("Pairing failed: " + e.getMessage());
                });
            } finally {
                pairing = false;
            }
        }).start();
    }

    // ---- home ----

    private void showHome() {
        String sub = prefs.get("name") + "  ·  " + prefs.server();
        boolean wide = getResources().getConfiguration().screenWidthDp >= 900;
        LinearLayout body;
        if (wide) {
            fixedScreen(Screen.HOME, "TV Patcher", sub);
            body = Ui.row(this);
            body.setGravity(Gravity.TOP);
            page.addView(body, new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        } else {
            screen(Screen.HOME, "TV Patcher", sub);
            body = Ui.column(this);
            page.addView(body);
        }

        LinearLayout left = Ui.column(this);
        if (wide) {
            leftScroll = Ui.noClip(new ScrollView(this)); // a long message must not push the buttons off the screen for good
            leftScroll.setVerticalScrollBarEnabled(false);
            leftScroll.setFocusable(false);
            leftScroll.addView(left, new ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
            body.addView(leftScroll, new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.MATCH_PARENT, 5f));
        } else {
            body.addView(left, new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        }

        LinearLayout status = Ui.card(this);
        status.addView(Ui.sectionTitle(this, "Status"));
        homeMain = Ui.text(this, "", 26, Ui.FG, true);
        homeMain.setPadding(0, dp(8), 0, 0);
        status.addView(homeMain);
        homeSub = Ui.text(this, "", 17, Ui.MUTED, false);
        status.addView(homeSub);
        homeNext = Ui.text(this, "", 17, Ui.MUTED, false);
        status.addView(homeNext);
        left.addView(status);

        homePending = Ui.card(this);
        homePending.setBackground(Ui.rect(this, Color.parseColor("#3A2F17"), 16, 0, 0));
        homePendingText = Ui.text(this, "", 18, Ui.WARN, false);
        homePending.addView(homePendingText);
        homePending.setVisibility(View.GONE);
        left.addView(homePending, Ui.gap(this, 14));

        homeButtons.clear();
        homeFix = Ui.button(this, "", true, () -> {
            if (!PuppetService.grant(this, Accesses.missing(this))) showPermission();
        });
        homeFix.setVisibility(View.GONE);
        Button check = Ui.button(this, "Check now", true, () -> background("manual (Check now)", true, null));
        Button settings = Ui.button(this, "Settings", false, this::showSettings);
        Button logs = Ui.button(this, "Logs", false, this::showLogs);
        for (Button b : new Button[]{homeFix, check, settings, logs}) {
            b.setId(View.generateViewId());
            homeButtons.add(b);
            final Button self = b;
            Ui.focusGrows(b, () -> {
                lastLeft = self; // D-pad left from the list comes back to the button it left from
                pointListAtLeft();
            });
            left.addView(b, Ui.gap(this, b == check || b == homeFix ? 14 : 10));
        }
        lastLeft = check;

        LinearLayout apps = Ui.card(this);
        apps.addView(Ui.sectionTitle(this, "Apps"));
        apps.addView(Ui.text(this, "Press OK on an app to reinstall it.", 15, Ui.MUTED, false));
        homeApps = Ui.column(this);
        apps.addView(homeApps);
        if (wide) {
            // its own scroll view: it scrolls while the buttons stay where they are, and its scrollbar
            // shows only while the list has focus
            appsScroll = Ui.noClip(new ScrollView(this));
            appsScroll.setVerticalScrollBarEnabled(false);
            appsScroll.setScrollbarFadingEnabled(true);
            appsScroll.setFocusable(false); // a scroll view that can take focus is a place the D-pad can get stuck
            appsScroll.addView(apps, new ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
            LinearLayout.LayoutParams rp = new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.MATCH_PARENT, 6f);
            rp.leftMargin = dp(28);
            body.addView(appsScroll, rp);
        } else {
            body.addView(apps, Ui.gap(this, 20));
        }

        homeSig = "";
        appsSig = "";
        refreshHome(true);
        (homeFix.getVisibility() == View.VISIBLE ? homeFix : check).requestFocus();
    }

    /** The button D-pad left should land on: the one the person came from if it is still on screen, else the first that is. */
    private Button leftTarget() {
        if (lastLeft != null && lastLeft.isShown() && lastLeft.isFocusable()) return lastLeft;
        for (Button b : homeButtons) {
            if (b.isShown() && b.isFocusable()) return b;
        }
        return null;
    }

    private boolean inList(View v) {
        for (View p = v; p != null; p = p.getParent() instanceof View ? (View) p.getParent() : null) {
            if (p == appsScroll) return true;
        }
        return false;
    }

    /**
     * The D-pad can never leave a person stuck on the home screen: left from the list always goes to a button that is
     * visible, right from a button goes to the list, and if nothing has focus at all (a list that was rebuilt under
     * it) the first press puts it back on a button.
     */
    @Override
    public boolean dispatchKeyEvent(KeyEvent e) {
        if (screen == Screen.HOME && homeMain != null && e.getAction() == KeyEvent.ACTION_DOWN) {
            int k = e.getKeyCode();
            if (k == KeyEvent.KEYCODE_DPAD_LEFT || k == KeyEvent.KEYCODE_DPAD_RIGHT || k == KeyEvent.KEYCODE_DPAD_UP || k == KeyEvent.KEYCODE_DPAD_DOWN) {
                View f = getCurrentFocus();
                Button target = leftTarget();
                if (f == null || f == appsScroll) {
                    if (target != null) {
                        target.requestFocus();
                        return true;
                    }
                } else if (appsScroll != null && (k == KeyEvent.KEYCODE_DPAD_UP || k == KeyEvent.KEYCODE_DPAD_DOWN) && f instanceof Button && homeButtons.contains(f)) {
                    // up and down stay among the buttons: the nearest thing above the first one is an app, where OK reinstalls it
                    int step = k == KeyEvent.KEYCODE_DPAD_UP ? -1 : 1;
                    int i = homeButtons.indexOf(f) + step;
                    while (i >= 0 && i < homeButtons.size() && !homeButtons.get(i).isShown()) i += step;
                    if (i >= 0 && i < homeButtons.size()) homeButtons.get(i).requestFocus();
                    else if (step < 0 && leftScroll != null) leftScroll.smoothScrollTo(0, 0);
                    return true;
                } else if (k == KeyEvent.KEYCODE_DPAD_LEFT && inList(f) && target != null) {
                    target.requestFocus();
                    return true;
                } else if (k == KeyEvent.KEYCODE_DPAD_RIGHT && !inList(f) && homeApps != null && homeApps.getChildCount() > 0) {
                    for (int i = 0; i < homeApps.getChildCount(); i++) {
                        if (homeApps.getChildAt(i).isFocusable()) {
                            homeApps.getChildAt(i).requestFocus();
                            return true;
                        }
                    }
                }
            }
        }
        return super.dispatchKeyEvent(e);
    }

    /** D-pad right from any button goes into the list; D-pad left from the list goes back to the button it came from. */
    private void pointListAtLeft() {
        if (homeApps == null) return;
        for (int i = 0; i < homeApps.getChildCount(); i++) {
            View r = homeApps.getChildAt(i);
            if (r.isFocusable() && lastLeft != null) r.setNextFocusLeftId(lastLeft.getId());
        }
    }

    private void wireList() {
        View first = null;
        for (int i = 0; i < homeApps.getChildCount(); i++) {
            View r = homeApps.getChildAt(i);
            if (!r.isFocusable()) continue;
            if (r.getId() == View.NO_ID) r.setId(View.generateViewId());
            if (first == null) first = r;
            r.setOnFocusChangeListener((v, focused) -> ui.post(() -> {
                if (appsScroll == null) return;
                boolean f = appsScroll.hasFocus();
                appsScroll.setScrollbarFadingEnabled(!f); // visible and steady while the list has focus
                appsScroll.setVerticalScrollBarEnabled(f);
            }));
        }
        for (Button b : homeButtons) b.setNextFocusRightId(first == null ? View.NO_ID : first.getId());
        pointListAtLeft();
    }

    /** Updates the home screen's views in place. Nothing is rebuilt unless what it shows changed. */
    private void refreshHome(boolean force) {
        if (homeMain == null) return;
        boolean running = Checker.running();
        List<String> off = Accesses.missing(this);
        homeFix.setVisibility(off.isEmpty() ? View.GONE : View.VISIBLE);
        if (!off.isEmpty()) {
            StringBuilder b = new StringBuilder("Switch on: ");
            for (String k : off) b.append(b.length() > 11 ? ", " : "").append(Accesses.byKey(this, k).name);
            homeFix.setText(b);
        }
        String res = prefs.get("last_result");
        long at = prefs.getLong("last_check_at", 0);
        String items = prefs.get("items_json");
        String pend = prefs.get("pending_json");
        String sig = running + "|" + Checker.step() + "|" + res + "|" + at + "|" + items + "|" + pend + "|" + prefs.intervalMinutes();
        if (!force && sig.equals(homeSig)) return;
        homeSig = sig;

        if (running) {
            homeMain.setText("Working…");
            homeMain.setTextColor(Ui.ACCENT);
            homeSub.setText(Checker.step());
        } else if (at == 0) {
            homeMain.setText("Not checked yet");
            homeMain.setTextColor(Ui.MUTED);
            homeSub.setText("The first check runs in a moment, or press Check now.");
        } else if (res.equals("ok")) {
            homeMain.setText("✓  Up to date");
            homeMain.setTextColor(Ui.GOOD);
            homeSub.setText("Checked " + when(at));
        } else {
            homeMain.setText("Needs attention");
            homeMain.setTextColor(Ui.BAD);
            homeSub.setText(res + "\nChecked " + when(at));
        }
        homeNext.setText("Checks every " + prefs.intervalMinutes() + " minutes" + (at == 0 ? "" : ", next about " + when(at + prefs.intervalMinutes() * 60_000L)));

        int n = 0;
        boolean uninstall = false;
        try {
            JSONArray arr = new JSONArray(pend.isEmpty() ? "[]" : pend);
            for (int i = 0; i < arr.length(); i++) {
                String kind = arr.getJSONObject(i).optString("kind");
                uninstall |= kind.equals("uninstall");
                if (kind.equals("confirm") || kind.equals("uninstall")) n++; // the rest is not waiting for an answer
            }
        } catch (Exception ignored) { /* none */ }
        homePending.setVisibility(n > 0 ? View.VISIBLE : View.GONE);
        if (n > 0) {
            homePendingText.setText(n + (n == 1 ? " change is" : " changes are") + " waiting for Android's confirmation. TV Patcher finishes "
                    + (n == 1 ? "it" : "them") + " by itself" + (Puppet.connected || Accesses.refused(this) ? "" : "; switch on “Operate the TV for you” and it can do it in the background")
                    + "." + (uninstall ? " Uninstalling an app means logging in to it again." : ""));
        }

        if (!items.equals(appsSig)) {
            appsSig = items;
            int focusedRow = -1;
            for (int i = 0; i < homeApps.getChildCount(); i++) {
                if (homeApps.getChildAt(i).hasFocus()) focusedRow = i;
            }
            boolean wasInList = focusedRow >= 0;
            homeApps.removeAllViews();
            try {
                JSONArray raw = new JSONArray(items.isEmpty() ? "[]" : items);
                // The server's list comes in no particular order (and a different one each time), so sort here: by name, then package.
                java.util.List<JSONObject> sorted = new java.util.ArrayList<>();
                for (int i = 0; i < raw.length(); i++) sorted.add(raw.getJSONObject(i));
                sorted.sort((x, y) -> {
                    int c = x.optString("name").compareToIgnoreCase(y.optString("name"));
                    return c != 0 ? c : x.optString("package").compareTo(y.optString("package"));
                });
                for (JSONObject it : sorted) {
                    String st = it.optString("state");
                    int color = st.equals("current") || st.equals("installed") ? Ui.GOOD : st.equals("failed") ? Ui.BAD : Ui.WARN;
                    String have = it.optString("installed");
                    String want = it.optString("wanted");
                    String ver = have.isEmpty() ? (want.isEmpty() ? "" : "wanted " + want + "  ·  ") : have + (want.equals(have) || want.isEmpty() ? "" : " → " + want) + "  ·  ";
                    LinearLayout app = Ui.appRow(this, it.optString("name"), ver + it.optString("message"), color);
                    final String id = it.optString("package");
                    final String nm = it.optString("name");
                    app.setOnClickListener(v -> reinstall(id, nm));
                    homeApps.addView(app);
                }
                if (sorted.isEmpty()) homeApps.addView(Ui.text(this, "No apps yet. Pick some on the TV Patcher page; they install here by themselves.", 18, Ui.MUTED, false));
            } catch (Exception ignored) { /* a bad cache just shows nothing */ }
            wireList();
            if (focusedRow >= 0 && focusedRow < homeApps.getChildCount() && homeApps.getChildAt(focusedRow).isFocusable()) {
                homeApps.getChildAt(focusedRow).requestFocus();
            } else if ((wasInList || homeApps.hasFocus()) && leftTarget() != null) {
                leftTarget().requestFocus(); // the row it was on is gone, or Android put it on a new one: OK there would reinstall an app
            }
        }
    }

    /** OK on an app in the list: install it again from the server's copy, with Android's own screens shown, to try the flow or to put an app right. */
    private void reinstall(String pkg, String name) {
        if (Checker.running()) {
            toast("A check is running; try again in a moment.");
            return;
        }
        toast("Reinstalling " + name + "…");
        new Thread(() -> Checker.reinstall(this, pkg, launcher)).start();
        ui.postDelayed(() -> refreshHome(true), 400);
    }

    /** When a person has the app open, anything still waiting for Android's confirmation is carried out now, with no button to press. */
    private void maybeFinish() {
        if (Checker.running()) return;
        int n = 0;
        boolean fresh = false; // something nobody was asked about yet
        StringBuilder asked = new StringBuilder();
        String before = " " + prefs.get("finish_for") + " ";
        try {
            JSONArray arr = new JSONArray(prefs.get("pending_json").isEmpty() ? "[]" : prefs.get("pending_json"));
            for (int i = 0; i < arr.length(); i++) {
                String kind = arr.getJSONObject(i).optString("kind");
                if (!kind.equals("confirm") && !kind.equals("uninstall")) continue;
                n++;
                String pkg = arr.getJSONObject(i).optString("package");
                asked.append(pkg).append(' ');
                if (!before.contains(" " + pkg + " ")) fresh = true;
            }
        } catch (Exception ignored) {
            // none
        }
        boolean helper = prefs.get("helper_asked").isEmpty();
        if (helper) {
            try {
                getPackageManager().getPackageInfo("com.sloccy.bootadb", 0);
            } catch (Exception e) {
                helper = false;
            }
        }
        if (n == 0 && !helper) return;
        long now = System.currentTimeMillis();
        if (!fresh && now - prefs.getLong("finish_at", 0) < 10 * 60_000L) return; // the same question again only after a while
        prefs.putLong("finish_at", now);
        prefs.put("finish_for", asked.toString().trim());
        if (helper) prefs.put("helper_asked", "1");
        background("finishing what was waiting", true, launcher);
    }

    private void background(String why, boolean runNow, Installer.Launcher l) {
        if (Checker.running()) {
            toast("A check is already running");
            return;
        }
        new Thread(() -> Checker.run(this, why, runNow, l)).start();
        ui.postDelayed(() -> refreshHome(true), 300);
    }

    // ---- settings ----

    private static final int[] INTERVALS = {0, 30, 60, 120, 360, 720};

    private void showSettings() {
        screen(Screen.SETTINGS, "Settings", "Changes apply at once. “server” means whatever the TV Patcher page says.");
        confirmUnpair = false;

        page.addView(Ui.sectionTitle(this, "Checking"));
        row(() -> {
            int iv = prefs.getInt("interval_override", 0);
            int sv = prefs.getInt("interval_server", 60);
            return "Check every:  " + (iv == 0 ? "server (" + (sv >= 15 ? sv : 60) + " min)" : iv + " min");
        }, () -> {
            int idx = 0;
            for (int i = 0; i < INTERVALS.length; i++) if (INTERVALS[i] == prefs.getInt("interval_override", 0)) idx = i;
            prefs.putInt("interval_override", INTERVALS[(idx + 1) % INTERVALS.length]);
            Scheduler.schedule(this, prefs);
        });
        row(() -> {
            int pl = prefs.getInt("playing_override", -1);
            return "Update the app I'm using:  " + (pl < 0 ? "server (" + (prefs.getInt("playing_server", 0) == 1 ? "yes" : "no") + ")" : pl == 1 ? "yes" : "no");
        }, () -> {
            int cur = prefs.getInt("playing_override", -1);
            prefs.putInt("playing_override", cur < 0 ? 0 : cur == 0 ? 1 : -1);
        });

        space(14);
        page.addView(Ui.sectionTitle(this, "Telegram"));
        row(() -> "Messages:  " + (prefs.telegramOn() ? "on" : "off"), () -> prefs.putInt("telegram_off", prefs.telegramOn() ? 1 : 0));
        row(() -> {
            String tok = prefs.telegramToken();
            return "Bot:  " + (tok.isEmpty() ? "not set" : "…" + tok.substring(Math.max(0, tok.length() - 4)) + ", chat " + prefs.telegramChat())
                    + (prefs.get("tg_token_override").isEmpty() ? "  (from the server)" : "  (set on this TV)") + "   — change";
        }, this::showTelegram);
        row(() -> "Send a test message", () -> new Thread(() -> {
            String err = Checker.testMessage(this);
            ui.post(() -> toast(err == null ? "Sent. Check Telegram." : "Not sent: " + err));
        }).start());

        space(14);
        page.addView(Ui.sectionTitle(this, "Permissions"));
        permissionRows();

        button("All permissions and access…", this::showAccess);
        button("Test waking (sleeps for 30 s, wakes to the home screen, sleeps again)", () -> {
            if (!Puppet.connected) {
                android.widget.Toast.makeText(this, "Switch on “Operate the TV for you” first", android.widget.Toast.LENGTH_LONG).show();
                return;
            }
            android.widget.Toast.makeText(this, "Going to sleep. Watch the TV: it should wake in about 30 seconds.", android.widget.Toast.LENGTH_LONG).show();
            Waker.test(this);
        });

        space(14);
        page.addView(Ui.sectionTitle(this, "Server"));
        row(() -> "Server:  " + prefs.server() + "   — pair with another", () -> {
            prefs.unpair();
            Scheduler.cancelAll(this);
            showServer();
        });
        row(() -> confirmUnpair ? "Press again to unpair this TV" : "Unpair this TV", () -> {
            if (!confirmUnpair) {
                confirmUnpair = true;
                ui.postDelayed(() -> {
                    confirmUnpair = false;
                    refreshLabels();
                }, 4000);
                return;
            }
            prefs.unpair();
            Scheduler.cancelAll(this);
            toast("Unpaired. Remove it on the page too if you are done with it.");
            showPermission();
        });
        space(8);
        button("Back", true, this::showHome);
        focusFirst();
    }

    private void showTelegram() {
        screen(Screen.TELEGRAM, "Telegram bot", "The server hands these over when it pairs the TV. Fill them in to use a different bot on this TV; clear them to follow the server.");
        text("Bot token", 18, Ui.MUTED, false);
        final EditText tok = field("123456:ABC…", prefs.get("tg_token_override"));
        text("Chat id", 18, Ui.MUTED, false);
        final EditText chat = field("123456789", prefs.get("tg_chat_override"));
        space(8);
        button("Save", true, () -> {
            prefs.put("tg_token_override", tok.getText().toString().trim());
            prefs.put("tg_chat_override", chat.getText().toString().trim());
            log.hide(prefs.telegramToken());
            showSettings();
        });
        button("Cancel", this::showSettings);
        focusFirst();
    }

    // ---- logs ----

    private void showLogs() {
        screen(Screen.LOGS, "Logs", "Every check writes a full log. It stays on the TV until you send it here, or someone asks for it on the server's page.");
        button("Send the debug log to Telegram", true, () -> new Thread(() -> {
            String err = Checker.sendLogNow(this);
            ui.post(() -> toast(err == null ? "Sent. Check Telegram." : "Not sent: " + err));
        }).start());
        button("Clear logs", () -> {
            log.clear();
            showLogs();
        });
        button("Back", this::showHome);
        space(14);
        String all = DeviceFacts.header(this, prefs) + "\n" + log.allText();
        String[] lines = all.split("\n");
        StringBuilder b = new StringBuilder();
        for (int i = Math.max(0, lines.length - 250); i < lines.length; i++) b.append(lines[i]).append('\n');
        LinearLayout card = Ui.card(this);
        TextView t = Ui.text(this, b.toString(), 14, Ui.FG, false);
        t.setTypeface(Typeface.MONOSPACE);
        card.addView(t);
        page.addView(card);
        focusFirst();
    }
}
