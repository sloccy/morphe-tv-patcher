package com.sloccy.tvagent;

import java.io.ByteArrayOutputStream;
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
