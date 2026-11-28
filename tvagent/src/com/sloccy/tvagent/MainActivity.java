package com.sloccy.tvagent;

import android.app.Activity;
import android.content.ActivityNotFoundException;
import android.content.Intent;
import android.graphics.Color;
import android.graphics.Typeface;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.text.InputType;
import android.view.Gravity;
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

/**
 * The screens on the TV, built from plain views and driven with the D-pad: a setup wizard
 * (permission, server, pairing), then the status page, settings and logs. Nothing is hard-coded:
 * the server is found on the LAN or typed in, and every setting can be changed here.
 */
public final class MainActivity extends Activity {
    private static final int BG = Color.parseColor("#12161C");
    private static final int FG = Color.parseColor("#E8EAED");
    private static final int MUTED = Color.parseColor("#9AA0A6");
    private static final int BAD = Color.parseColor("#F28B82");
    private static final int GOOD = Color.parseColor("#81C995");

    private enum Screen { PERMISSION, SERVER, PAIR, HOME, SETTINGS, LOGS, TELEGRAM }

    private final Handler ui = new Handler(Looper.getMainLooper());
    private Prefs prefs;
    private AgentLog log;
    private Screen screen = Screen.HOME;
    private LinearLayout page;
    private Discovery discovery;
    private final List<String> servers = new ArrayList<>();
    private LinearLayout serverList;
    private EditText serverField;
    private TextView serverResult;
    private boolean pairing;
    private TextView homeStatus;
    private final Installer.Launcher launcher = intent -> ui.post(() -> {
        try {
            startActivity(intent);
        } catch (Exception e) {
            toast("Could not show the confirmation: " + e.getMessage());
        }
    });

    private final Runnable refresh = new Runnable() {
        @Override public void run() {
            if (screen == Screen.HOME) showHome();
            ui.postDelayed(this, 2000);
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
            showHome();
        } else {
            showPermission();
        }
    }

    @Override
    protected void onResume() {
        super.onResume();
        if (screen == Screen.PERMISSION) showPermission();
        if (screen == Screen.SETTINGS) showSettings();
        ui.postDelayed(refresh, 2000);
    }

    @Override
    protected void onPause() {
        super.onPause();
        ui.removeCallbacks(refresh);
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
        if (screen == Screen.HOME || !prefs.paired()) {
            if (screen == Screen.PAIR) {
                pairing = false;
                showServer();
                return;
            }
            if (screen == Screen.SERVER) {
                showPermission();
                return;
            }
            super.onBackPressed();
            return;
        }
        pairing = false;
        if (screen == Screen.TELEGRAM) showSettings();
        else showHome();
    }

    // ---- building blocks ----

    private int dp(int v) { return (int) (v * getResources().getDisplayMetrics().density + 0.5f); }

