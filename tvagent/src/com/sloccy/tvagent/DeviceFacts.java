package com.sloccy.tvagent;

import android.app.AppOpsManager;
import android.app.usage.UsageEvents;
import android.app.usage.UsageStatsManager;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.media.AudioManager;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.wifi.WifiInfo;
import android.net.wifi.WifiManager;
import android.os.Build;
import android.os.PowerManager;
import android.os.StatFs;
import android.os.SystemClock;
import android.provider.Settings;

/** What the debug log says about the TV at the start of every check: the things that explain a failure. */
final class DeviceFacts {
    private DeviceFacts() {}

    static String name(Context c) {
        try {
            String n = Settings.Global.getString(c.getContentResolver(), Settings.Global.DEVICE_NAME);
            if (n != null && !n.trim().isEmpty()) return n.trim();
        } catch (Exception ignored) { /* fall through */ }
        return Build.MODEL == null ? "TV" : Build.MODEL;
    }

    static boolean playing(Context c) {
        AudioManager a = (AudioManager) c.getSystemService(Context.AUDIO_SERVICE);
        return a != null && a.isMusicActive();
    }

    static long ownVersionCode(Context c) {
        try {
            return c.getPackageManager().getPackageInfo(c.getPackageName(), 0).getLongVersionCode();
        } catch (Exception e) {
            return 0;
        }
    }

    static String header(Context c, Prefs prefs) {
        StringBuilder b = new StringBuilder();
        b.append("TV Patcher app version ").append(ownVersionCode(c)).append('\n');
        b.append("device: ").append(name(c)).append(" (").append(Build.MANUFACTURER).append(' ').append(Build.MODEL).append(")\n");
        b.append("android: ").append(Build.VERSION.RELEASE).append(" (API ").append(Build.VERSION.SDK_INT)
                .append("), security patch ").append(Build.VERSION.SECURITY_PATCH).append(", build ").append(Build.DISPLAY).append('\n');
        b.append("cpu abis: ").append(String.join(",", Build.SUPPORTED_ABIS)).append('\n');
        b.append("server: ").append(prefs.server()).append(", paired: ").append(prefs.paired())
                .append(", interval: ").append(prefs.intervalMinutes()).append(" min")
                .append(", install while playing: ").append(prefs.installWhilePlaying()).append('\n');
        try {
            StatFs fs = new StatFs(c.getCacheDir().getPath());
            b.append("free space: ").append(fs.getAvailableBytes() / (1024 * 1024)).append(" MB\n");
        } catch (Exception e) {
            b.append("free space: unknown (").append(e).append(")\n");
        }
        b.append("uptime: ").append(SystemClock.elapsedRealtime() / 60000).append(" min\n");
        PowerManager pm = (PowerManager) c.getSystemService(Context.POWER_SERVICE);
        if (pm != null) {
            b.append("screen on: ").append(pm.isInteractive()).append(", doze: ").append(pm.isDeviceIdleMode())
                    .append(", ignoring battery optimisation: ").append(pm.isIgnoringBatteryOptimizations(c.getPackageName())).append('\n');
        }
        try {
            UsageStatsManager u = (UsageStatsManager) c.getSystemService(Context.USAGE_STATS_SERVICE);
            if (u != null) b.append("standby bucket: ").append(u.getAppStandbyBucket()).append(" (10 active, 20 working set, 30 frequent, 40 rare, 45 restricted)\n");
        } catch (Exception ignored) { /* not available */ }
        b.append("may install apps: ").append(c.getPackageManager().canRequestPackageInstalls()).append('\n');
        b.append("playing now: ").append(playing(c)).append('\n');
        boolean usage = usageAccess(c);
        b.append("puppeteer (accessibility service): ").append(Puppet.connected ? "running, app in front: " + Puppet.front : "not running")
                .append(", in Android's enabled list: ").append(Accesses.puppetEnabled(c))
                .append(", restricted settings: ").append(restrictedSettings(c))
                .append(", installed by: ").append(installer(c)).append('\n');
        b.append("usage access: ").append(usage).append(usage ? ", app in front: " + foregroundPackage(c) : " (updates wait while anything plays)").append('\n');
        b.append("unused-app hibernation exempt: ").append(hibernationExempt(c)).append('\n');
        b.append("access: install apps ").append(canInstall(c)).append(", usage ").append(usage)
                .append(", battery ").append(batteryExempt(c)).append(", notifications ").append(notificationsAllowed(c))
                .append(", overlay ").append(canDrawOverlays(c)).append(", exact alarms ").append(canScheduleExactAlarms(c))
                .append(", write settings ").append(canWriteSettings(c)).append(", background data ").append(backgroundDataAllowed(c)).append('\n');
        b.append("kept connected to the server: ").append(prefs.keepAlive()).append(", last answer ")
                .append(prefs.getLong("keepalive_ok_at", 0) == 0 ? "never" : ((System.currentTimeMillis() - prefs.getLong("keepalive_ok_at", 0)) / 1000) + " s ago")
                .append(", errors in a row: ").append(prefs.getInt("keepalive_errors", 0)).append('\n');
        b.append("network: ").append(network(c)).append('\n');
        b.append(SettingsMap.describe(c, false));
        return b.toString();
    }

