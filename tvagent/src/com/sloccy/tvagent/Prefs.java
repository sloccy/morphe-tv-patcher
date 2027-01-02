package com.sloccy.tvagent;

import android.content.Context;
import android.content.SharedPreferences;

/**
 * Everything the app remembers. Values the server also supplies (the check interval, the Telegram
 * credentials, whether to install while something plays) have a local override: a value set on
 * the TV wins, and "" / 0 / -1 means "use what the server says".
 */
final class Prefs {
    private final SharedPreferences sp;

    Prefs(Context c) {
        sp = c.getApplicationContext().getSharedPreferences("agent", Context.MODE_PRIVATE);
    }

    String get(String k) { return sp.getString(k, ""); }
    void put(String k, String v) { sp.edit().putString(k, v).apply(); }
    int getInt(String k, int d) { return sp.getInt(k, d); }
    void putInt(String k, int v) { sp.edit().putInt(k, v).apply(); }
    long getLong(String k, long d) { return sp.getLong(k, d); }
    void putLong(String k, long v) { sp.edit().putLong(k, v).apply(); }
    /** Written before this returns, for what must outlive the process being killed in the next moment. */
    @android.annotation.SuppressLint("ApplySharedPref")
    void putNow(String k, String v) { sp.edit().putString(k, v).commit(); }
    void remove(String k) { sp.edit().remove(k).apply(); }

    // ---- who we are and who we talk to ----
    String server() { return get("server"); }          // http://host:8093, no trailing slash
    String token() { return get("token"); }
    /** Within an hour of being paired: whoever is setting the TV up is probably still there. */
    boolean justPaired() {
        long ago = System.currentTimeMillis() - getLong("paired_at", 0);
        return ago >= 0 && ago < 60 * 60_000L;
    }

    boolean paired() { return !token().isEmpty() && !server().isEmpty(); }

    void unpair() {
        sp.edit().remove("token").remove("device_id").remove("enroll_id").remove("enroll_secret")
                .remove("enroll_code").remove("last_run_seq").remove("manifest_cache").remove("items_json").remove("paired_at").apply();
    }

    // ---- settings with a local override ----
    /** Minutes between checks: the TV's own choice, else the server's, else 60. */
    int intervalMinutes() {
        int mine = getInt("interval_override", 0);
        if (mine > 0) return mine;
        int server = getInt("interval_server", 0);
        return server >= 15 ? server : 60;
    }

    /** -1 follows the server (never), 0 = never, 1 = allowed. */
    boolean installWhilePlaying() {
        int mine = getInt("playing_override", -1);
        if (mine >= 0) return mine == 1;
        return getInt("playing_server", 0) == 1;
    }

    /** Least minutes between two sets of updates: the server's, else a day. 0 = no waiting. */
    int cooldownMinutes() {
        int s = getInt("cooldown_server", -1);
        return s < 0 ? 1440 : s;
    }

    boolean telegramOn() { return getInt("telegram_off", 0) == 0; }

    String telegramToken() {
        String mine = get("tg_token_override");
        return mine.isEmpty() ? get("tg_token_server") : mine;
    }

    String telegramChat() {
        String mine = get("tg_chat_override");
        return mine.isEmpty() ? get("tg_chat_server") : mine;
    }

    boolean telegramConfigured() {
        return telegramOn() && !telegramToken().isEmpty() && !telegramChat().isEmpty();
    }
}