    private void screen(Screen s, String title, String subtitle) {
        screen = s;
        ScrollView sv = new ScrollView(this);
        sv.setBackgroundColor(BG);
        sv.setFillViewport(true);
        page = new LinearLayout(this);
        page.setOrientation(LinearLayout.VERTICAL);
        page.setPadding(dp(64), dp(40), dp(64), dp(40));
        sv.addView(page, new ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        setContentView(sv);
        text(title, 34, FG, true);
        if (subtitle != null) text(subtitle, 20, MUTED, false);
        space(16);
    }

    private TextView text(String s, int sp, int color, boolean bold) {
        TextView t = new TextView(this);
        t.setText(s);
        t.setTextSize(sp);
        t.setTextColor(color);
        if (bold) t.setTypeface(Typeface.DEFAULT_BOLD);
        t.setPadding(0, dp(4), 0, dp(4));
        page.addView(t);
        return t;
    }

    private void space(int dp) {
        View v = new View(this);
        page.addView(v, new LinearLayout.LayoutParams(1, dp(dp)));
    }

    private Button button(String label, Runnable r) {
        Button b = new Button(this);
        b.setText(label);
        b.setTextSize(22);
        b.setAllCaps(false);
        b.setGravity(Gravity.START | Gravity.CENTER_VERTICAL);
        b.setOnClickListener(v -> r.run());
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.topMargin = dp(8);
        page.addView(b, lp);
        return b;
    }

    private EditText field(String hint, String value, boolean number) {
        EditText e = new EditText(this);
        e.setHint(hint);
        e.setText(value);
        e.setTextSize(22);
        e.setTextColor(FG);
        e.setHintTextColor(MUTED);
        e.setSingleLine(true);
        e.setInputType(number ? InputType.TYPE_CLASS_NUMBER : InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        page.addView(e, new LinearLayout.LayoutParams(dp(640), ViewGroup.LayoutParams.WRAP_CONTENT));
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

    // ---- setup wizard ----

    private void showPermission() {
        screen(Screen.PERMISSION, "Set up TV Patcher (1 of 3)", "Two permissions, so it can keep your apps updated by itself.");
        boolean can = DeviceFacts.canInstall(this);
        text(can ? "✓ Allowed to install apps" : "Not allowed to install apps yet", 22, can ? GOOD : BAD, true);
        text("Android asks once. In the next screen switch “Allow from this source” on, then press Back.", 20, MUTED, false);
        button("Open the install permission", () -> {
            try {
                startActivity(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:" + getPackageName())));
            } catch (ActivityNotFoundException e) {
                toast("This TV has no such screen. Look in Settings → Apps → Special app access → Install unknown apps.");
            }
        });
        space(12);
        boolean ignoring = batteryExempt();
        text(ignoring ? "✓ Allowed to check in the background" : "Background checks may be delayed while the TV is off", 22, ignoring ? GOOD : MUTED, true);
        button("Allow background checks", this::askBatteryExemption);
        space(12);
        button("Next", this::showServer);
        focusFirst();
    }

    private boolean batteryExempt() {
        android.os.PowerManager pm = (android.os.PowerManager) getSystemService(POWER_SERVICE);
        return pm != null && pm.isIgnoringBatteryOptimizations(getPackageName());
    }

    private void askBatteryExemption() {
        try {
            startActivity(new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:" + getPackageName())));
        } catch (Exception e) {
            try {
                startActivity(new Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS));
            } catch (Exception e2) {
                toast("This TV has no such setting; checks may wait until the TV is on.");
                log.line("battery optimisation screen not available: " + e2);
            }
        }
    }

    private void showServer() {
        screen(Screen.SERVER, "Set up TV Patcher (2 of 3)", "Which server keeps your apps up to date?");
        text("Looking for the server on your network…", 20, MUTED, false);
        serverList = new LinearLayout(this);
        serverList.setOrientation(LinearLayout.VERTICAL);
        page.addView(serverList);
        renderServers();
        startDiscovery();
        space(12);
        text("Or type its address (the page's address, for example http://192.168.1.20:8093):", 20, MUTED, false);
        serverField = field("http://192.168.1.20:8093", prefs.server(), false);
        serverResult = text("", 20, MUTED, false);
        button("Test connection", () -> test(serverField.getText().toString()));
        button("Next: pair this TV", () -> {
            String u = normalize(serverField.getText().toString());
            if (u.isEmpty()) {
                serverResult.setText("Choose or type the server's address first.");
                serverResult.setTextColor(BAD);
                return;
            }
            prefs.put("server", u);
            stopDiscovery();
            showPair();
        });
        button("Back", this::showPermission);
        focusFirst();
    }

    private void renderServers() {
        if (serverList == null) return;
        serverList.removeAllViews();
        for (String s : servers) {
            Button b = new Button(this);
            b.setText("Found: " + s);
            b.setTextSize(22);
            b.setAllCaps(false);
            b.setGravity(Gravity.START | Gravity.CENTER_VERTICAL);
            b.setOnClickListener(v -> {
                serverField.setText(s);
                test(s);
            });
            serverList.addView(b);
        }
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

    private void test(String raw) {
        final String url = normalize(raw);
        serverResult.setTextColor(MUTED);
        serverResult.setText("Testing " + url + " …");
        new Thread(() -> {
            String msg;
            int color;
            try {
                Http.Reply r = Http.getJson(log, url + "/agent/ping", null);
                JSONObject j = r.ok() ? new JSONObject(r.body) : null;
                if (j != null && "tv-patcher".equals(j.optString("service"))) {
                    msg = "✓ Reached TV Patcher " + j.optString("version");
                    color = GOOD;
                } else {
                    msg = "Something answered (HTTP " + r.code + ") but it is not TV Patcher: " + Http.clip(r.body, 120);
                    color = BAD;
                }
            } catch (Exception e) {
                msg = "Could not connect to " + url + ": " + e + ". Check the address, the port, and that the TV and the server are on the same network.";
                color = BAD;
            }
            final String m = msg;
            final int c = color;
            ui.post(() -> {
                if (serverResult != null) {
                    serverResult.setText(m);
                    serverResult.setTextColor(c);
                }
            });
        }).start();
    }

    private void showPair() {
        screen(Screen.PAIR, "Set up TV Patcher (3 of 3)", "Pair this TV with " + prefs.server());
        text("What should this TV be called?", 20, MUTED, false);
        final EditText name = field("Living room", prefs.get("name").isEmpty() ? DeviceFacts.name(this) : prefs.get("name"), false);
        final TextView status = text("", 22, FG, false);
        button("Start pairing", () -> startPairing(name.getText().toString().trim(), status));
        button("Back", () -> {
            pairing = false;
            showServer();
        });
        focusFirst();
    }

    private void startPairing(final String name, final TextView status) {
        if (pairing) return;
        pairing = true;
        status.setTextColor(MUTED);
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
                final String code = j.getString("code");
                ui.post(() -> {
                    status.setTextColor(FG);
                    status.setText("Your code:  " + code.substring(0, 3) + " " + code.substring(3)
                            + "\n\nOn the TV Patcher page, find “Waiting TVs”, type this code and press Approve. This screen finishes by itself.");
                    status.setTextSize(30);
                });
                long until = System.currentTimeMillis() + 15 * 60_000L;
                while (pairing && System.currentTimeMillis() < until) {
                    Thread.sleep(3000);
                    Http.Reply p = Http.getJson(log, prefs.server() + "/agent/enroll/" + id, null, "X-Enroll-Secret", secret);
                    if (p.code == 404) throw new Exception("the pairing expired: start it again");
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
                    status.setTextColor(BAD);
                    status.setTextSize(22);
                    status.setText("Pairing failed: " + e.getMessage());
                });
            } finally {
                pairing = false;
            }
        }).start();
    }

    // ---- home ----

    private void showHome() {
        boolean again = screen == Screen.HOME && page != null && homeStatus != null;
        screen(Screen.HOME, "TV Patcher", prefs.get("name") + "  ·  " + prefs.server());
        if (Checker.running()) {
            homeStatus = text("Working: " + Checker.step(), 22, FG, true);
        } else {
            String res = prefs.get("last_result");
            boolean ok = res.equals("ok");
            long at = prefs.getLong("last_check_at", 0);
            homeStatus = text(at == 0 ? "Not checked yet" : (ok ? "✓ Up to date as of " : "Last check ") + when(at)
                    + (ok || res.isEmpty() ? "" : ": " + res), 22, ok ? GOOD : (res.isEmpty() ? MUTED : BAD), true);
        }
        long next = prefs.getLong("last_check_at", 0) + prefs.intervalMinutes() * 60_000L;
        text("Checks every " + prefs.intervalMinutes() + " minutes" + (prefs.getLong("last_check_at", 0) == 0 ? "" : ", next about " + when(next)), 18, MUTED, false);
        space(12);
        try {
            JSONArray items = new JSONArray(prefs.get("items_json").isEmpty() ? "[]" : prefs.get("items_json"));
            for (int i = 0; i < items.length(); i++) {
                JSONObject it = items.getJSONObject(i);
                String st = it.optString("state");
                int color = st.equals("current") || st.equals("installed") ? GOOD : st.equals("failed") ? BAD : MUTED;
                String have = it.optString("installed");
                String want = it.optString("wanted");
                String ver = have.isEmpty() ? (want.isEmpty() ? "" : "  (wanted " + want + ")") : "  " + have + (want.equals(have) || want.isEmpty() ? "" : " → " + want);
                text("•  " + it.optString("name") + ver + "  —  " + it.optString("message"), 20, color, false);
            }
            if (items.length() == 0) text("No apps are assigned to this TV yet. Pick some on the TV Patcher page.", 20, MUTED, false);
        } catch (Exception ignored) { /* a bad cache just shows nothing */ }

        int pend = 0;
        try {
            pend = new JSONArray(prefs.get("pending_json").isEmpty() ? "[]" : prefs.get("pending_json")).length();
        } catch (Exception ignored) { /* none */ }
        space(12);
        if (pend > 0) {
            text(pend + " thing" + (pend == 1 ? "" : "s") + " need your OK on this TV. Uninstalling an app means logging in to it again.", 20, BAD, false);
            button("Confirm (" + pend + ")", () -> background("confirm pending", true, launcher));
        }
        button("Check now", () -> background("manual (Check now)", true, null));
        button("Settings", this::showSettings);
        button("Logs", this::showLogs);
        if (!again) focusFirst();
    }

    private void background(String why, boolean runNow, Installer.Launcher l) {
        if (Checker.running()) {
            toast("A check is already running");
            return;
        }
        new Thread(() -> {
            Checker.run(this, why, runNow, l);
            ui.post(() -> {
                if (screen == Screen.HOME) showHome();
            });
        }).start();
        ui.postDelayed(() -> {
            if (screen == Screen.HOME) showHome();
        }, 400);
    }

    private static String when(long ms) {
        return DateFormat.getDateTimeInstance(DateFormat.SHORT, DateFormat.SHORT).format(new Date(ms));
    }

    // ---- settings ----

    private static final int[] INTERVALS = {0, 30, 60, 120, 360, 720};

    private void showSettings() {
        screen(Screen.SETTINGS, "Settings", "Changes apply at once. “server” means whatever the TV Patcher page says.");
        int iv = prefs.getInt("interval_override", 0);
        button("Check every: " + (iv == 0 ? "server (" + (prefs.getInt("interval_server", 60) >= 15 ? prefs.getInt("interval_server", 60) : 60) + " min)" : iv + " min"), () -> {
            int idx = 0;
            for (int i = 0; i < INTERVALS.length; i++) if (INTERVALS[i] == prefs.getInt("interval_override", 0)) idx = i;
            prefs.putInt("interval_override", INTERVALS[(idx + 1) % INTERVALS.length]);
            Scheduler.schedule(this, prefs);
            showSettings();
        });
        int pl = prefs.getInt("playing_override", -1);
        button("Install while something is playing: " + (pl < 0 ? "server (" + (prefs.getInt("playing_server", 0) == 1 ? "yes" : "no") + ")" : pl == 1 ? "yes" : "no"), () -> {
            int cur = prefs.getInt("playing_override", -1);
            prefs.putInt("playing_override", cur < 0 ? 0 : cur == 0 ? 1 : -1);
            showSettings();
        });
        space(8);
        text("Telegram", 24, FG, true);
        button("Messages: " + (prefs.telegramOn() ? "on" : "off"), () -> {
            prefs.putInt("telegram_off", prefs.telegramOn() ? 1 : 0);
            showSettings();
        });
        button("Say when an app was installed: " + (prefs.notifySuccess() ? "yes" : "no (problems only)"), () -> {
            prefs.putInt("notify_success_off", prefs.notifySuccess() ? 1 : 0);
            showSettings();
        });
        String tok = prefs.telegramToken();
        button("Bot: " + (tok.isEmpty() ? "not set" : "…" + tok.substring(Math.max(0, tok.length() - 4)) + ", chat " + prefs.telegramChat())
                + (prefs.get("tg_token_override").isEmpty() ? " (from the server)" : " (set on this TV)") + "  — change", this::showTelegram);
        button("Send a test message", () -> new Thread(() -> {
            String err = Checker.testMessage(this);
            ui.post(() -> toast(err == null ? "Sent. Check Telegram." : "Not sent: " + err));
        }).start());
        space(8);
        text("Permissions", 24, FG, true);
        button("Install apps: " + (DeviceFacts.canInstall(this) ? "allowed ✓" : "NOT allowed — open the setting"), () -> {
            try {
                startActivity(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:" + getPackageName())));
            } catch (Exception e) {
                toast("This TV has no such screen.");
            }
        });
        button("Background checks: " + (batteryExempt() ? "allowed ✓" : "may be delayed — allow"), this::askBatteryExemption);
        space(8);
        text("Server", 24, FG, true);
        button("Server: " + prefs.server() + "  — pair with another", () -> {
            prefs.unpair();
            Scheduler.cancelAll(this);
            showServer();
        });
        button("Unpair this TV", () -> {
            prefs.unpair();
            Scheduler.cancelAll(this);
            toast("Unpaired. Remove it on the page too if you are done with it.");
            showPermission();
        });
        button("Back", this::showHome);
        focusFirst();
    }

    private void showTelegram() {
        screen(Screen.TELEGRAM, "Telegram bot", "Normally the server hands these over when it pairs the TV. Fill them in to use a different bot on this TV; clear them to follow the server.");
        text("Bot token", 20, MUTED, false);
        final EditText tok = field("123456:ABC…", prefs.get("tg_token_override"), false);
        text("Chat id", 20, MUTED, false);
        final EditText chat = field("123456789", prefs.get("tg_chat_override"), false);
        button("Save", () -> {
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
        screen(Screen.LOGS, "Logs", "Every check writes a full log. A failed check sends its log to Telegram by itself.");
        button("Send the debug log to Telegram", () -> new Thread(() -> {
            String err = Checker.sendLogNow(this);
            ui.post(() -> toast(err == null ? "Sent. Check Telegram." : "Not sent: " + err));
        }).start());
        button("Clear logs", () -> {
            log.clear();
            showLogs();
        });
        button("Back", this::showHome);
        String all = DeviceFacts.header(this, prefs) + "\n" + log.allText();
        String[] lines = all.split("\n");
        StringBuilder b = new StringBuilder();
        for (int i = Math.max(0, lines.length - 250); i < lines.length; i++) b.append(lines[i]).append('\n');
        TextView t = text(b.toString(), 14, FG, false);
        t.setTypeface(Typeface.MONOSPACE);
        t.setTextIsSelectable(false);
        focusFirst();
    }
}
