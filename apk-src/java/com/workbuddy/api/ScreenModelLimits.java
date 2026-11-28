package com.workbuddy.api;

import android.app.Activity;
import android.graphics.Typeface;
import android.os.Handler;
import android.text.TextUtils;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import java.util.List;
import java.util.Locale;

/**
 * 模型限流映射（与网页面板「模型限流映射」页同源）。
 *
 * 只回答一件事：**哪个域哪个模型还剩多少额度、吃紧时降到哪**。数字全部来自
 * 后端 {@code internal/ratelimit} 的 View（页面与请求路径读同一份口径），
 * 这里不做任何额度算术 —— 一旦在壳里写死一个额度常量，手机与网页就会各说一套。
 *
 * 只与 PanelService 打交道：不含 HTTP、不含 JSON 解析，布局全部走 Theme 令牌。
 */
final class ScreenModelLimits {

    private final Console c;
    private final Activity a;
    private final PanelService svc;
    private final Handler ui;

    ScreenModelLimits(Console c) {
        this.c = c;
        this.a = c.a;
        this.svc = c.svc;
        this.ui = c.ui;
    }

    void render() { renderLimits(); }

    // ── 与 Console 的共享能力 ───────────────────────────────────────────────
    private void toast(String s) { c.toast(s); }
    private void show(View v) { c.show(v); }
    private void setBar(String t, boolean back, View... acts) { c.setBar(t, back, acts); }
    private ScrollView scrollOf(LinearLayout col) { return c.scrollOf(col); }
    private void refresh(LinearLayout col) { c.refresh(col); }
    private View iconAction(int icon, String desc, Runnable r) { return c.iconAction(icon, desc, r); }
    private ScrollView currentScroll() { return c.currentScroll; }
    private void setCurrentScroll(ScrollView sv) { c.currentScroll = sv; }

    // ── 限流映射 ───────────────────────────────────────────────────────────
    private void renderLimits() {
        setBar("模型限流映射", true, iconAction(R.drawable.ic_refresh, "刷新", new Runnable() {
            public void run() { renderLimits(); }
        }));
        LinearLayout col = Theme.column(a);
        final LinearLayout list = Theme.list(a);
        col.addView(list);
        list.addView(Theme.empty(a, "加载中…"));
        ScrollView sv = scrollOf(col);
        show(sv);

        svc.modelLimits(new PanelService.Cb<List<PanelService.LimitRow>>() {
            public void ok(List<PanelService.LimitRow> rows) {
                list.removeAllViews();
                if (rows.isEmpty()) {
                    // 空表不等于「额度用光」：也可能是该域还没有观测到任何消耗。
                    // 说清这一点，否则运营会按「全吃紧」去改策略。
                    list.addView(Theme.empty(a, "暂无可显示的模型\n（该域还没有观测到消耗，也没有配置降级表）"));
                    return;
                }
                list.addView(summaryCard(rows));
                for (PanelService.LimitRow r : rows) list.addView(rowCard(r));
                list.addView(footNote());
            }
            public void fail(String m) {
                list.removeAllViews();
                // 503 = tracker 未装配；文案原样透出（后端写的是「模型限流映射未启用」）。
                list.addView(Theme.empty(a, m));
            }
        });
        setCurrentScroll(sv);
    }

    /** 汇总：多少行、多少吃紧、多少在降级，以及总计剩余。 */
    private View summaryCard(List<PanelService.LimitRow> rows) {
        int tight = 0, degrading = 0;
        long remain = 0;
        for (PanelService.LimitRow r : rows) {
            if (r.tight()) tight++;
            if (r.degrading) degrading++;
            if (r.remainTokens > 0) remain += r.remainTokens;
        }
        LinearLayout card = Theme.card(a);
        card.setLayoutParams(Theme.cardLp(a, Theme.S2));
        TextView hd = Theme.text(a, rows.size() + " 个模型", 13.5f, Theme.INK, 2);
        card.addView(hd);
        LinearLayout grid = new LinearLayout(a);
        grid.setOrientation(LinearLayout.HORIZONTAL);
        grid.setPadding(0, Theme.dp(a, Theme.S2), 0, 0);
        card.addView(grid);
        grid.addView(cell("吃紧", String.valueOf(tight), tight > 0 ? Theme.WARN : Theme.INK2));
        grid.addView(cell("降级中", String.valueOf(degrading), degrading > 0 ? Theme.INFO : Theme.INK2));
        grid.addView(cell("池级剩余", tok(remain), Theme.INK2));
        return card;
    }

