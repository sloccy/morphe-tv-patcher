package com.sloccy.tvagent;

import android.app.AlarmManager;
import android.app.PendingIntent;
import android.app.job.JobInfo;
import android.app.job.JobScheduler;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.os.SystemClock;

/** Keeps the periodic check scheduled, and starts one-off checks. */
final class Scheduler {
    private Scheduler() {}

    static final int PERIODIC = 1;
    static final int NOW = 2;
    static final int RETRY = 3;

    /** (Re)schedules the periodic check at the interval in force. Cheap to call: it does nothing when nothing changed. */
    static void schedule(Context c, Prefs prefs) {
        if (!prefs.paired()) return;
        JobScheduler js = (JobScheduler) c.getSystemService(Context.JOB_SCHEDULER_SERVICE);
        long every = Math.max(15, prefs.intervalMinutes()) * 60_000L;
        armAlarm(c, prefs);
        JobInfo cur = js.getPendingJob(PERIODIC);
        if (cur != null && cur.isPeriodic() && cur.getIntervalMillis() == every) return;
        js.schedule(new JobInfo.Builder(PERIODIC, new ComponentName(c, CheckJob.class))
                .setPeriodic(every)
                .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
                .setPersisted(true)
                .build());
    }

    /** A check as soon as the system allows (after boot, after pairing, after an update of this app). */
    static void now(Context c, int id, long delayMs) {
        JobScheduler js = (JobScheduler) c.getSystemService(Context.JOB_SCHEDULER_SERVICE);
        JobInfo.Builder b = new JobInfo.Builder(id, new ComponentName(c, CheckJob.class))
                .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY);
        if (delayMs > 0) b.setMinimumLatency(delayMs);
        else if (android.os.Build.VERSION.SDK_INT >= 31) Newer.expedite(b); // before 12 it is an ordinary job, which runs shortly
        js.schedule(b.build());
        // Android holds a job back for up to half an hour to run it together with others, unless the app was just used. An alarm is not.
        if (delayMs > 0) alarm(c, SOON, delayMs);
    }

    /** Looks again when the server said an app will be there, if the check that just ended was told so. */
    static boolean putOff(Context c, Prefs prefs) {
        int seconds = prefs.getInt("put_off", 0);
        if (seconds > 0) now(c, RETRY, seconds * 1000L);
        return seconds > 0;
    }

    /** Arms the backup alarm for one interval from now (replacing the one already armed); inexact, so it is batched with other wake-ups. */
    static void armAlarm(Context c, Prefs prefs) {
        alarm(c, BACKUP, Math.max(15, prefs.intervalMinutes()) * 60_000L);
    }

    private static final int BACKUP = 1; // one interval from now
    private static final int SOON = 2;   // a check wanted before that

    private static PendingIntent wake(Context c, int which) {
        return PendingIntent.getBroadcast(c, which, new Intent(c, AlarmReceiver.class), PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT);
    }

    private static void alarm(Context c, int which, long inMs) {
        AlarmManager am = (AlarmManager) c.getSystemService(Context.ALARM_SERVICE);
        // Always inexact: no check needs precision, and an exact alarm wakes the CPU on the dot.
        if (am != null) am.setAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, SystemClock.elapsedRealtime() + inMs, wake(c, which));
    }

    /** A check is starting: the one that was asked for is not needed as well. */
    static void forgetSoon(Context c) {
        AlarmManager am = (AlarmManager) c.getSystemService(Context.ALARM_SERVICE);
        if (am != null) am.cancel(wake(c, SOON));
    }

    static void cancelAll(Context c) {
        ((JobScheduler) c.getSystemService(Context.JOB_SCHEDULER_SERVICE)).cancelAll();
        AlarmManager am = (AlarmManager) c.getSystemService(Context.ALARM_SERVICE);
        if (am != null) {
            am.cancel(wake(c, BACKUP));
            am.cancel(wake(c, SOON));
        }
    }
}
