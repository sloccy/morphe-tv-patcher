package com.sloccy.tvagent;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.List;
import java.util.Set;
import java.util.function.Consumer;

/**
 * A download that survives being interrupted. What has arrived is kept in a .part file, and the next
 * attempt, in this check or a later one, asks only for the rest: a TV on weak Wi-Fi, or one that
 * Android stops after a few minutes, still gets a big app in the end. The file is only given its
 * name once its SHA-256 is the expected one. No Android classes, so the server's tests run it.
 */
final class Download {
    private Download() {}

    /** The server said no: asking again straight away would not change that. */
    static final class Refused extends IOException {
        Refused(String why) { super(why); }
    }

    /** The server is there and will have the file later: nothing is wrong, and asking a few times now does not help. */
    static final class Later extends IOException {
        final long seconds;

        Later(String why, long seconds) {
            super(why);
            this.seconds = seconds;
        }
    }

    static File part(File dest) { return new File(dest.getPath() + ".part"); }

    /** The downloads in dir, finished or not, that are of none of these checksums. */
    static List<File> leftovers(File dir, Set<String> keep) {
        List<File> out = new ArrayList<>();
        File[] all = dir.listFiles();
        if (all == null) return out;
        for (File f : all) {
            String n = f.getName();
            if (n.endsWith(".part")) n = n.substring(0, n.length() - 5);
            if (n.endsWith(".apk") && !keep.contains(n.substring(0, n.length() - 4))) out.add(f);
        }
        return out;
    }

    /** Fetches url to dest, going on after interruptions. pauseMs is the wait before the second attempt; it doubles. */
    static void fetch(Consumer<String> log, String url, String token, File dest, String sha256, int attempts, long pauseMs) throws Exception {
        File part = part(dest);
        boolean clean = false; // whether a wrong checksum has already been answered with a fresh start
        for (int n = 1; ; n++) {
            try {
                long resumed = more(log, url, token, part);
                String got = sha256(part);
                if (got.equals(sha256)) {
                    delete(dest);
                    if (!part.renameTo(dest)) throw new IOException("could not rename " + part.getName());
                    log.accept("    checksum ok " + sha256);
                    return;
                }
                delete(part);
                String why = "the download is corrupt or was changed on the way: sha256 is " + got + ", expected " + sha256;
                if (resumed == 0 || clean) throw new Refused(why);
                clean = true; // the kept piece may have been the bad one
                log.accept("  " + why + "; starting over");
            } catch (Refused | Later e) {
                throw e;
            } catch (IOException e) {
                log.accept("  download interrupted after " + part.length() + " bytes: " + e);
                if (n >= attempts) throw new IOException("the download stopped " + n + " times, the last time after " + part.length() + " bytes; the next check goes on from there (" + e.getMessage() + ")", e);
                Thread.sleep(pauseMs << (n - 1));
            }
        }
    }

    /** One request for what is missing from part. Returns how many bytes were already there. */
    private static long more(Consumer<String> log, String url, String token, File part) throws IOException {
        long t0 = System.currentTimeMillis();
        long have = part.length();
        HttpURLConnection c = (HttpURLConnection) new URL(url).openConnection();
        try {
            c.setConnectTimeout(15000);
            c.setReadTimeout(60000);
            c.setUseCaches(false);
            c.setRequestProperty("Accept-Encoding", "identity"); // compressed on the way, the byte counts would not match
            if (token != null && !token.isEmpty()) c.setRequestProperty("Authorization", "Bearer " + token);
            if (have > 0) c.setRequestProperty("Range", "bytes=" + have + "-");
            int code = c.getResponseCode();
            if (code == 416) { // nothing after what we have: complete (the checksum decides) or a leftover of something else
                log.accept("HTTP GET " + url + " -> 416, nothing left to fetch after " + have + " bytes");
                return have;
            }
            if (code == 206 && !startsAt(c.getHeaderField("Content-Range"), have)) {
                delete(part);
                throw new IOException("the server sent another part of the file than asked for");
            }
            if (code != 200 && code != 206) {
                String body = text(c.getErrorStream());
                log.accept("HTTP GET " + url + " -> " + code + "  body: " + body);
                // the server's own "come back later", not that of a proxy in front of it
                if (code == 503 && "1".equals(c.getHeaderField("X-Tv-Patcher-Building"))) {
                    throw new Later(said(body), Math.max(60, Math.min(3600, c.getHeaderFieldInt("Retry-After", 300))));
                }
                String why = "download refused: HTTP " + code + " " + said(body);
                if (code >= 500 || code == 429 || code == 408) throw new IOException(why); // a proxy or server having a moment
                throw new Refused(why);
            }
            if (code == 200) have = 0; // the whole file, whatever was asked for
            long todo = c.getContentLengthLong();
            long total = todo < 0 ? -1 : have + todo;
            log.accept("HTTP GET " + url + " -> " + code + ", " + todo + " bytes to fetch" + (have > 0 ? " after the " + have + " already here" : ""));
            long done = have;
            int lastPct = -1;
            byte[] buf = new byte[64 * 1024];
            try (InputStream in = c.getInputStream(); FileOutputStream out = new FileOutputStream(part, have > 0)) {
                int n;
                while ((n = in.read(buf)) > 0) {
                    out.write(buf, 0, n);
                    done += n;
                    int pct = total > 0 ? (int) (done * 10 / total) * 10 : -1;
                    if (pct != lastPct) {
                        lastPct = pct;
                        log.accept("  downloaded " + pct + "% (" + done + " of " + total + ")");
                    }
                }
            }
            if (total >= 0 && done != total) throw new IOException("download cut short: got " + done + " of " + total + " bytes");
            log.accept("  download finished: " + done + " bytes, in " + (System.currentTimeMillis() - t0) + " ms");
            return have;
        } finally {
            c.disconnect();
        }
    }

    /** The sentence in the server's {"error":"..."}, or the answer as it is. */
    private static String said(String body) {
        int a = body.indexOf("{\"error\":\"");
        int b = body.lastIndexOf("\"}");
        return a == 0 && b > 10 ? body.substring(10, b) : body;
    }

    private static boolean startsAt(String contentRange, long at) {
        return contentRange != null && contentRange.startsWith("bytes " + at + "-");
    }

    private static String text(InputStream in) throws IOException {
        if (in == null) return "";
        ByteArrayOutputStream o = new ByteArrayOutputStream();
        byte[] buf = new byte[200];
        int n = in.read(buf);
        if (n > 0) o.write(buf, 0, n);
        in.close();
        return o.toString("UTF-8").trim();
    }

    private static void delete(File f) throws IOException {
        if (f.exists() && !f.delete()) throw new IOException("could not delete " + f.getName());
    }

    static String sha256(File f) throws Exception {
        MessageDigest d = MessageDigest.getInstance("SHA-256");
        try (InputStream in = new FileInputStream(f)) {
            byte[] buf = new byte[64 * 1024];
            int n;
            while ((n = in.read(buf)) > 0) d.update(buf, 0, n);
        }
        StringBuilder s = new StringBuilder();
        for (byte b : d.digest()) s.append(String.format("%02x", b));
        return s.toString();
    }
}
