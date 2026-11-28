package com.sloccy.tvagent;

import android.app.usage.UsageStatsManager;
import android.content.Context;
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
        b.append("network: ").append(network(c)).append('\n');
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
