package com.sloccy.tvagent;

import android.accessibilityservice.AccessibilityService;
import android.app.PendingIntent;
import android.app.job.JobInfo;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.IntentFilter;
import android.content.pm.PackageInstaller;

/**
 * Everything the app uses that is newer than the oldest Android it installs on (11, API 30: the NVIDIA Shield).
 * Every method here must only be called behind a check of Build.VERSION.SDK_INT for the level in its comment.
 *
 * It is one file so CI can check that: this file is compiled against the normal platform and all the others
 * against API 30, so a newer call written anywhere else fails the build.
 */
final class Newer {
    private Newer() {}

    /** API 31. */
    static void noUserAction(PackageInstaller.SessionParams p) {
        p.setRequireUserAction(PackageInstaller.SessionParams.USER_ACTION_NOT_REQUIRED);
    }

    /** API 31. */
    static int mutableFlag() {
        return PendingIntent.FLAG_MUTABLE;
    }

    /** API 31. */
    static void expedite(JobInfo.Builder b) {
        b.setExpedited(true);
    }

    /** API 33. */
    static void fromStore(PackageInstaller.SessionParams p) {
        p.setPackageSource(PackageInstaller.PACKAGE_SOURCE_STORE);
    }

    /** API 33. */
    static void registerNotExported(Context c, BroadcastReceiver r, IntentFilter f) {
        c.registerReceiver(r, f, Context.RECEIVER_NOT_EXPORTED);
    }

    /** API 33. */
    static void pressOk(AccessibilityService s) {
        s.performGlobalAction(AccessibilityService.GLOBAL_ACTION_DPAD_CENTER);
    }

    /** API 33. */
    static void pressDown(AccessibilityService s) {
        s.performGlobalAction(AccessibilityService.GLOBAL_ACTION_DPAD_DOWN);
    }
}
