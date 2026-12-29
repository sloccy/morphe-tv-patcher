package com.sloccy.tvagent;

/**
 * Whether the app on the TV is the version the server wants. The patches name some versions in text
 * Android never reports ("13.2.2 build 27250": Android says versionName "13.2.2", versionCode 27250), so the
 * server also sends the patched APK's own versionName and versionCode and those are what is compared.
 * An older server sends only the label, which is then compared as it always was.
 */
final class Versions {
    private Versions() {}

    /** @param wantName the patched APK's versionName ("" from an older server); wantCode its versionCode (0 if unknown) */
    static boolean same(String haveName, long haveCode, String wantName, long wantCode, String label) {
        if (wantName == null || wantName.isEmpty()) return haveName.equals(label);
        return haveName.equals(wantName) && (wantCode == 0 || haveCode == wantCode);
    }

    /** What to call the installed version: the server's own name for it when it is the wanted one. */
    static String shown(String haveName, long haveCode, String wantName, long wantCode, String label) {
        return same(haveName, haveCode, wantName, wantCode, label) ? label : haveName;
    }
}
