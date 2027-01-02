package com.sloccy.tvagent;

import android.app.job.JobScheduler;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;

/**
 * A second way to wake up, beside the job scheduler: an alarm that is allowed to fire while the TV
 * is idle. If the system defers the job (to run it with others, or because nobody opens this app), this
 * still starts a check, and re-arms itself for the next interval.
 */
public final class AlarmReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context c, Intent i) {
        Prefs prefs = new Prefs(c);
        if (!prefs.paired()) return;
        Scheduler.armAlarm(c, prefs);
        // Cancelling its job would take the protection from being frozen or killed away from a check that is at work.
        if (CheckJob.atWork() || Checker.running()) return;
        ((JobScheduler) c.getSystemService(Context.JOB_SCHEDULER_SERVICE)).cancel(Scheduler.RETRY); // this is that check
        Scheduler.now(c, Scheduler.NOW, 0);
    }
}
