package com.sloccy.tvagent;

import java.io.File;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.Enumeration;
import java.util.List;
import java.util.zip.ZipEntry;
import java.util.zip.ZipFile;

/**
 * What an APK installs, the same identity the server computes (internal/apk/digest.go): every
 * entry's name, CRC-32 and size, plus the signing certificate. It ignores how the archive was
 * packed and signed, so the app on the TV and the file on the server compare equal.
 * Keep this in step with that file; a mismatch makes every app look different and reinstalls it.
 */
final class ContentId {
    private ContentId() {}

    private static final String SCHEME = "1";

    /** @param signerSha256 hex SHA-256 of the signing certificate (DER), lower case. */
    static String of(File apk, String signerSha256) throws Exception {
        List<byte[]> lines = new ArrayList<>();
        try (ZipFile z = new ZipFile(apk)) {
            Enumeration<? extends ZipEntry> en = z.entries();
            while (en.hasMoreElements()) {
                ZipEntry e = en.nextElement();
                String name = e.getName();
                if (name.endsWith("/") || isSignatureEntry(name)) continue;
                String line = name + "\u0000" + Long.toString(e.getCrc(), 16) + "\u0000" + e.getSize();
                lines.add(line.getBytes(StandardCharsets.UTF_8));
            }
        }
        // Go sorts the strings byte by byte; compare the UTF-8 the same way
        lines.sort(ContentId::compareUnsigned);
        MessageDigest h = MessageDigest.getInstance("SHA-256");
        h.update(("apk-content\u0000" + lines.size() + "\n").getBytes(StandardCharsets.UTF_8));
        for (byte[] l : lines) {
            h.update(l);
            h.update((byte) '\n');
        }
        h.update(("signer\u0000" + signerSha256).getBytes(StandardCharsets.UTF_8));
        return SCHEME + ":" + hex(h.digest());
    }

    // Arrays.compareUnsigned, which Android only has from 13
    private static int compareUnsigned(byte[] a, byte[] b) {
        for (int i = 0, n = Math.min(a.length, b.length); i < n; i++) {
            if (a[i] != b[i]) return (a[i] & 0xff) - (b[i] & 0xff);
        }
        return a.length - b.length;
    }

    /** The v1 (JAR) signature files: rewritten on every signing, and they say nothing about what installs. */
    private static boolean isSignatureEntry(String name) {
        if (!name.startsWith("META-INF/")) return false;
        String rest = name.substring("META-INF/".length());
        if (rest.contains("/")) return false;
        String up = rest.toUpperCase(java.util.Locale.ROOT);
        return up.equals("MANIFEST.MF") || up.endsWith(".SF") || up.endsWith(".RSA") || up.endsWith(".DSA") || up.endsWith(".EC");
    }

    static String sha256Hex(byte[] b) throws Exception {
        return hex(MessageDigest.getInstance("SHA-256").digest(b));
    }

    static String hex(byte[] b) {
        char[] d = "0123456789abcdef".toCharArray();
        char[] o = new char[b.length * 2];
        for (int i = 0; i < b.length; i++) {
            o[i * 2] = d[(b[i] >> 4) & 0xf];
            o[i * 2 + 1] = d[b[i] & 0xf];
        }
        return new String(o);
    }
}
