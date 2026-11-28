package com.sloccy.tvagent;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;

/** Receives the system's answer to an install or an uninstall and hands it to {@link Installer}. */
public final class ResultReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context c, Intent i) {
        Installer.answer(c, i);
    }
}
