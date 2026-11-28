package com.workbuddy.api;

import android.app.Activity;
import android.os.Handler;
import android.text.TextUtils;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.CheckBox;
import android.widget.HorizontalScrollView;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import java.util.ArrayList;
import java.util.List;
import java.util.Locale;

/**
 * 模型与档位（与网页面板「模型与档位」页对齐）。
 *
 * 对齐的是**信息**而不是像素：手机一列放不下网页那张 8 列表格，所以每行摊成一张卡，
 * 但网页上能看到的每一个判断依据这里都有 —— 生效价（含限时优惠与划线牌价）、能力徽标
 * （1017 / 付费层级 / 默认 / 工具 / 视觉 / 思考常开 / 上游繁忙度 / 本池不可用）、
 * 支持的全部思考档位、默认档、网关实际会注入的档位、上下文与输出上限、下游可见性。
 *
 * 两条硬规矩，与网页同口径：
 *   1. **壳里不做口径推断**：价格、档位、可用性全部来自后端 /panel/api/models；
 *   2. **不可用的原因要说清**：tier_denied（本池每个号都用不了）与上游繁忙度是两件事，
 *      一个是我们这边的账号等级，一个是上游此刻的状态，混成「不可用」等于什么也没说。
 */
final class ScreenModels {

    private final Console c;
    private final Activity a;
    private final PanelService svc;
    private final Handler ui;

    /** 域筛选：all / cn / global（与网页 mdRealm 同一个维度）。 */
    private String realmFilter = "all";
    /** 是否连「本池每个号都用不了」的模型一起列出（网页 ?all=1 的开关）。 */
    private boolean showAll = false;
    private List<PanelService.ModelInfo> all = new ArrayList<PanelService.ModelInfo>();

    ScreenModels(Console c) {
        this.c = c;
        this.a = c.a;
        this.svc = c.svc;
        this.ui = c.ui;
    }

    void render() { renderModels(); }

    // ── 与 Console 的共享能力 ───────────────────────────────────────────────
    private void toast(String s) { c.toast(s); }
    private void show(View v) { c.show(v); }
    private void setBar(String t, boolean back, View... acts) { c.setBar(t, back, acts); }
    private ScrollView scrollOf(LinearLayout col) { return c.scrollOf(col); }
    private View iconAction(int icon, String desc, Runnable r) { return c.iconAction(icon, desc, r); }

    // ── 模型 ───────────────────────────────────────────────────────────────
    private void renderModels() {
        setBar("模型与档位", true, iconAction(R.drawable.ic_refresh, "刷新", new Runnable() {
            public void run() { renderModels(); }
        }));
        LinearLayout col = Theme.column(a);
        col.addView(filterBar());
        final LinearLayout list = Theme.list(a);
        col.addView(list);
        list.addView(Theme.empty(a, "加载中…"));
        show(scrollOf(col));

        svc.models(showAll, new PanelService.Cb<List<PanelService.ModelInfo>>() {
            public void ok(List<PanelService.ModelInfo> models) {
                all = models;
                renderList(list);
            }
            public void fail(String m) {
                list.removeAllViews();
                list.addView(Theme.empty(a, "失败：" + m));
            }
        });
    }

    /** 工具条：域筛选 + 「含本池不可用」开关（对应网页的 mdRealm 与 ?all=1）。 */
    private View filterBar() {
        HorizontalScrollView hs = new HorizontalScrollView(a);
        hs.setHorizontalScrollBarEnabled(false);
        LinearLayout bar = new LinearLayout(a);
        bar.setOrientation(LinearLayout.HORIZONTAL);
        bar.setPadding(0, 0, 0, Theme.dp(a, Theme.S2));
        hs.addView(bar);

        bar.addView(chip("全部", "all", realmFilter));
        bar.addView(chip("国内", "cn", realmFilter));
        bar.addView(chip("国际", "global", realmFilter));

        final TextView allChip = Theme.pill(a, "含本池不可用", showAll);
        allChip.setOnClickListener(new View.OnClickListener() {
            public void onClick(View v) {
                showAll = !showAll;
                renderModels();
            }
        });
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.leftMargin = Theme.dp(a, Theme.S3);
        bar.addView(allChip, lp);
        return hs;
    }

