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
        else b.setExpedited(true);
        js.schedule(b.build());
    }

    /**
     * Arms the backup alarm for one interval from now (replacing the one already armed). Exact when
     * the person has allowed exact alarms (it then also wakes a resting TV on time), otherwise inexact,
     * which needs no permission and is fine for an hourly check.
     */
    static void armAlarm(Context c, Prefs prefs) {
        AlarmManager am = (AlarmManager) c.getSystemService(Context.ALARM_SERVICE);
        if (am == null) return;
        PendingIntent pi = PendingIntent.getBroadcast(c, 1, new Intent(c, AlarmReceiver.class), PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT);
        long every = Math.max(15, prefs.intervalMinutes()) * 60_000L;
        long at = SystemClock.elapsedRealtime() + every;
        // While the keep-alive connection is answering, the alarm is only a backstop and may be batched with other wake-ups;
        // an exact one (which wakes the CPU on the dot) is for when that connection is not working.
        boolean healthy = prefs.keepAlive() && System.currentTimeMillis() - prefs.getLong("keepalive_ok_at", 0) < 3 * 60_000L;
        if (!healthy && DeviceFacts.canScheduleExactAlarms(c)) am.setExactAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, at, pi);
        else am.setAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, at, pi);
    }

    static void cancelAll(Context c) {
        ((JobScheduler) c.getSystemService(Context.JOB_SCHEDULER_SERVICE)).cancelAll();
        AlarmManager am = (AlarmManager) c.getSystemService(Context.ALARM_SERVICE);
        if (am != null) {
            am.cancel(PendingIntent.getBroadcast(c, 1, new Intent(c, AlarmReceiver.class), PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT));
        }
    }
}
