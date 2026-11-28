package com.sloccy.tvagent;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;

/** Plain HttpURLConnection, with every request and its outcome written to the debug log. */
final class Http {
    private Http() {}

    static final class Reply {
        int code;
        String body = "";
        long ms;
        boolean ok() { return code >= 200 && code < 300; }
    }

    /** One JSON (or text) request. A network failure is thrown; an HTTP error is a Reply with its code. */
    static Reply request(AgentLog log, String method, String url, String token, String body, String contentType,
                         String... headers) throws Exception {
        return send(log, false, method, url, token, body, contentType, headers);
    }

    /** A GET that is only written to the log when it fails: for a request repeated every few seconds. */
    static Reply getJsonQuiet(AgentLog log, String url, String token) throws Exception {
        return send(log, true, "GET", url, token, null, null);
    }

    private static Reply send(AgentLog log, boolean quiet, String method, String url, String token, String body, String contentType,
                              String... headers) throws Exception {
        long t0 = System.currentTimeMillis();
        HttpURLConnection c = (HttpURLConnection) new URL(url).openConnection();
        try {
            c.setRequestMethod(method);
            c.setConnectTimeout(15000);
            c.setReadTimeout(60000);
            c.setUseCaches(false);
            c.setRequestProperty("Accept", "application/json");
            if (token != null && !token.isEmpty()) c.setRequestProperty("Authorization", "Bearer " + token);
            for (int i = 0; i + 1 < headers.length; i += 2) c.setRequestProperty(headers[i], headers[i + 1]);
            if (body != null) {
                byte[] b = body.getBytes(StandardCharsets.UTF_8);
                c.setDoOutput(true);
                c.setRequestProperty("Content-Type", contentType);
                c.setFixedLengthStreamingMode(b.length);
                try (OutputStream o = c.getOutputStream()) { o.write(b); }
            }
            Reply r = new Reply();
            r.code = c.getResponseCode();
            InputStream in = r.code >= 400 ? c.getErrorStream() : c.getInputStream();
            r.body = in == null ? "" : readAll(in, 4 << 20);
            r.ms = System.currentTimeMillis() - t0;
            String shown = r.ok() ? "" : "  body: " + clip(r.body, 1500);
            if (!quiet || !r.ok()) log.line("HTTP " + method + " " + url + " -> " + r.code + " (" + r.ms + " ms, " + r.body.length() + " bytes)" + shown);
            return r;
        } catch (Exception e) {
            log.line("HTTP " + method + " " + url + " FAILED after " + (System.currentTimeMillis() - t0) + " ms: " + e);
            throw e;
        } finally {
            c.disconnect();
        }
    }

    /** A GET that may be held by the server for a minute: no log, and a read timeout to match. */
    static Reply waitGet(String url, String token, int readTimeoutMs) throws Exception {
        HttpURLConnection c = (HttpURLConnection) new URL(url).openConnection();
        try {
            c.setConnectTimeout(15000);
            c.setReadTimeout(readTimeoutMs);
            c.setUseCaches(false);
            c.setRequestProperty("Authorization", "Bearer " + token);
            Reply r = new Reply();
            r.code = c.getResponseCode();
            java.io.InputStream in = r.code >= 400 ? c.getErrorStream() : c.getInputStream();
            r.body = in == null ? "" : readAll(in, 64 * 1024);
            return r;
        } finally {
            c.disconnect();
        }
    }

    static Reply getJson(AgentLog log, String url, String token, String... headers) throws Exception {
        return request(log, "GET", url, token, null, null, headers);
    }

    static Reply postJson(AgentLog log, String url, String token, String json) throws Exception {
        return request(log, "POST", url, token, json, "application/json");
    }

    /** Downloads url to dest, logging progress. Returns the number of bytes written. */
    static long download(AgentLog log, String url, String token, File dest) throws Exception {
        long t0 = System.currentTimeMillis();
        HttpURLConnection c = (HttpURLConnection) new URL(url).openConnection();
        try {
            c.setConnectTimeout(15000);
            c.setReadTimeout(60000);
            c.setUseCaches(false);
            if (token != null && !token.isEmpty()) c.setRequestProperty("Authorization", "Bearer " + token);
            int code = c.getResponseCode();
            if (code != 200) {
                InputStream e = c.getErrorStream();
                String b = e == null ? "" : readAll(e, 8192);
                log.line("HTTP GET " + url + " -> " + code + "  body: " + clip(b, 1500));
                throw new Exception("download refused: HTTP " + code + " " + clip(b, 200));
            }
            long total = c.getContentLengthLong();
            log.line("HTTP GET " + url + " -> 200, " + total + " bytes to fetch");
            long done = 0;
            int lastPct = -1;
            byte[] buf = new byte[64 * 1024];
            try (InputStream in = c.getInputStream(); FileOutputStream out = new FileOutputStream(dest)) {
                int n;
                while ((n = in.read(buf)) > 0) {
                    out.write(buf, 0, n);
                    done += n;
                    if (total > 0) {
                        int pct = (int) (done * 10 / total) * 10;
                        if (pct != lastPct) {
                            lastPct = pct;
                            log.line("  downloaded " + pct + "% (" + done + " of " + total + ")");
                        }
                    }
                }
            }
            if (total > 0 && done != total) throw new Exception("download cut short: got " + done + " of " + total + " bytes");
            log.line("  download finished: " + done + " bytes in " + (System.currentTimeMillis() - t0) + " ms");
            return done;
        } catch (Exception e) {
            log.line("HTTP GET " + url + " FAILED after " + (System.currentTimeMillis() - t0) + " ms: " + e);
            throw e;
        } finally {
            c.disconnect();
        }
    }

    static String readAll(InputStream in, int max) throws Exception {
        ByteArrayOutputStream o = new ByteArrayOutputStream();
        byte[] buf = new byte[8192];
        int n;
        while ((n = in.read(buf)) > 0) {
            if (o.size() + n > max) break;
            o.write(buf, 0, n);
        }
        return o.toString("UTF-8");
    }

    static String clip(String s, int n) { return s.length() <= n ? s : s.substring(0, n) + "…"; }
}