    private View chip(String label, final String value, String cur) {
        TextView v = Theme.pill(a, label, value.equals(cur));
        v.setOnClickListener(new View.OnClickListener() {
            public void onClick(View view) {
                realmFilter = value;
                renderModels();
            }
        });
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.rightMargin = Theme.dp(a, Theme.S2);
        v.setLayoutParams(lp);
        return v;
    }

    private boolean match(PanelService.ModelInfo m) {
        if (!"all".equals(realmFilter)) {
            String realm = m.id.contains(":") ? m.id.substring(0, m.id.indexOf(':')) : "";
            if (!realmFilter.equals(realm)) return false;
        }
        return true;
    }

    private void renderList(LinearLayout list) {
        list.removeAllViews();
        List<PanelService.ModelInfo> shown = new ArrayList<PanelService.ModelInfo>();
        for (PanelService.ModelInfo m : all) if (match(m)) shown.add(m);
        if (shown.isEmpty()) {
            list.addView(Theme.empty(a, "没有可用模型"));
            return;
        }
        list.addView(summary(shown));
        for (PanelService.ModelInfo m : shown) list.addView(modelCard(m));
    }

    private View summary(List<PanelService.ModelInfo> list) {
        int promo = 0, denied = 0, hidden = 0, busy = 0;
        for (PanelService.ModelInfo m : list) {
            if (m.hasPromo()) promo++;
            if (m.tierDenied) denied++;
            if (m.hidden) hidden++;
            if (isBusyBad(m.busy)) busy++;
        }
        LinearLayout card = Theme.card(a);
        card.setLayoutParams(Theme.cardLp(a, Theme.S2));
        card.addView(Theme.text(a, list.size() + " 个模型", 13.5f, Theme.INK, 2));
        LinearLayout row = new LinearLayout(a);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setPadding(0, Theme.dp(a, Theme.S2), 0, 0);
        card.addView(row);
        row.addView(stat("限时优惠", String.valueOf(promo), promo > 0 ? Theme.ACCENT : Theme.INK2));
        row.addView(stat("本池不可用", String.valueOf(denied), denied > 0 ? Theme.WARN : Theme.INK2));
        row.addView(stat("已对下游隐藏", String.valueOf(hidden), Theme.INK2));
        row.addView(stat("上游繁忙", String.valueOf(busy), busy > 0 ? Theme.BAD : Theme.INK2));
        return card;
    }

    private View stat(String k, String v, int color) {
        LinearLayout box = new LinearLayout(a);
        box.setOrientation(LinearLayout.VERTICAL);
        box.setPadding(0, 0, Theme.dp(a, Theme.S5), 0);
        box.addView(Theme.text(a, k, 10.5f, Theme.INK3, 0));
        box.addView(Theme.num(a, v, 14f, color));
        return box;
    }

