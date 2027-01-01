package com.sloccy.tvagent;

/** Waits measured with the wall clock, which a TV sets anew when it gets the time from the network. */
final class Clock {
    private Clock() {}

    /** Milliseconds since at. A moment in the future was noted with a wrong clock: that wait is over, or it could last years. */
    static long elapsed(long at, long now) {
        return at > now ? Long.MAX_VALUE / 2 : now - at;
    }
}
