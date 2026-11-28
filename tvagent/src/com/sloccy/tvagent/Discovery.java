package com.sloccy.tvagent;

import android.content.Context;
import android.net.nsd.NsdManager;
import android.net.nsd.NsdServiceInfo;
import android.net.wifi.WifiManager;

import java.util.ArrayDeque;
import java.util.Queue;

/** Finds the tv-patcher server on the LAN (it advertises _tvpatcher._tcp), so nobody types an address. */
final class Discovery {
    interface Found {
        void server(String url);
    }

    private final NsdManager nsd;
    private final WifiManager.MulticastLock lock;
    private final Found found;
    private final Queue<NsdServiceInfo> queue = new ArrayDeque<>();
    private boolean resolving;
    private NsdManager.DiscoveryListener listener;

    Discovery(Context c, Found f) {
        nsd = (NsdManager) c.getSystemService(Context.NSD_SERVICE);
        WifiManager wm = (WifiManager) c.getApplicationContext().getSystemService(Context.WIFI_SERVICE);
        lock = wm.createMulticastLock("tvagent");
        lock.setReferenceCounted(false);
        found = f;
    }

    void start() {
        try {
            lock.acquire();
        } catch (Exception ignored) { /* discovery may still work */ }
        listener = new NsdManager.DiscoveryListener() {
            @Override public void onStartDiscoveryFailed(String t, int e) { }
            @Override public void onStopDiscoveryFailed(String t, int e) { }
            @Override public void onDiscoveryStarted(String t) { }
            @Override public void onDiscoveryStopped(String t) { }
            @Override public void onServiceLost(NsdServiceInfo s) { }

            @Override
            public void onServiceFound(NsdServiceInfo s) {
                synchronized (queue) {
                    queue.add(s);
                }
                next();
            }
        };
        try {
            nsd.discoverServices("_tvpatcher._tcp", NsdManager.PROTOCOL_DNS_SD, listener);
        } catch (Exception ignored) {
            listener = null;
        }
    }

    void stop() {
        try {
            if (listener != null) nsd.stopServiceDiscovery(listener);
        } catch (Exception ignored) { /* already stopped */ }
        listener = null;
        try {
            if (lock.isHeld()) lock.release();
        } catch (Exception ignored) { /* nothing held */ }
    }

    // NsdManager resolves one service at a time
    private void next() {
        final NsdServiceInfo s;
        synchronized (queue) {
            if (resolving || queue.isEmpty()) return;
            resolving = true;
            s = queue.poll();
        }
        try {
            nsd.resolveService(s, new NsdManager.ResolveListener() {
                @Override
                public void onResolveFailed(NsdServiceInfo i, int code) {
                    done();
                }

                @Override
                public void onServiceResolved(NsdServiceInfo i) {
                    if (i.getHost() != null && i.getHost().getHostAddress() != null && !i.getHost().getHostAddress().contains(":")) {
                        found.server("http://" + i.getHost().getHostAddress() + ":" + i.getPort());
                    }
                    done();
                }
            });
        } catch (Exception e) {
            done();
        }
    }

    private void done() {
        synchronized (queue) {
            resolving = false;
        }
        next();
    }
}
