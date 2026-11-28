package com.sloccy.tvagent;

import android.content.Context;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.InputStreamReader;
import java.io.OutputStreamWriter;
import java.io.PrintWriter;
import java.io.StringWriter;
import java.nio.charset.StandardCharsets;
import java.text.SimpleDateFormat;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.Date;
import java.util.List;
import java.util.Locale;

/**
 * The debug log. Every check writes one file under files/logs/, keeping the newest few and capping
 * the total, so there is always something to read (and to send) when a check goes wrong. Secrets
 * are blanked before anything is written.
 */
final class AgentLog {
    private static final int KEEP_RUNS = 12;
    private static final long MAX_TOTAL = 1024 * 1024;
    private static final Object LOCK = new Object();

    private final File dir;
    private boolean discard;
    private final List<String> secrets = new ArrayList<>();
    private StringBuilder current = new StringBuilder();
    private File currentFile;
    private final SimpleDateFormat stamp = new SimpleDateFormat("yyyy-MM-dd HH:mm:ss.SSS", Locale.US);
    private final SimpleDateFormat fileStamp = new SimpleDateFormat("yyyyMMdd-HHmmss", Locale.US);

    AgentLog(Context c) {
        dir = new File(c.getFilesDir(), "logs");
        //noinspection ResultOfMethodCallIgnored
        dir.mkdirs();
    }

    /** A log that keeps nothing, for code that runs all day and must not grow without end. */
    static AgentLog discarding(Context c) {
        AgentLog l = new AgentLog(c);
        l.discard = true;
        return l;
    }

    /** Anything passed here is replaced by *** wherever it appears in the log from now on. */
    void hide(String secret) {
        if (secret != null && secret.length() >= 6 && !secrets.contains(secret)) secrets.add(secret);
    }

    /** Starts a new log file for one check and writes the device header at its top. */
    void begin(String why, String header) {
        synchronized (LOCK) {
            current = new StringBuilder();
            currentFile = new File(dir, "run-" + fileStamp.format(new Date()) + ".log");
            line("=== check started: " + why);
            for (String l : header.split("\n")) line(l);
        }
    }

    void line(String s) {
        if (discard) return;
        synchronized (LOCK) {
            String text = redact(stamp.format(new Date()) + "  " + s);
            current.append(text).append('\n');
            flush();
        }
    }

    void error(String s, Throwable t) {
        StringWriter w = new StringWriter();
        t.printStackTrace(new PrintWriter(w));
        line("ERROR " + s + ": " + t);
        for (String l : w.toString().split("\n")) line("    " + l);
    }

    /** The log of the check in progress (or the last one). */
    String currentText() {
        synchronized (LOCK) {
            return current.toString();
        }
    }

    /** Every kept log, oldest first, as one text: what "send debug log" and the Logs screen show. */
    String allText() {
        synchronized (LOCK) {
            StringBuilder out = new StringBuilder();
            for (File f : files()) {
                out.append("##### ").append(f.getName()).append('\n').append(read(f)).append('\n');
            }
            return out.toString();
        }
    }

    File currentFile() { return currentFile; }

    void clear() {
        synchronized (LOCK) {
            for (File f : files()) //noinspection ResultOfMethodCallIgnored
                f.delete();
            current = new StringBuilder();
        }
    }

    private String redact(String s) {
        for (String x : secrets) s = s.replace(x, "***");
        return s;
    }

    private void flush() {
        if (currentFile == null) return;
        try (OutputStreamWriter w = new OutputStreamWriter(new FileOutputStream(currentFile), StandardCharsets.UTF_8)) {
            w.write(current.toString());
        } catch (Exception ignored) {
            // nowhere else to say so
        }
        trim();
    }

    private List<File> files() {
        File[] fs = dir.listFiles((d, n) -> n.startsWith("run-") && n.endsWith(".log"));
        if (fs == null) return new ArrayList<>();
        Arrays.sort(fs, (a, b) -> a.getName().compareTo(b.getName()));
        List<File> l = new ArrayList<>();
        Collections.addAll(l, fs);
        return l;
    }

    private void trim() {
        List<File> fs = files();
        while (fs.size() > KEEP_RUNS) fs.remove(0).delete();
        long total = 0;
        for (File f : fs) total += f.length();
        while (total > MAX_TOTAL && fs.size() > 1) {
            File f = fs.remove(0);
            total -= f.length();
            //noinspection ResultOfMethodCallIgnored
            f.delete();
        }
    }

    private static String read(File f) {
        try (BufferedReader r = new BufferedReader(new InputStreamReader(new FileInputStream(f), StandardCharsets.UTF_8))) {
            StringBuilder b = new StringBuilder();
            char[] buf = new char[8192];
            int n;
            while ((n = r.read(buf)) > 0) b.append(buf, 0, n);
            return b.toString();
        } catch (Exception e) {
            return "(unreadable: " + e + ")";
        }
    }
}