    /** 一个模型一张卡：ID + 价格 / 名称与描述 / 能力徽标 / 档位 / 上下文 / 可见性。 */
    private View modelCard(final PanelService.ModelInfo m) {
        LinearLayout card = Theme.card(a);
        card.setLayoutParams(Theme.cardLp(a, Theme.S2));
        if (m.hidden) card.setAlpha(0.62f); // 与网页 .md-off 同义：对下游已隐藏

        // 行 1：模型 ID（mono）+ 右侧价格
        LinearLayout top = new LinearLayout(a);
        top.setOrientation(LinearLayout.HORIZONTAL);
        top.setGravity(Gravity.CENTER_VERTICAL);
        TextView id = Theme.num(a, m.id, 13.5f, Theme.INK);
        id.setSingleLine(true);
        id.setEllipsize(TextUtils.TruncateAt.END);
        top.addView(id, new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        top.addView(priceView(m));
        card.addView(top);

        // 行 2：名称 · 厂商（描述进 tooltip，长文本会把卡片撑高）
        StringBuilder sub = new StringBuilder();
        if (!TextUtils.isEmpty(m.name)) sub.append(m.name);
        if (!TextUtils.isEmpty(m.vendor)) sub.append(sub.length() > 0 ? " · " : "").append(m.vendor);
        if (sub.length() > 0) {
            TextView nm = Theme.text(a, sub.toString(), 12f, Theme.INK2, 0);
            nm.setSingleLine(true);
            nm.setEllipsize(TextUtils.TruncateAt.END);
            card.addView(nm);
        }

        // 行 3：能力徽标
        LinearLayout caps = new LinearLayout(a);
        caps.setOrientation(LinearLayout.HORIZONTAL);
        caps.setPadding(0, Theme.dp(a, Theme.S2), 0, 0);
        boolean anyCap = false;
        if (is1017(m)) { caps.addView(Theme.tag(a, "1017", Theme.INFO)); anyCap = true; }
        if (!TextUtils.isEmpty(m.tier)) { caps.addView(Theme.tag(a, m.tier, Theme.WARN)); anyCap = true; }
        if (m.isDefault) { caps.addView(Theme.tag(a, "默认", Theme.MINT)); anyCap = true; }
        if (m.tools) { caps.addView(Theme.tag(a, "工具", Theme.WARN)); anyCap = true; }
        if (m.images) { caps.addView(Theme.tag(a, "视觉", Theme.WARN)); anyCap = true; }
        if (m.imageGeneration) { caps.addView(Theme.tag(a, "出图", Theme.INFO)); anyCap = true; }
        if (m.reasoning && !m.canDisableThinking) { caps.addView(Theme.tag(a, "思考常开", Theme.WARN)); anyCap = true; }
        if (m.onlyReasoning) { caps.addView(Theme.tag(a, "纯推理", Theme.INK3)); anyCap = true; }
        if (isBusyBad(m.busy)) { caps.addView(Theme.tag(a, busyWord(m.busy), Theme.BAD)); anyCap = true; }
        else if (isBusyWarn(m.busy)) { caps.addView(Theme.tag(a, busyWord(m.busy), Theme.WARN)); anyCap = true; }
        // 本池不可用是**我们这边**的账号等级闸，与上游繁忙度是两件事，单独一个徽标。
        if (m.tierDenied) { caps.addView(Theme.tag(a, "本池不可用", Theme.BAD)); anyCap = true; }
        if (anyCap) card.addView(caps);

        // 行 4：档位（默认档 + 支持的全部档位，与网页 efs 列同一份数据）
        TextView efs = Theme.text(a, effortText(m), 11.5f, Theme.INK2, 0);
        efs.setPadding(0, Theme.dp(a, Theme.S2), 0, 0);
        card.addView(efs);

        // 行 5：网关档位（网页的 gw 列）——点一下就能改，改的是配置里的档位策略
        LinearLayout gwRow = new LinearLayout(a);
        gwRow.setOrientation(LinearLayout.HORIZONTAL);
        gwRow.setGravity(Gravity.CENTER_VERTICAL);
        gwRow.setPadding(0, Theme.dp(a, Theme.S2), 0, 0);
        // 后端没给 gateway_effort 时按网页同样的规则回落：可调档取最高档，固定档取
        // default_effort。否则网页显示 max、壳侧显示「—」，同一个模型两种说法。
        String gwNow = effectiveEffort(m);
        gwRow.addView(Theme.text(a, "网关档位 ", 11.5f, Theme.INK3, 0));
        gwRow.addView(Theme.tag(a, gwNow, Theme.ACCENT));
        LinearLayout.LayoutParams glp = new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        gwRow.addView(new View(a), glp);
        if (!m.efforts.isEmpty() || m.canDisableThinking) {
            TextView edit = Theme.pill(a, "改档位", false);
            edit.setOnClickListener(new View.OnClickListener() {
                public void onClick(View v) { pickEffort(m); }
            });
            gwRow.addView(edit);
        }
        card.addView(gwRow);
        if (!m.gatewayPolicyEnabled) {
            TextView off = Theme.text(a, "思考档位策略已关闭：网关不会注入档位（到「设置 → 思考档位」打开）",
                    11f, Theme.WARN, 0);
            off.setPadding(0, Theme.dp(a, Theme.S1), 0, 0);
            card.addView(off);
        }

        // 行 6：上下文 / 输出上限
        StringBuilder lim = new StringBuilder();
        if (m.contextLength > 0) lim.append("上下文 ").append(k(m.contextLength));
        if (m.maxOutputTokens > 0) lim.append(lim.length() > 0 ? " · " : "").append("输出上限 ").append(k(m.maxOutputTokens));
        if (lim.length() > 0) {
            TextView lt = Theme.text(a, lim.toString(), 11.5f, Theme.INK3, 0);
            lt.setPadding(0, Theme.dp(a, Theme.S1), 0, 0);
            card.addView(lt);
        }

        // 行 7：下游可见（网页的 vis 列）
        LinearLayout visRow = new LinearLayout(a);
        visRow.setOrientation(LinearLayout.HORIZONTAL);
        visRow.setGravity(Gravity.CENTER_VERTICAL);
        visRow.setPadding(0, Theme.dp(a, Theme.S2), 0, 0);
        final CheckBox box = new CheckBox(a);
        box.setChecked(!m.hidden);
        box.setText("对下游可见");
        box.setTextSize(12f);
        box.setTextColor(Theme.INK2);
        box.setOnClickListener(new View.OnClickListener() {
            public void onClick(View v) {
                final boolean wantVisible = box.isChecked();
                box.setEnabled(false);
                svc.setModelHidden(m.id, !wantVisible, new PanelService.Cb<Boolean>() {
                    public void ok(Boolean ok) {
                        toast((wantVisible ? "已对下游可见：" : "已从下游隐藏：") + m.id);
                        renderModels();
                    }
                    public void fail(String msg) {
                        if (dead()) return;
                        box.setEnabled(true);
                        box.setChecked(!wantVisible); // 回滚到真实状态
                        toast("可见性保存失败：" + msg);
                    }
                });
            }
        });
        visRow.addView(box);
        card.addView(visRow);

        if (!TextUtils.isEmpty(m.description)) {
            TextView ds = Theme.text(a, m.description, 11f, Theme.INK3, 0);
            ds.setPadding(0, Theme.dp(a, Theme.S1), 0, 0);
            ds.setMaxLines(2);
            ds.setEllipsize(TextUtils.TruncateAt.END);
            card.addView(ds);
        }
        return card;
    }

    /** 价格：有优惠时显示「生效价 + 标签 + 划线牌价」，与网页 rateCell 同口径。 */
    private View priceView(PanelService.ModelInfo m) {
        LinearLayout box = new LinearLayout(a);
        box.setOrientation(LinearLayout.HORIZONTAL);
        box.setGravity(Gravity.CENTER_VERTICAL);
        if (m.hasPromo()) {
            box.addView(Theme.num(a, num(m.promoCredits), 14f, Theme.ACCENT));
            if (!TextUtils.isEmpty(m.promoLabel)) box.addView(Theme.tag(a, m.promoLabel, Theme.MINT));
            if (m.credits > 0) {
                TextView base = Theme.num(a, num(m.credits), 11.5f, Theme.INK3);
                base.setPaintFlags(base.getPaintFlags() | android.graphics.Paint.STRIKE_THRU_TEXT_FLAG);
                box.addView(base);
            }
        } else {
            box.addView(Theme.num(a, m.credits > 0 ? num(m.credits) : "—", 14f, Theme.INK2));
            if (!TextUtils.isEmpty(m.promoLabel)) box.addView(Theme.tag(a, m.promoLabel, Theme.WARN));
        }
        return box;
    }

    /** 实际会注入的档位：优先用后端算好的，缺了就按网页 gwPicked 的规则回落。 */
    private static String effectiveEffort(PanelService.ModelInfo m) {
        if (!TextUtils.isEmpty(m.gatewayEffort)) return m.gatewayEffort;
        if (m.imageGeneration) return "—";
        List<String> opts = new ArrayList<String>();
        for (String e : m.efforts) {
            String v = e == null ? "" : e.trim().toLowerCase(Locale.US);
            if (!v.isEmpty() && !opts.contains(v)) opts.add(v);
        }
        if (opts.isEmpty()) {
            return TextUtils.isEmpty(m.defaultEffort) ? "—" : m.defaultEffort.trim().toLowerCase(Locale.US);
        }
        String best = "";
        int bestRank = -1;
        for (String v : opts) {
            if ("off".equals(v)) continue;
            int r = effortRank(v);
            if (r > bestRank) { bestRank = r; best = v; }
        }
        return best.isEmpty() ? opts.get(0) : best;
    }

    /** 档位高低序（与网页 EFFORT_RANK 同一张表）。 */
    private static int effortRank(String v) {
        if ("off".equals(v)) return 0;
        if ("minimal".equals(v)) return 1;
        if ("low".equals(v)) return 2;
        if ("medium".equals(v)) return 3;
        if ("high".equals(v)) return 4;
        if ("xhigh".equals(v)) return 5;
        if ("max".equals(v)) return 6;
        return 0;
    }

    /** 档位文案：默认档 + 全部支持档（可关思考的补 off），固定档另说，不出图的一律给 —。 */
    private String effortText(PanelService.ModelInfo m) {
        if (m.imageGeneration) return "档位 —（出图为单次生成，不吃思考档位）";
        List<String> eff = new ArrayList<String>(m.efforts);
        if (m.canDisableThinking && !eff.contains("off")) eff.add("off");
        String def = TextUtils.isEmpty(m.defaultEffort) ? "" : m.defaultEffort;
        if (eff.isEmpty()) {
            return m.reasoning
                    ? "档位 固定 · 默认 " + (def.isEmpty() ? "?" : def) + "（上游不给可调列表，网关只跟随）"
                    : "档位 —（该模型不支持思考）";
        }
        StringBuilder sb = new StringBuilder("档位 ");
        for (int i = 0; i < eff.size(); i++) {
            if (i > 0) sb.append(" / ");
            sb.append(eff.get(i));
            if (!def.isEmpty() && def.equals(eff.get(i))) sb.append("(默认)");
        }
        return sb.toString();
    }

    /** 档位选择：只列该模型真实支持的档位 + off，默认选中当前生效值。 */
    private void pickEffort(final PanelService.ModelInfo m) {
        List<String> opts = new ArrayList<String>(m.efforts);
        if (opts.isEmpty() && !TextUtils.isEmpty(m.defaultEffort)) opts.add(m.defaultEffort);
        if (m.canDisableThinking && !opts.contains("off")) opts.add("off");
        if (opts.isEmpty()) { toast("该模型没有可调档位"); return; }
        final String[] items = opts.toArray(new String[0]);
        int checked = 0;
        for (int i = 0; i < items.length; i++) {
            if (items[i].equals(m.gatewayEffort)) { checked = i; break; }
        }
        Sheet.single(a, "网关档位 · " + m.id, items, checked, new Sheet.Pick() {
            public void onPick(int idx) {
                String want = items[idx];
                svc.setModelEffort(m.id, want, new PanelService.Cb<Boolean>() {
                    public void ok(Boolean ok) {
                        toast("网关档位已改为 " + want);
                        renderModels();
                    }
                    public void fail(String msg) { toast("档位保存失败：" + msg); }
                });
            }
        });
    }

    /** 与网页 is1017Model 同义：上游目录里的 1017 版本标识（新档能力集）。 */
    private static boolean is1017(PanelService.ModelInfo m) {
        String s = (m.id + " " + m.tags).toLowerCase(Locale.US);
        return s.contains("1017");
    }

    private static boolean isBusyBad(String b) { return "congested".equals(b) || "unavailable".equals(b); }
    private static boolean isBusyWarn(String b) { return "busy".equals(b) || "queued".equals(b); }

    private static String busyWord(String b) {
        if ("congested".equals(b)) return "上游拥堵";
        if ("unavailable".equals(b)) return "上游不可用";
        if ("busy".equals(b)) return "上游繁忙";
        if ("queued".equals(b)) return "上游排队";
        return b;
    }

    private static String num(double v) {
        if (v == Math.rint(v)) return String.valueOf((long) v);
        return String.format(Locale.US, "%.2f", v);
    }

    private static String k(long n) {
        if (n >= 1000) return (n / 1000) + "K";
        return String.valueOf(n);
    }

    private boolean dead() { return a.isFinishing(); }
}
