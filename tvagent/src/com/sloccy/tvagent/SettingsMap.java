package com.sloccy.tvagent;

import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.pm.ActivityInfo;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.net.Uri;
import android.provider.Settings;

import java.util.ArrayList;
import java.util.List;
import java.util.regex.Pattern;

/**
 * Finds out what this TV's settings really offer, instead of guessing from the standard intents
 * (which TV firmware often implements as a screen that closes at once, or not at all).
 */
final class SettingsMap {
    private SettingsMap() {}

    private static final String[] PACKAGES = {
            "com.android.tv.settings", "com.google.android.tv.settings", "com.android.settings",
            "com.google.android.permissioncontroller", "com.android.permissioncontroller",
            "com.google.android.packageinstaller", "com.android.packageinstaller"};

    /** One way of opening a screen. */
    static final class Attempt {
        final String how;
        final Intent intent;

        Attempt(String how, Intent intent) {
            this.how = how;
            this.intent = intent;
        }
    }

    /** Every enabled, exported activity with no permission requirement in the settings packages: "package/class". */
    static List<String> screens(Context c) {
        List<String> out = new ArrayList<>();
        PackageManager pm = c.getPackageManager();
        for (String p : PACKAGES) {
            try {
                PackageInfo pi = pm.getPackageInfo(p, PackageManager.GET_ACTIVITIES);
                if (pi.activities == null) continue;
                for (ActivityInfo ai : pi.activities) {
                    if (ai.exported && ai.enabled && ai.permission == null) out.add(p + "/" + ai.name);
                }
            } catch (PackageManager.NameNotFoundException ignored) {
                // this TV does not have that package
            }
        }
        return out;
    }

    /** The activities of the settings packages that look like where this access lives. */
    static List<ComponentName> find(Context c, Accesses.Access a) {
        Pattern p = Pattern.compile(a.pattern, Pattern.CASE_INSENSITIVE);
        List<ComponentName> out = new ArrayList<>();
        for (String s : screens(c)) {
            int slash = s.indexOf('/');
            String cls = s.substring(slash + 1);
            if (p.matcher(cls).find()) out.add(new ComponentName(s.substring(0, slash), cls));
        }
        return out;
    }

    private static boolean resolves(Context c, Intent i) {
        return i.resolveActivity(c.getPackageManager()) != null;
    }

    /** The ways to open an access, best first: the standard screens, then what this TV was found to have, then App info. */
    static List<Attempt> attempts(Context c, Accesses.Access a) {
        List<Attempt> out = new ArrayList<>();
        for (Intent i : a.intents) {
            if (resolves(c, i)) out.add(new Attempt("the standard screen", i));
        }
        Uri me = Uri.parse("package:" + c.getPackageName());
        for (ComponentName cn : find(c, a)) {
            out.add(new Attempt(cn.getShortClassName().replaceFirst("^.*\\.", ""),
                    new Intent().setComponent(cn).setData(me).putExtra(Settings.EXTRA_APP_PACKAGE, c.getPackageName())));
        }
        if (!a.key.equals("appinfo")) {
            Intent info = new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, me);
            if (resolves(c, info)) out.add(new Attempt("the app's info page", info));
        }
        return out;
    }

    /** For the debug log: what was found for each access, then every settings screen there is. */
    static String describe(Context c, boolean everything) {
        StringBuilder b = new StringBuilder("settings screens this TV offers for each access:\n");
        for (Accesses.Access a : Accesses.all(c)) {
            List<Attempt> at = attempts(c, a);
            b.append("  ").append(a.key).append(": ");
            for (int i = 0; i < at.size(); i++) b.append(i == 0 ? "" : " | ").append(at.get(i).how);
            b.append(at.isEmpty() ? "NONE" : "").append('\n');
        }
        if (everything) {
            b.append("all exported settings activities:\n");
            for (String s : screens(c)) b.append("  ").append(s).append('\n');
        }
        return b.toString();
    }

    static Intent newTask(Intent i) {
        return new Intent(i).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
    }
}
