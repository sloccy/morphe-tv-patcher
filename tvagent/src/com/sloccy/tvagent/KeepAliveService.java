package com.sloccy.tvagent;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.Service;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.pm.ServiceInfo;
import android.os.Build;
import android.os.IBinder;
import android.util.Log;

import org.json.JSONObject;

/**
 * Keeps one question open to the server: "tell me when something changes for this TV". When the
 * server publishes the TV's apps (or Run now is pressed, or a log is asked for) the answer comes back
 * within a moment and a check runs, so updates do not wait for the next hourly check.
 *
 * The job and the alarm stay as the backup (this service can be killed, and a TV in deep standby
 * cannot hear anything until its next alarm). It also checks when the TV wakes up.
 */
public final class KeepAliveService extends Service {
    private static final String TAG = "TVPatcher";
    private static final String CHANNEL = "keepalive";
    private static final int NOTE = 7;
    private static final long WAKE_GAP_MS = 10 * 60_000L;

    private volatile boolean stopped;
    private Thread worker;
    private BroadcastReceiver screenOn;
    private volatile long lastWakeCheck;

    /** Starts the service if the TV is paired and the person has not turned it off. Never throws. */
    static void start(Context c) {
        try {
            Prefs p = new Prefs(c);
            if (!p.paired() || !p.keepAlive()) return;
            c.startForegroundService(new Intent(c, KeepAliveService.class));
        } catch (Exception e) {
            // Android refuses a foreground start from some places (a background job, say): the job and
            // the alarm still work, and the next start from the app or a reboot will succeed
            Log.w(TAG, "could not start the keep-alive service: " + e);
        }
    }

    static void stop(Context c) {
        try {
            c.stopService(new Intent(c, KeepAliveService.class));
        } catch (Exception ignored) {
            // not running
        }
    }

    @Override
    public IBinder onBind(Intent i) {
        return null;
    }

    @Override
    public int onStartCommand(Intent i, int flags, int startId) {
        NotificationManager nm = (NotificationManager) getSystemService(NOTIFICATION_SERVICE);
        nm.createNotificationChannel(new NotificationChannel(CHANNEL, "Waiting for updates", NotificationManager.IMPORTANCE_MIN));
        Notification n = new Notification.Builder(this, CHANNEL)
                .setSmallIcon(android.R.drawable.stat_notify_sync)
                .setContentTitle("TV Patcher is waiting for updates")
                .setOngoing(true)
                .build();
        if (Build.VERSION.SDK_INT >= 34) startForeground(NOTE, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
        else startForeground(NOTE, n);

        if (worker == null || !worker.isAlive()) {
            stopped = false;
            worker = new Thread(this::loop, "keepalive");
            worker.start();
        }
        if (screenOn == null) {
            screenOn = new BroadcastReceiver() {
                @Override
                public void onReceive(Context c, Intent in) {
                    wake();
                }
            };
            IntentFilter f = new IntentFilter(Intent.ACTION_SCREEN_ON);
            if (Build.VERSION.SDK_INT >= 33) registerReceiver(screenOn, f, Context.RECEIVER_NOT_EXPORTED);
            else registerReceiver(screenOn, f);
        }
        return START_STICKY;
    }

    @Override
    public void onDestroy() {
        stopped = true;
        if (worker != null) worker.interrupt();
        if (screenOn != null) {
            try {
                unregisterReceiver(screenOn);
            } catch (Exception ignored) {
                // already gone
            }
            screenOn = null;
        }
        super.onDestroy();
    }

    /** The TV just turned on: look for updates, at most every ten minutes. */
    private void wake() {
        long now = System.currentTimeMillis();
        if (now - lastWakeCheck < WAKE_GAP_MS) return;
        lastWakeCheck = now;
        new Thread(() -> check("the TV turned on"), "wake-check").start();
    }

    private void check(String why) {
        try {
            // a push that comes while a check is running is not lost: it waits for that check to end, then runs
            for (int i = 0; i < 300 && Checker.running() && !stopped; i++) Thread.sleep(1000);
            Checker.run(getApplicationContext(), why, false, null);
        } catch (Throwable t) {
            Log.w(TAG, "check failed: " + t);
        }
        Scheduler.armAlarm(getApplicationContext(), new Prefs(getApplicationContext()));
    }

    private void loop() {
        Prefs prefs = new Prefs(this);
        int since = -1; // never equals the server's number, so the first answer is "changed" and a check runs at once
        long backoff = 5_000L;
        while (!stopped) {
            if (!prefs.paired() || !prefs.keepAlive()) {
                stopSelf();
                return;
            }
            try {
                Http.Reply r = Http.waitGet(prefs.server() + "/agent/wait?since=" + since, prefs.token(), 70_000);
                if (r.code == 401) { // unpaired on the page: nothing to wait for until it is paired again
                    prefs.putInt("keepalive_errors", prefs.getInt("keepalive_errors", 0) + 1);
                    Thread.sleep(5 * 60_000L);
                    continue;
                }
                if (!r.ok()) throw new Exception("HTTP " + r.code);
                JSONObject j = new JSONObject(r.body);
                prefs.putLong("keepalive_ok_at", System.currentTimeMillis());
                prefs.putInt("keepalive_errors", 0);
                backoff = 5_000L;
                if (j.optBoolean("changed")) {
                    since = j.optInt("kick");
                    check("pushed by the server");
                }
            } catch (InterruptedException e) {
                return;
            } catch (Exception e) {
                prefs.putInt("keepalive_errors", prefs.getInt("keepalive_errors", 0) + 1);
                try {
                    Thread.sleep(backoff);
                } catch (InterruptedException ie) {
                    return;
                }
                backoff = Math.min(backoff * 2, 60_000L);
            }
        }
    }
}
