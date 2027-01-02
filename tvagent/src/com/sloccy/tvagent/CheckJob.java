package com.sloccy.tvagent;

import android.app.job.JobParameters;
import android.app.job.JobService;

import java.util.concurrent.atomic.AtomicInteger;

/** Runs a check in the background: every interval, after boot, and a few minutes after one that could not get through. */
public final class CheckJob extends JobService {
    private static final int MAX_RETRIES = 3;
    private static final AtomicInteger AT_WORK = new AtomicInteger();

    /** Whether a check runs as a job. Counted on the main thread, where the alarm arrives too, so neither can overtake the other. */
    static boolean atWork() { return AT_WORK.get() > 0; }

    @Override
    public boolean onStartJob(JobParameters p) {
        final int id = p.getJobId();
        AT_WORK.incrementAndGet();
        new Thread(() -> {
            try {
                if (!Checker.running()) check(id); // else one is at work: asking for a retry here would stop it if it is the retry
            } finally {
                AT_WORK.decrementAndGet();
                jobFinished(p, false);
            }
        }, "check").start();
        return true;
    }

    private void check(int id) {
        Prefs prefs = new Prefs(this);
        String why = id == Scheduler.PERIODIC ? "scheduled" : id == Scheduler.NOW ? "after boot or pairing" : "retry";
        Scheduler.forgetSoon(this);
        boolean ok;
        try {
            ok = Checker.run(this, why + " (job " + id + ")", false, null);
        } catch (Throwable t) {
            ok = false;
        }
        // a check that could not reach the server is tried again soon, a few times, before waiting for the next period
        int tries = prefs.getInt("retries", 0);
        if (!ok && prefs.getInt("server_fails", 0) > 0 && tries < MAX_RETRIES) {
            prefs.putInt("retries", tries + 1);
            Scheduler.now(this, Scheduler.RETRY, (5L << tries) * 60_000L);
        } else if (ok || prefs.getInt("server_fails", 0) == 0) {
            prefs.putInt("retries", 0);
            // A TV that was just paired gets its apps as soon as they are picked and built, not at the next period: whoever set it
            // up is probably still picking. Not after a failure that would put the same question on the screen every time.
            boolean empty = prefs.get("items_json").length() < 3;
            if (prefs.justPaired() && (empty || ok || !Puppet.connected)) Scheduler.now(this, Scheduler.RETRY, empty ? 60_000L : 2 * 60_000L);
            else if (Scheduler.putOff(this, prefs)) prefs.remove("put_off");
            else if (prefs.getInt("preparing", 0) > 0) Scheduler.now(this, Scheduler.RETRY, 10 * 60_000L);
        }
        Scheduler.armAlarm(this, prefs);
    }

    @Override
    public boolean onStopJob(JobParameters p) {
        return true; // Android cut it short (time limit, no network): again soon. A download goes on where it was.
    }
}
