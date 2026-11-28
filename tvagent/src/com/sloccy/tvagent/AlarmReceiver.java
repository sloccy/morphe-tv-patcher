package com.sloccy.tvagent;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;

/**
 * A second way to wake up, beside the job scheduler: an alarm that is allowed to fire while the TV
 * is idle. If the system defers the job (a TV nobody opens is filed under "rare"), this still starts
 * a check, and re-arms itself for the next interval.
 */
public final class AlarmReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context c, Intent i) {
        Prefs prefs = new Prefs(c);
        if (!prefs.paired()) return;
        Scheduler.armAlarm(c, prefs);
        Scheduler.now(c, Scheduler.NOW, 0);
    }
}
