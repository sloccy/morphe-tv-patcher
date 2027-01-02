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
        final String[] nav; // menu entries to click through after opening (the puppeteer only)

        Attempt(String how, Intent intent) {
            this(how, intent, null);
        }

        Attempt(String how, Intent intent, String[] nav) {
            this.how = how;
            this.intent = intent;
            this.nav = nav;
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

    /**
     * Whether something real opens for this intent. TV firmware often answers a phone settings action with a stub that
     * opens and closes at once (this one does for battery optimisation, data saver and default apps), or leaves the
     * choice to a picker; neither counts.
     */
    private static boolean resolves(Context c, Intent i) {
        android.content.pm.ResolveInfo ri = c.getPackageManager().resolveActivity(i, 0);
        if (ri == null || ri.activityInfo == null) return false;
        String n = ri.activityInfo.name;
        return !n.contains("Stub") && !n.endsWith("ResolverActivity");
    }

    /** The ways to open an access, best first: the standard screens, then what this TV was found to have, then App info. */
    static List<Attempt> attempts(Context c, Accesses.Access a) {
        return attempts(c, a, false);
    }

    /**
     * forPuppet adds the way only the accessibility service can do: open Settings and click through its menus.
     * Without it, the last resort just opens Settings' front page, and the path to follow is shown to the person.
     */
    static List<Attempt> attempts(Context c, Accesses.Access a, boolean forPuppet) {
        List<Attempt> out = new ArrayList<>();
        for (Intent i : a.intents) {
            if (resolves(c, i)) out.add(new Attempt("the standard screen", i));
        }
        Uri me = Uri.parse("package:" + c.getPackageName());
        for (ComponentName cn : find(c, a)) {
            out.add(new Attempt(cn.getShortClassName().replaceFirst("^.*\\.", ""),
                    new Intent().setComponent(cn).setData(me).putExtra(Settings.EXTRA_APP_PACKAGE, c.getPackageName())));
        }
        if (a.nav != null) {
            // special accesses live under Apps -> Special app access, not under the app itself: from the Apps page it is one step in
            Intent apps = new Intent(Settings.ACTION_MANAGE_APPLICATIONS_SETTINGS);
            Intent home = new Intent(Settings.ACTION_SETTINGS);
            if (forPuppet) {
                // from Settings' front page is the route that has been seen to work on a real TV; the Apps page is the shortcut
                if (resolves(c, home)) out.add(new Attempt("clicking through the Settings menus", home, a.nav));
                if (resolves(c, apps)) out.add(new Attempt("clicking through from the Apps page", apps, java.util.Arrays.copyOfRange(a.nav, 1, a.nav.length)));
            } else {
                if (resolves(c, apps)) out.add(new Attempt("the Apps page (then Special app access)", apps));
                if (resolves(c, home)) out.add(new Attempt("Settings (follow the path shown)", home));
            }
        }
        if (a.key.equals("puppet") && !forPuppet) { // Android 11's own Accessibility screen closes at once when it is opened from outside
            Intent home = new Intent(Settings.ACTION_SETTINGS);
            if (resolves(c, home)) out.add(new Attempt("Settings (follow the path shown)", home));
        }
        // the app's own info page comes last, and only for a person: the special accesses are not on it, so there is
        // nothing there for the puppeteer to switch
        if (!forPuppet && !a.key.equals("appinfo")) {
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

    /** Opens it afresh: without "clear", Android shows the page Settings was left on, wherever that was. */
    static Intent newTask(Intent i) {
        return new Intent(i).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_CLEAR_TASK);
    }
}