    private static String network(Context c) {
        try {
            ConnectivityManager cm = (ConnectivityManager) c.getSystemService(Context.CONNECTIVITY_SERVICE);
            Network n = cm.getActiveNetwork();
            if (n == null) return "none";
            NetworkCapabilities nc = cm.getNetworkCapabilities(n);
            if (nc == null) return "unknown";
            StringBuilder b = new StringBuilder();
            if (nc.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)) b.append("wifi");
            else if (nc.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)) b.append("ethernet");
            else b.append("other");
            b.append(nc.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED) ? ", validated" : ", NOT validated");
            WifiManager wm = (WifiManager) c.getApplicationContext().getSystemService(Context.WIFI_SERVICE);
            if (wm != null && nc.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)) {
                WifiInfo wi = wm.getConnectionInfo();
                if (wi != null) b.append(", rssi ").append(wi.getRssi()).append(" dBm, ").append(wi.getFrequency()).append(" MHz, ")
                        .append(wi.getLinkSpeed()).append(" Mbps");
            }
            return b.toString();
        } catch (Exception e) {
            return "unknown (" + e + ")";
        }
    }

    /** The app's standby bucket: 10 active, 20 working set, 30 frequent, 40 rare, 45 restricted. 0 = unknown. */
    static int standbyBucket(Context c) {
        try {
            UsageStatsManager u = (UsageStatsManager) c.getSystemService(Context.USAGE_STATS_SERVICE);
            return u == null ? 0 : u.getAppStandbyBucket();
        } catch (Exception e) {
            return 0;
        }
    }

    static boolean batteryExempt(Context c) {
        PowerManager pm = (PowerManager) c.getSystemService(Context.POWER_SERVICE);
        return pm != null && pm.isIgnoringBatteryOptimizations(c.getPackageName());
    }

    /** Whether the person has given this app "Usage access", which is what lets it see the app in front. */
    static boolean usageAccess(Context c) {
        try {
            AppOpsManager ops = (AppOpsManager) c.getSystemService(Context.APP_OPS_SERVICE);
            return ops != null && ops.unsafeCheckOpNoThrow(AppOpsManager.OPSTR_GET_USAGE_STATS, android.os.Process.myUid(),
                    c.getPackageName()) == AppOpsManager.MODE_ALLOWED;
        } catch (Exception e) {
            return false;
        }
    }

    /** Packages that are the TV doing nothing: the launchers (whichever are installed) and the screensaver. */
    static java.util.Set<String> quietPackages(Context c) {
        java.util.Set<String> q = new java.util.HashSet<>();
        q.add("com.google.android.apps.tv.dreamx");
        q.add("com.google.android.tvlauncher");
        q.add("com.google.android.apps.tv.launcherx");
        try {
            Intent home = new Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME);
            for (android.content.pm.ResolveInfo ri : c.getPackageManager().queryIntentActivities(home, 0)) q.add(ri.activityInfo.packageName);
        } catch (Exception ignored) {
            // the fixed names above still apply
        }
        return q;
    }

    /** Whether someone is watching right now: no Android dialog may be shown over the screen when this is true. */
    static boolean viewing(Context c) {
        return PuppetRules.viewing(screenOn(c), playing(c), foregroundPackage(c), quietPackages(c), c.getPackageName());
    }

    static boolean screenOn(Context c) {
        PowerManager pm = (PowerManager) c.getSystemService(Context.POWER_SERVICE);
        return pm != null && pm.isInteractive();
    }

    /**
     * The package whose screen is in front right now, or null (nothing, or the TV is off). Read from
     * the last quarter hour of usage events: the app whose last event is "resumed", unless it was
     * paused or stopped after that or the screen went off. Needs usage access.
     */
    static String foregroundPackage(Context c) {
        if (Puppet.connected) return Puppet.front; // the accessibility service sees every window change
        try {
            UsageStatsManager u = (UsageStatsManager) c.getSystemService(Context.USAGE_STATS_SERVICE);
            if (u == null) return null;
            long end = System.currentTimeMillis();
            UsageEvents events = u.queryEvents(end - 15 * 60_000L, end);
            UsageEvents.Event e = new UsageEvents.Event();
            String front = null;
            while (events.hasNextEvent()) {
                events.getNextEvent(e);
                switch (e.getEventType()) {
                    case UsageEvents.Event.ACTIVITY_RESUMED:
                        front = e.getPackageName();
                        break;
                    case UsageEvents.Event.ACTIVITY_PAUSED:
                    case UsageEvents.Event.ACTIVITY_STOPPED:
                        if (e.getPackageName().equals(front)) front = null;
                        break;
                    case UsageEvents.Event.SCREEN_NON_INTERACTIVE:
                        front = null;
                        break;
                    default:
                        break;
                }
            }
            return front;
        } catch (Exception ex) {
            return null;
        }
    }

    /** Android may pause an app nobody opens for months (hibernation). True when this one is exempt. */
    static boolean hibernationExempt(Context c) {
        try {
            return c.getPackageManager().isAutoRevokeWhitelisted();
        } catch (Exception e) {
            return false;
        }
    }

    /** What Android's "restricted settings" check says about this app: allowed, blocked, unknown or not applicable (before Android 13). */
    static String restrictedSettings(Context c) {
        int mode = -1;
        try {
            AppOpsManager ops = (AppOpsManager) c.getSystemService(Context.APP_OPS_SERVICE);
            mode = ops.unsafeCheckOpNoThrow("android:access_restricted_settings", android.os.Process.myUid(), c.getPackageName());
        } catch (Exception e) {
            // an app is not allowed to read this (it needs a system permission); the service being on is the answer
        }
        return PuppetRules.restricted(Build.VERSION.SDK_INT, mode);
    }

    /** The package that installed this app, or "unknown". */
    static String installer(Context c) {
        try {
            String by = c.getPackageManager().getInstallSourceInfo(c.getPackageName()).getInstallingPackageName();
            return by == null ? "none (a file)" : by;
        } catch (Exception e) {
            return "unknown";
        }
    }

    static boolean canDrawOverlays(Context c) {
        try {
            return Settings.canDrawOverlays(c);
        } catch (Exception e) {
            return false;
        }
    }

    static boolean canScheduleExactAlarms(Context c) {
        try {
            android.app.AlarmManager am = (android.app.AlarmManager) c.getSystemService(Context.ALARM_SERVICE);
            return am != null && am.canScheduleExactAlarms();
        } catch (Exception e) {
            return false;
        }
    }

    static boolean canWriteSettings(Context c) {
        try {
            return Settings.System.canWrite(c);
        } catch (Exception e) {
            return false;
        }
    }

    static boolean notificationsAllowed(Context c) {
        try {
            return ((android.app.NotificationManager) c.getSystemService(Context.NOTIFICATION_SERVICE)).areNotificationsEnabled();
        } catch (Exception e) {
            return false;
        }
    }

    /** Data Saver: false when it would stop this app using the network in the background. */
    static boolean backgroundDataAllowed(Context c) {
        try {
            ConnectivityManager cm = (ConnectivityManager) c.getSystemService(Context.CONNECTIVITY_SERVICE);
            return cm.getRestrictBackgroundStatus() != ConnectivityManager.RESTRICT_BACKGROUND_STATUS_ENABLED;
        } catch (Exception e) {
            return true;
        }
    }

    static boolean canInstall(Context c) {
        return c.getPackageManager().canRequestPackageInstalls();
    }

    static String version(Context c, String pkg) {
        try {
            return c.getPackageManager().getPackageInfo(pkg, 0).versionName;
        } catch (PackageManager.NameNotFoundException e) {
            return "";
        }
    }
}