    private View cell(String k, String v, int color) {
        LinearLayout box = new LinearLayout(a);
        box.setOrientation(LinearLayout.VERTICAL);
        box.setPadding(0, 0, Theme.dp(a, Theme.S5), 0);
        TextView key = Theme.text(a, k, 10.5f, Theme.INK3, 0);
        TextView val = Theme.num(a, v, 14f, color);
        box.addView(key);
        box.addView(val);
        return box;
    }

    /** 一行：域 + 模型 + 状态；倍率/口径/窗口；池级进度；剩余与账号；降级链。 */
    private View rowCard(final PanelService.LimitRow r) {
        LinearLayout card = Theme.card(a);
        card.setLayoutParams(Theme.cardLp(a, Theme.S2));

        LinearLayout top = new LinearLayout(a);
        top.setOrientation(LinearLayout.HORIZONTAL);
        top.setGravity(Gravity.CENTER_VERTICAL);
        TextView name = Theme.text(a, r.fullName, 14f, Theme.INK, 2);
        name.setSingleLine(true);
        name.setEllipsize(TextUtils.TruncateAt.END);
        top.addView(name, new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        top.addView(stateTag(r));
        card.addView(top);

        LinearLayout tags = new LinearLayout(a);
        tags.setOrientation(LinearLayout.HORIZONTAL);
        tags.setPadding(0, Theme.dp(a, Theme.S2), 0, 0);
        tags.addView(Theme.tag(a, r.realmLabel(), Theme.INK3));
        if (!TextUtils.isEmpty(r.rate)) tags.addView(Theme.tag(a, "倍率 " + r.rate, Theme.INK3));
        tags.addView(Theme.tag(a, "手动".equals(r.source) ? "手动设限" : "推算", Theme.INK3));
        if (r.zeroRate) tags.addView(Theme.tag(a, "免费", Theme.MINT));
        if (r.windowSec > 0) tags.addView(Theme.tag(a, windowLabel(r.windowSec), Theme.INK3));
        card.addView(tags);

        // 池级占用：文本显示**真实百分比**（允许 >100%），只有进度条宽度按 100% 截断。
        // 与网页同一口径：不做掩盖式封顶，否则「超额」这件事在手机上就看不见了。
        double pct = r.pct > 0 ? r.pct : r.creditPct;
        LinearLayout bar = Theme.card(a);
        bar.setBackgroundColor(Theme.TRACK);
        bar.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, Theme.dp(a, 5)));
        View fill = new View(a);
        fill.setBackgroundColor(pct >= 0.95 ? Theme.BAD : (pct >= 0.8 ? Theme.WARN : Theme.ACCENT));
        LinearLayout track = new LinearLayout(a);
        track.setPadding(0, Theme.dp(a, Theme.S3), 0, 0);
        track.addView(barWrap(fill, Math.min(1.0, Math.max(0.0, pct))));
        card.addView(track);

        TextView line = Theme.text(a, String.format(Locale.US,
                "已用 %s / 配额 %s（%.1f%%）· 剩余 %s",
                tok(r.usedTokens), tok(r.quotaTokens), pct * 100, tok(r.remainTokens)),
                11.5f, Theme.INK2, 0);
        line.setPadding(0, Theme.dp(a, Theme.S1), 0, 0);
        card.addView(line);

        StringBuilder acc = new StringBuilder();
        acc.append("账号 ").append(r.routableAccounts);
        if (r.limitedAccounts > 0) acc.append(" · 限流中 ").append(r.limitedAccounts);
        acc.append(" · 命中后 ").append("hold".equals(r.onHit) ? "本地拦截" : "换模型");
        TextView accTv = Theme.text(a, acc.toString(), 11.5f, Theme.INK3, 0);
        accTv.setPadding(0, Theme.dp(a, Theme.S1), 0, 0);
        card.addView(accTv);

