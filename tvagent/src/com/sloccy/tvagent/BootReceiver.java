package com.sloccy.tvagent;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;

/** After a restart or an update of this app: schedule the periodic check and run one now. */
public final class BootReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context c, Intent i) {
        Prefs prefs = new Prefs(c);
        if (!prefs.paired()) return;
        Scheduler.schedule(c, prefs);
        Scheduler.now(c, Scheduler.NOW, 0);
        KeepAliveService.start(c);
    }
}
