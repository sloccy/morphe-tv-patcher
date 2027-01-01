package com.sloccy.tvagent;

import android.content.Context;
import android.media.AudioManager;
import android.os.PowerManager;
import android.os.SystemClock;
import android.view.KeyEvent;

import java.text.SimpleDateFormat;
import java.util.Calendar;
import java.util.Date;
import java.util.Locale;

/**
 * Wakes a sleeping device so Android's install confirmations can be shown and pressed, and puts it
 * back to sleep afterwards. Waking brings back whatever was on screen, so the first thing done is
 * Home plus a media pause: nothing should start making sound because of an update.
 *
 * Off unless switched on for the device on the server's page, and never inside its no-wake hours.
 */
final class Waker {
    private Waker() {}

    /** True from the moment we wake the device until we are done with it. */
    static volatile boolean active;
    private static PowerManager.WakeLock lock;

    private static final long HOLD_MS = 5 * 60_000L;
    /** After a wake in which nothing could be installed, how long before trying again. */
    private static final long BACKOFF_MS = 6 * 3600_000L;

    static boolean allowed(Context c) {
        if (active) return true;
        Prefs p = new Prefs(c);
        if (!Puppet.connected) return false;
        if (Clock.elapsed(p.getLong("wake_failed_at", 0), System.currentTimeMillis()) < BACKOFF_MS) return false;
        Calendar now = Calendar.getInstance();
        return PuppetRules.mayWake(p.getInt("wake_enabled", 0) == 1, p.getInt("wake_quiet", 1) == 1,
                p.get("wake_from"), p.get("wake_to"), now.get(Calendar.HOUR_OF_DAY) * 60 + now.get(Calendar.MINUTE));
    }

    /** Turns the screen on and goes to the home screen. Blocks for a few seconds: not for the main thread. */
    @SuppressWarnings("deprecation") // a screen wake lock is the only way to wake the device from a background app
    static synchronized boolean wake(Context c, AgentLog log) {
        PowerManager pm = (PowerManager) c.getSystemService(Context.POWER_SERVICE);
        if (pm == null) return false;
        if (lock == null) {
            lock = pm.newWakeLock(PowerManager.SCREEN_BRIGHT_WAKE_LOCK | PowerManager.ACQUIRE_CAUSES_WAKEUP, "tvpatcher:installs");
            lock.setReferenceCounted(false);
        }
        boolean wasOn = pm.isInteractive();
        lock.acquire(HOLD_MS); // again for every dialog, so a long set of installs keeps the screen
        if (wasOn) return true;
        active = true;
        log.line("the device is asleep and Android wants a confirmation: waking it");
        for (int i = 0; i < 20 && !pm.isInteractive(); i++) SystemClock.sleep(250);
        if (!pm.isInteractive()) {
            log.line("it did not wake up");
            return false;
        }
        quiet(c);
        SystemClock.sleep(2500);
        quiet(c); // again: some apps only resume a moment after the screen is back
        SystemClock.sleep(500);
        return true;
    }

    /** Home, and pause whatever might be playing. */
    private static void quiet(Context c) {
        PuppetService.home();
        AudioManager am = (AudioManager) c.getSystemService(Context.AUDIO_SERVICE);
        if (am == null) return;
        am.dispatchMediaKeyEvent(new KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_MEDIA_PAUSE));
        am.dispatchMediaKeyEvent(new KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_MEDIA_PAUSE));
    }

    /** If we woke the device, puts it back to sleep, unless somebody has started using it. Safe to call twice. */
    static synchronized void finish(Context c, AgentLog log, int installed) {
        if (!active) return;
        Prefs p = new Prefs(c);
        String end;
        try {
            if (DeviceFacts.viewing(c)) {
                end = "left awake, someone started using it";
            } else {
                end = sleep(c) ? "back asleep" : "could not put it back to sleep";
            }
        } finally {
            if (lock != null && lock.isHeld()) lock.release();
            active = false;
        }
        if (installed > 0) p.remove("wake_failed_at");
        else p.putLong("wake_failed_at", System.currentTimeMillis());
        String what = new SimpleDateFormat("MMM d HH:mm", Locale.US).format(new Date()) + ", "
                + (installed > 0 ? installed + " installed" : "nothing could be installed (next try in 6 hours)") + ", " + end;
        p.put("wake_result", what);
        log.line("wake: " + what);
    }

    private static boolean sleep(Context c) {
        PuppetService.home();
        SystemClock.sleep(800);
        if (lock != null && lock.isHeld()) lock.release();
        if (!PuppetService.sleepDevice()) return false;
        for (int i = 0; i < 32 && DeviceFacts.screenOn(c); i++) SystemClock.sleep(250);
        return !DeviceFacts.screenOn(c);
    }

    /**
     * "Test waking" in Settings: sleep, wait, wake and go home, wait, sleep again. Ignores the
     * switch and the no-wake hours, because a person asked for it and is watching.
     */
    static void test(Context context) {
        final Context c = context.getApplicationContext();
        new Thread(() -> {
            PowerManager pm = (PowerManager) c.getSystemService(Context.POWER_SERVICE);
            if (pm == null) return;
            PowerManager.WakeLock cpu = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "tvpatcher:waketest");
            cpu.acquire(3 * 60_000L);
            AgentLog log = new AgentLog(c);
            try {
                SystemClock.sleep(3000);
                log.line("wake test: going to sleep for 30 seconds");
                if (!PuppetService.sleepDevice()) {
                    log.line("wake test: Android refused to put the device to sleep");
                    return;
                }
                SystemClock.sleep(30_000);
                if (pm.isInteractive()) {
                    log.line("wake test: the device was already awake again after 30 seconds, so nothing was tested");
                    return;
                }
                boolean woke = wake(c, log);
                log.line("wake test: " + (woke ? "woke up and pressed Home; sleeping again in 20 seconds" : "did not wake"));
                SystemClock.sleep(20_000);
                log.line("wake test: " + (sleep(c) ? "back asleep" : "could not put it back to sleep"));
            } finally {
                synchronized (Waker.class) {
                    if (lock != null && lock.isHeld()) lock.release();
                    active = false;
                }
                if (cpu.isHeld()) cpu.release();
            }
        }, "wake-test").start();
    }
}