        if (!r.chain.isEmpty()) {
            StringBuilder ch = new StringBuilder("降级链 ");
            for (int i = 0; i < r.chain.size(); i++) {
                if (i > 0) ch.append(" → ");
                ch.append(r.chain.get(i));
            }
            if (!TextUtils.isEmpty(r.chainSource)) ch.append("（").append(chainSourceLabel(r.chainSource)).append("）");
            TextView chain = Theme.text(a, ch.toString(), 11.5f, Theme.INK2, 0);
            chain.setPadding(0, Theme.dp(a, Theme.S2), 0, 0);
            card.addView(chain);
        }
        if (r.retryAfterSec > 0) {
            TextView retry = Theme.text(a, "建议 " + retryText(r.retryAfterSec) + "后重试", 11.5f, Theme.WARN, 0);
            retry.setPadding(0, Theme.dp(a, Theme.S1), 0, 0);
            card.addView(retry);
        }
        if (!TextUtils.isEmpty(r.note)) {
            TextView note = Theme.text(a, r.note, 11f, Theme.INK3, 0);
            note.setPadding(0, Theme.dp(a, Theme.S1), 0, 0);
            card.addView(note);
        }
        return card;
    }

    /** 进度条外壳：按比例给填充设权重，避免在 onLayout 之前拿到 0 宽度。 */
    private View barWrap(View fill, double ratio) {
        LinearLayout wrap = new LinearLayout(a);
        wrap.setOrientation(LinearLayout.HORIZONTAL);
        wrap.setBackgroundColor(Theme.TRACK);
        wrap.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, Theme.dp(a, 5)));
        int w = (int) Math.round(ratio * 1000);
        LinearLayout.LayoutParams flp = new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.MATCH_PARENT, Math.max(1, w));
        wrap.addView(fill, flp);
        View rest = new View(a);
        wrap.addView(rest, new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.MATCH_PARENT, Math.max(1, 1000 - w)));
        return wrap;
    }

    private View stateTag(PanelService.LimitRow r) {
        String label;
        int color;
        if (r.degrading) { label = "降级中"; color = Theme.INFO; }
        else if ("over".equals(r.limitState)) { label = "超额"; color = Theme.BAD; }
        else if ("tight".equals(r.limitState)) { label = "吃紧"; color = Theme.WARN; }
        else if (r.tight()) { label = "接近上限"; color = Theme.WARN; }
        else { label = "正常"; color = Theme.MINT; }
        return Theme.tag(a, label, color);
    }

    private String chainSourceLabel(String src) {
        if ("manual".equals(src)) return "人工链";
        if ("fallback".equals(src)) return "路由表";
        if ("auto".equals(src)) return "自动";
        return src;
    }

    private static String windowLabel(long sec) {
        if (sec <= 0) return "";
        if (sec % 86400 == 0) return (sec / 86400) + " 天";
        if (sec % 3600 == 0) return (sec / 3600) + " 小时";
        return sec + " 秒";
    }

    private static String retryText(int sec) {
        if (sec >= 3600) return String.format(Locale.US, "%.1f 小时", sec / 3600.0);
        if (sec >= 60) return (sec / 60) + " 分钟";
        return sec + " 秒";
    }

    /** 万/亿缩写：手机上 12 位数字会把整行挤爆。 */
    private static String tok(long n) {
        if (n <= 0) return "0";
        if (n >= 100000000L) return String.format(Locale.US, "%.2f亿", n / 100000000.0);
        if (n >= 10000L) return String.format(Locale.US, "%.1f万", n / 10000.0);
        return String.valueOf(n);
    }

    private View footNote() {
        TextView t = Theme.text(a,
                "数字来自后端 internal/ratelimit 的同一份口径，手机与网页不会各说一套。"
                        + "改配额与降级链请到网页面板「模型限流映射」页（要导出 JSON/Markdown 也在那里）。",
                11f, Theme.INK3, 0);
        t.setPadding(Theme.dp(a, Theme.S2), Theme.dp(a, Theme.S2), Theme.dp(a, Theme.S2), Theme.dp(a, Theme.S4));
        return t;
    }
}
