package com.sloccy.tvagent;

import android.content.Context;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.graphics.drawable.StateListDrawable;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.TextView;

/**
 * The look of the app, made of plain framework views: one palette, rounded shapes, and a focus
 * state that is obvious from across a room (the focused button fills with the accent colour,
 * gets a white ring and grows a little). No libraries, no resource files.
 */
final class Ui {
    private Ui() {}

    static final int BG = Color.parseColor("#0E1319");
    static final int SURFACE = Color.parseColor("#18202A");
    static final int SURFACE_HI = Color.parseColor("#232D3A");
    static final int ACCENT = Color.parseColor("#4C8DFF");
    static final int FG = Color.parseColor("#F1F3F4");
    static final int MUTED = Color.parseColor("#9AA0A6");
    static final int GOOD = Color.parseColor("#7DD3A0");
    static final int WARN = Color.parseColor("#F5C26B");
    static final int BAD = Color.parseColor("#F28B82");

    static int dp(Context c, int v) {
        return (int) (v * c.getResources().getDisplayMetrics().density + 0.5f);
    }

    static GradientDrawable rect(Context c, int fill, int radiusDp, int strokeDp, int stroke) {
        GradientDrawable d = new GradientDrawable();
        d.setShape(GradientDrawable.RECTANGLE);
        d.setColor(fill);
        d.setCornerRadius(dp(c, radiusDp));
        if (strokeDp > 0) d.setStroke(dp(c, strokeDp), stroke);
        return d;
    }

    static TextView text(Context c, String s, int sp, int color, boolean bold) {
        TextView t = new TextView(c);
        t.setText(s);
        t.setTextSize(sp);
        t.setTextColor(color);
        t.setTypeface(Typeface.create(bold ? "sans-serif-medium" : "sans-serif", Typeface.NORMAL));
        t.setLineSpacing(0, 1.1f);
        return t;
    }

    /**
     * A focused button grows a little and draws a ring; neither may be cut off by the box that holds
     * it, so every container lets its children draw outside it.
     */
    static <T extends ViewGroup> T noClip(T g) {
        g.setClipChildren(false);
        g.setClipToPadding(false);
        return g;
    }

    static LinearLayout column(Context c) {
        LinearLayout l = new LinearLayout(c);
        l.setOrientation(LinearLayout.VERTICAL);
        return noClip(l);
    }

    static LinearLayout row(Context c) {
        LinearLayout l = new LinearLayout(c);
        l.setOrientation(LinearLayout.HORIZONTAL);
        l.setGravity(Gravity.CENTER_VERTICAL);
        return noClip(l);
    }

    /** A rounded surface that groups related things. */
    static LinearLayout card(Context c) {
        LinearLayout l = column(c);
        l.setBackground(rect(c, SURFACE, 16, 0, 0));
        l.setPadding(dp(c, 28), dp(c, 22), dp(c, 28), dp(c, 22));
        return l;
    }

    static LinearLayout.LayoutParams gap(Context c, int topDp) {
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.topMargin = dp(c, topDp);
        return lp;
    }

    static TextView sectionTitle(Context c, String s) {
        TextView t = text(c, s.toUpperCase(java.util.Locale.ROOT), 14, MUTED, true);
        t.setLetterSpacing(0.12f);
        return t;
    }

    /** A button that is easy to see focused from the sofa. primary = the main action of a screen. */
    static Button button(Context c, String label, boolean primary, final Runnable onClick) {
        Button b = new Button(c);
        b.setText(label);
        b.setTextSize(20);
        b.setAllCaps(false);
        b.setTextColor(FG);
        b.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        b.setGravity(Gravity.START | Gravity.CENTER_VERTICAL);
        b.setMinHeight(dp(c, 56));
        b.setMinimumHeight(dp(c, 56));
        b.setPadding(dp(c, 24), dp(c, 12), dp(c, 24), dp(c, 12));
        b.setStateListAnimator(null);
        StateListDrawable bg = new StateListDrawable();
        bg.addState(new int[]{android.R.attr.state_focused}, rect(c, ACCENT, 14, 3, Color.WHITE));
        bg.addState(new int[]{android.R.attr.state_pressed}, rect(c, ACCENT, 14, 0, 0));
        bg.addState(new int[]{}, rect(c, primary ? Color.parseColor("#2B4F8F") : SURFACE_HI, 14, 0, 0));
        b.setBackground(bg);
        focusGrows(b, null);
        b.setOnClickListener(v -> onClick.run());
        return b;
    }

    /** Makes a view grow a little while it has focus; onFocus (if any) runs when it gains it. */
    static void focusGrows(View v, Runnable onFocus) {
        v.setOnFocusChangeListener((x, focused) -> {
            x.animate().scaleX(focused ? 1.02f : 1f).scaleY(focused ? 1.02f : 1f).setDuration(120).start();
            if (focused && onFocus != null) onFocus.run();
        });
    }

    /** A small coloured label ("Up to date", "Needs OK"). */
    static TextView pill(Context c, String s, int color) {
        TextView t = text(c, s, 14, color, true);
        t.setPadding(dp(c, 12), dp(c, 4), dp(c, 12), dp(c, 4));
        t.setBackground(rect(c, (color & 0x00FFFFFF) | 0x26000000, 20, 0, 0));
        return t;
    }

    static View dot(Context c, int color) {
        View v = new View(c);
        GradientDrawable d = new GradientDrawable();
        d.setShape(GradientDrawable.OVAL);
        d.setColor(color);
        v.setBackground(d);
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(dp(c, 14), dp(c, 14));
        lp.rightMargin = dp(c, 16);
        v.setLayoutParams(lp);
        return v;
    }

    /** One app: a status dot, its name and a muted detail line. Focusable, so the list can be scrolled with the D-pad. */
    static LinearLayout appRow(Context c, String name, String detail, int color) {
        LinearLayout r = row(c);
        r.setPadding(dp(c, 14), dp(c, 10), dp(c, 14), dp(c, 10));
        r.setFocusable(true);
        StateListDrawable bg = new StateListDrawable();
        bg.addState(new int[]{android.R.attr.state_focused}, rect(c, SURFACE_HI, 12, 3, ACCENT));
        bg.addState(new int[]{}, rect(c, Color.TRANSPARENT, 12, 0, 0));
        r.setBackground(bg);
        r.addView(dot(c, color));
        LinearLayout t = column(c);
        t.addView(text(c, name, 20, FG, true));
        TextView d = text(c, detail, 16, MUTED, false);
        t.addView(d);
        r.addView(t, new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        return r;
    }
}
