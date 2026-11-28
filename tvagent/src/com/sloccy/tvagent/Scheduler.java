package com.sloccy.tvagent;

import android.app.job.JobInfo;
import android.app.job.JobScheduler;
import android.content.ComponentName;
import android.content.Context;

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

    static void cancelAll(Context c) {
        ((JobScheduler) c.getSystemService(Context.JOB_SCHEDULER_SERVICE)).cancelAll();
    }
}
