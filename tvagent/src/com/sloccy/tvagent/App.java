package com.sloccy.tvagent;

import android.app.Application;

import java.io.File;
import java.io.FileWriter;
import java.io.PrintWriter;
import java.io.StringWriter;
import java.nio.file.Files;

/**
 * Remembers an uncaught crash in a file, so the next check can tell the server and keep the stack
 * trace in the log: a process that dies cannot say anything itself.
 */
public final class App extends Application {
    @Override
    public void onCreate() {
        super.onCreate();
        Puppet.init(this);
        final Thread.UncaughtExceptionHandler previous = Thread.getDefaultUncaughtExceptionHandler();
        final File f = new File(getFilesDir(), "crash.txt");
        Thread.setDefaultUncaughtExceptionHandler((t, e) -> {
            try (PrintWriter w = new PrintWriter(new FileWriter(f))) {
                w.println("thread " + t.getName() + " at " + new java.util.Date());
                StringWriter sw = new StringWriter();
                e.printStackTrace(new PrintWriter(sw));
                w.println(sw);
            } catch (Exception ignored) {
                // nothing more can be done
            }
            if (previous != null) previous.uncaughtException(t, e);
        });
    }

    /** The text of a crash that has not been reported yet, removed once read. Null when there is none. */
    static String takeCrash(android.content.Context c) {
        File f = new File(c.getFilesDir(), "crash.txt");
        if (!f.exists()) return null;
        try {
            String s = new String(Files.readAllBytes(f.toPath()), java.nio.charset.StandardCharsets.UTF_8);
            //noinspection ResultOfMethodCallIgnored
            f.delete();
            return s;
        } catch (Exception e) {
            return null;
        }
    }
}
