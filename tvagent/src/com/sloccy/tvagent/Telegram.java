package com.sloccy.tvagent;

import java.io.ByteArrayOutputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.UUID;

/**
 * Sends messages straight from the TV, so they arrive when the server is down, which is exactly
 * when they are needed. The bot token is hidden from the log, and from any error text.
 */
final class Telegram {
    private final Prefs prefs;
    private final AgentLog log;

    Telegram(Prefs p, AgentLog l) {
        prefs = p;
        log = l;
        l.hide(p.telegramToken());
    }

    boolean ready() { return prefs.telegramConfigured(); }

    /** Returns null when sent, else why not. */
    String message(String text) {
        if (!ready()) return "Telegram is not set up on this TV";
        try {
            String body = "chat_id=" + enc(prefs.telegramChat()) + "&text=" + enc(clip(text, 3900));
            return post("sendMessage", body.getBytes(StandardCharsets.UTF_8), "application/x-www-form-urlencoded");
        } catch (Exception e) {
            return e.toString().replace(prefs.telegramToken(), "***");
        }
    }

    /** Sends a text file with a caption. Returns null when sent, else why not. */
    String document(String filename, String content, String caption) {
        if (!ready()) return "Telegram is not set up on this TV";
        try {
            String boundary = "----tvagent" + UUID.randomUUID().toString().replace("-", "");
            ByteArrayOutputStream o = new ByteArrayOutputStream();
            field(o, boundary, "chat_id", prefs.telegramChat());
            field(o, boundary, "caption", clip(caption, 1000));
            o.write(("--" + boundary + "\r\nContent-Disposition: form-data; name=\"document\"; filename=\"" + filename
                    + "\"\r\nContent-Type: text/plain\r\n\r\n").getBytes(StandardCharsets.UTF_8));
            o.write(content.getBytes(StandardCharsets.UTF_8));
            o.write(("\r\n--" + boundary + "--\r\n").getBytes(StandardCharsets.UTF_8));
            return post("sendDocument", o.toByteArray(), "multipart/form-data; boundary=" + boundary);
        } catch (Exception e) {
            return e.toString().replace(prefs.telegramToken(), "***");
        }
    }

    private static void field(OutputStream o, String boundary, String name, String value) throws Exception {
        o.write(("--" + boundary + "\r\nContent-Disposition: form-data; name=\"" + name + "\"\r\n\r\n" + value + "\r\n")
                .getBytes(StandardCharsets.UTF_8));
    }

    private String post(String method, byte[] body, String type) throws Exception {
        URL url = new URL("https://api.telegram.org/bot" + prefs.telegramToken() + "/" + method);
        HttpURLConnection c = (HttpURLConnection) url.openConnection();
        long t0 = System.currentTimeMillis();
        try {
            c.setRequestMethod("POST");
            c.setConnectTimeout(15000);
            c.setReadTimeout(30000);
            c.setDoOutput(true);
            c.setRequestProperty("Content-Type", type);
            c.setFixedLengthStreamingMode(body.length);
            try (OutputStream o = c.getOutputStream()) { o.write(body); }
            int code = c.getResponseCode();
            java.io.InputStream in = code >= 400 ? c.getErrorStream() : c.getInputStream();
            String reply = in == null ? "" : Http.readAll(in, 8192);
            log.line("Telegram " + method + " -> " + code + " (" + (System.currentTimeMillis() - t0) + " ms) " + Http.clip(reply, 300));
            return code == 200 ? null : "Telegram answered " + code + ": " + Http.clip(reply, 300);
        } finally {
            c.disconnect();
        }
    }

    private static String enc(String s) throws Exception { return java.net.URLEncoder.encode(s, "UTF-8"); }

    private static String clip(String s, int n) { return s.length() <= n ? s : s.substring(0, n); }
}
