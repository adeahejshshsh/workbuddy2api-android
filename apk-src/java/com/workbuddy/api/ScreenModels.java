package com.workbuddy.api;

import android.app.Activity;
import android.os.Handler;
import android.text.TextUtils;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.text.Editable;
import android.text.TextWatcher;
import android.widget.CheckBox;
import android.widget.EditText;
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

    // 筛选与排序状态：一一对应网页 mdFilter 的字段（q / realm / cap / effort / promo / sort）。
    // 全部为空 = 不筛。筛选只在本地内存里做，不重新拉接口（与网页 renderModels 一致）。
    /** 搜索词：模型 ID / 名称 / 厂商 / 描述 / 标签，空格分词后逐个 AND。 */
    private String q = "";
    /** 域筛选：all / cn / global（网页 mdRealm）。 */
    private String realmFilter = "all";
    /** 能力："" / tool / vision / reasoning / default（网页 mdCap）。 */
    private String capFilter = "";
    /** 档位："" / off / low..max（网页 mdEffort）。 */
    private String effortFilter = "";
    /** 价格："" / promo / free / discount（网页 mdPromo）。 */
    private String promoFilter = "";
    /** 排序：default / rate / context / output / name（网页 mdSort）。 */
    private String sortMode = "default";
    /** 是否连「本池每个号都用不了」的模型一起列出（网页 ?all=1 的开关）。 */
    private boolean showAll = false;
    private List<PanelService.ModelInfo> all = new ArrayList<PanelService.ModelInfo>();
    /** 搜索框的文本（重建工具条时还原，避免输一半被刷掉）。 */
    private String qText = "";
    /** 列表容器与计数文本：输入时只重绘列表，避免整页重建把焦点/键盘弄丢。 */
    private LinearLayout host;
    private TextView countText;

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

    /**
     * 工具条：搜索框 + 筛选 + 排序 + 命中计数（对应网页 #mdFilter 那一整条）。
     *
     * 为什么不把域/能力/档位/价格都摊成一行 chip：手机上要横滑四次才看得全，而且
     * 一改条件整条工具条就重排，手指位置全变。改成「搜索框常驻 + 两个按钮 + 计数」，
     * 详细条件收进弹窗 —— 选项数量与网页完全一致，只是不再一次铺满屏宽。
     */
    private View filterBar() {
        LinearLayout box = new LinearLayout(a);
        box.setOrientation(LinearLayout.VERTICAL);
        box.setPadding(0, 0, 0, Theme.dp(a, Theme.S2));

        final EditText et = new EditText(a);
        et.setHint("搜索模型 ID / 名称 / 描述 / 厂商");
        et.setTextSize(14f);
        et.setSingleLine(true);
        et.setTypeface(Theme.sans(a));
        et.setText(qText);
        et.setBackground(Theme.ripple(a,
                Theme.outlined(a, Theme.OVERLAY_SOFT, Theme.R_CTRL, Theme.LINE, 1), Theme.RIPPLE));
        et.setPadding(Theme.dp(a, Theme.S3), Theme.dp(a, Theme.S1), Theme.dp(a, Theme.S3), Theme.dp(a, Theme.S1));
        et.addTextChangedListener(new TextWatcher() {
            public void beforeTextChanged(CharSequence s, int a1, int b, int c) { }
            public void onTextChanged(CharSequence s, int a1, int b, int c) { }
            public void afterTextChanged(Editable s) {
                qText = s == null ? "" : s.toString();
                q = qText.trim().toLowerCase(Locale.US);
                // 输入即筛（本地内存过滤，不打接口），与网页 120ms 防抖后的效果一致；
                // 这里更直接：手机键盘逐字输入，任何延迟都会让人以为没生效。
                if (host != null) renderList(host);
            }
        });
        box.addView(et);

        HorizontalScrollView hs = new HorizontalScrollView(a);
        hs.setHorizontalScrollBarEnabled(false);
        LinearLayout bar = new LinearLayout(a);
        bar.setOrientation(LinearLayout.HORIZONTAL);
        bar.setGravity(Gravity.CENTER_VERTICAL);
        bar.setPadding(0, Theme.dp(a, Theme.S2), 0, 0);
        hs.addView(bar);
        box.addView(hs);

        TextView filterBtn = Theme.pill(a, filterLabel(), !filtersActive());
        filterBtn.setOnClickListener(new View.OnClickListener() {
            public void onClick(View v) { openFilterSheet(); }
        });
        bar.addView(filterBtn, pillLp());

        TextView sortBtn = Theme.pill(a, "排序：" + sortLabel(sortMode), false);
        sortBtn.setOnClickListener(new View.OnClickListener() {
            public void onClick(View v) { openSortSheet(); }
        });
        bar.addView(sortBtn, pillLp());

        if (filtersActive() || !"default".equals(sortMode)) {
            TextView reset = Theme.pill(a, "重置", false);
            reset.setOnClickListener(new View.OnClickListener() {
                public void onClick(View v) { resetFilters(); }
            });
            bar.addView(reset, pillLp());
        }

        countText = Theme.text(a, "", 11.5f, Theme.INK3, 0);
        LinearLayout.LayoutParams clp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        clp.leftMargin = Theme.dp(a, Theme.S3);
        bar.addView(countText, clp);
        return box;
    }

    private LinearLayout.LayoutParams pillLp() {
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.rightMargin = Theme.dp(a, Theme.S2);
        return lp;
    }

    /** 筛选按钮上的标签：有生效条件时显示条数，否则「筛选」。 */
    private String filterLabel() {
        int n = 0;
        if (!"all".equals(realmFilter)) n++;
        if (!capFilter.isEmpty()) n++;
        if (!effortFilter.isEmpty()) n++;
        if (!promoFilter.isEmpty()) n++;
        if (showAll) n++;
        return n == 0 ? "筛选" : "筛选 · " + n;
    }

    private boolean filtersActive() {
        return !"all".equals(realmFilter) || !capFilter.isEmpty() || !effortFilter.isEmpty()
                || !promoFilter.isEmpty() || showAll || !q.isEmpty();
    }

    private void resetFilters() {
        q = ""; qText = ""; realmFilter = "all"; capFilter = ""; effortFilter = "";
        promoFilter = ""; sortMode = "default"; showAll = false;
        renderModels();
    }

    private static String sortLabel(String mode) {
        if ("rate".equals(mode)) return "倍率低→高";
        if ("context".equals(mode)) return "上下文大→小";
        if ("output".equals(mode)) return "输出大→小";
        if ("name".equals(mode)) return "ID A→Z";
        return "上游默认";
    }

    /** 排序：五个选项与网页 mdSort 完全一致。 */
    private void openSortSheet() {
        final String[] values = {"default", "rate", "context", "output", "name"};
        final String[] labels = {"上游默认顺序", "积分倍率 低 → 高", "上下文长度 大 → 小",
                "最大输出 大 → 小", "模型 ID A → Z"};
        int checked = 0;
        for (int i = 0; i < values.length; i++) if (values[i].equals(sortMode)) { checked = i; break; }
        Sheet.single(a, "排序方式", labels, checked, new Sheet.Pick() {
            public void onPick(int idx) {
                sortMode = values[idx];
                renderModels();
            }
        });
    }

    /** 筛选弹窗：四组单选 + 一个开关，点「应用」才生效。 */
    private void openFilterSheet() {
        LinearLayout col = Theme.column(a);
        final String[] pick = {realmFilter, capFilter, effortFilter, promoFilter};
        final boolean[] inclDenied = {showAll};
        final List<List<TextView>> groups = new ArrayList<List<TextView>>();

        addGroup(col, groups, "域", new String[]{"all", "cn", "global"},
                new String[]{"全部域", "国内版 CN", "国际版 Global"}, pick, 0);
        addGroup(col, groups, "能力", new String[]{"", "tool", "vision", "reasoning", "default"},
                new String[]{"全部", "工具调用", "视觉", "思考", "默认模型"}, pick, 1);
        addGroup(col, groups, "思考档位",
                new String[]{"", "off", "low", "medium", "high", "xhigh", "max"},
                new String[]{"全部", "可关思考", "low", "medium", "high", "xhigh", "max"}, pick, 2);
        addGroup(col, groups, "价格", new String[]{"", "promo", "free", "discount"},
                new String[]{"全部", "有折扣 / 限时免费", "限时免费", "打折（非免费）"}, pick, 3);

        final CheckBox tier = new CheckBox(a);
        tier.setText("显示等级不支持的模型");
        tier.setChecked(inclDenied[0]);
        tier.setTextSize(12.5f);
        tier.setTextColor(Theme.INK2);
        tier.setPadding(0, Theme.dp(a, Theme.S3), 0, 0);
        tier.setOnCheckedChangeListener(new android.widget.CompoundButton.OnCheckedChangeListener() {
            public void onCheckedChanged(android.widget.CompoundButton b, boolean checked) {
                inclDenied[0] = checked;
            }
        });
        col.addView(tier);

        Sheet.custom(a, "筛选", col, "应用", new Runnable() {
            public void run() {
                realmFilter = pick[0];
                capFilter = pick[1];
                effortFilter = pick[2];
                promoFilter = pick[3];
                showAll = inclDenied[0];
                renderModels();
            }
        });
    }

    /** 一组 chip：点一个立刻换选中态（不等「应用」），便于连续调多个条件。 */
    private void addGroup(LinearLayout col, List<List<TextView>> groups, String label,
                          final String[] values, final String[] labels,
                          final String[] pick, final int idx) {
        col.addView(Theme.label(a, label));
        HorizontalScrollView hs = new HorizontalScrollView(a);
        hs.setHorizontalScrollBarEnabled(false);
        LinearLayout row = new LinearLayout(a);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setPadding(0, Theme.dp(a, Theme.S1), 0, 0);
        hs.addView(row);
        col.addView(hs);
        final List<TextView> chips = new ArrayList<TextView>();
        for (int i = 0; i < values.length; i++) {
            final int k = i;
            final TextView chip = Theme.pill(a, labels[i], values[i].equals(pick[idx]));
            chip.setOnClickListener(new View.OnClickListener() {
                public void onClick(View v) {
                    pick[idx] = values[k];
                    for (int j = 0; j < chips.size(); j++) setPillOn(chips.get(j), j == k);
                }
            });
            chips.add(chip);
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
            lp.rightMargin = Theme.dp(a, Theme.S2);
            row.addView(chip, lp);
        }
        groups.add(chips);
    }

    /** 就地切换 pill 的选中样式（Theme.pill 的选中态是构造时定死的，这里重设一遍）。 */
    private void setPillOn(TextView v, boolean on) {
        v.setTextColor(on ? Theme.ON_ACCENT : Theme.INK2);
        v.setBackground(on ? Theme.round(a, Theme.ACCENT, Theme.R_PILL)
                : Theme.ripple(a, Theme.outlined(a, Theme.OVERLAY_SOFT, Theme.R_PILL, Theme.LINE, 1),
                        Theme.RIPPLE));
    }

    // ── 筛选与排序（与网页 mdMatch / mdSortList 一一对应，包括判定顺序）──────────

    /** 参与关键字搜索的字段：ID / 名称 / 厂商 / 描述 / 标签，拼成一个串再做 AND 分词。 */
    private static String searchText(PanelService.ModelInfo m) {
        StringBuilder sb = new StringBuilder();
        for (String part : new String[]{m.id, m.name, m.vendor, m.description, m.tags}) {
            if (part != null && !part.isEmpty()) sb.append(part).append(' ');
        }
        return sb.toString().toLowerCase(Locale.US);
    }

    private boolean match(PanelService.ModelInfo m) {
        if (!q.isEmpty()) {
            String text = searchText(m);
            // 空格分词后逐个匹配：多关键词是 AND（网页同口径，便于「cn 视觉」这类组合查询）。
            for (String kw : q.split("\\s+")) {
                if (kw.isEmpty()) continue;
                if (!text.contains(kw)) return false;
            }
        }
        if (!"all".equals(realmFilter)) {
            String realm = m.id.contains(":") ? m.id.substring(0, m.id.indexOf(':')) : "";
            if (!realmFilter.equals(realm)) return false;
        }
        if ("tool".equals(capFilter) && !m.tools) return false;
        if ("vision".equals(capFilter) && !m.images) return false;
        if ("reasoning".equals(capFilter) && !m.reasoning) return false;
        if ("default".equals(capFilter) && !m.isDefault) return false;
        if ("off".equals(effortFilter)) {
            if (!m.canDisableThinking) return false;
        } else if (!effortFilter.isEmpty() && !m.efforts.contains(effortFilter)) {
            return false;
        }
        if ("promo".equals(promoFilter) && !m.hasPromoFactor && TextUtils.isEmpty(m.promoLabel)) return false;
        if ("free".equals(promoFilter) && !(m.hasPromoFactor && m.promoFactor == 0)) return false;
        if ("discount".equals(promoFilter) && !(m.hasPromoFactor && m.promoFactor > 0)) return false;
        return true;
    }

    /** 倍率排序值：有优惠价用优惠价，否则用牌价；取不到排最后（网页返回 Infinity 同义）。 */
    private static double rateValue(PanelService.ModelInfo m) {
        double raw = m.hasPromo() ? m.promoCredits : m.credits;
        return raw > 0 ? raw : Double.MAX_VALUE;
    }

    /** 排序：返回新列表，不改动 all 的原始（上游）顺序，便于「重置」回到默认。 */
    private List<PanelService.ModelInfo> sorted(List<PanelService.ModelInfo> list) {
        List<PanelService.ModelInfo> out = new ArrayList<PanelService.ModelInfo>(list);
        if ("rate".equals(sortMode)) {
            java.util.Collections.sort(out, new java.util.Comparator<PanelService.ModelInfo>() {
                public int compare(PanelService.ModelInfo x, PanelService.ModelInfo y) {
                    return Double.compare(rateValue(x), rateValue(y));
                }
            });
        } else if ("context".equals(sortMode)) {
            java.util.Collections.sort(out, new java.util.Comparator<PanelService.ModelInfo>() {
                public int compare(PanelService.ModelInfo x, PanelService.ModelInfo y) {
                    return Long.compare(y.contextLength, x.contextLength);
                }
            });
        } else if ("output".equals(sortMode)) {
            java.util.Collections.sort(out, new java.util.Comparator<PanelService.ModelInfo>() {
                public int compare(PanelService.ModelInfo x, PanelService.ModelInfo y) {
                    return Long.compare(y.maxOutputTokens, x.maxOutputTokens);
                }
            });
        } else if ("name".equals(sortMode)) {
            java.util.Collections.sort(out, new java.util.Comparator<PanelService.ModelInfo>() {
                public int compare(PanelService.ModelInfo x, PanelService.ModelInfo y) {
                    return x.id.compareToIgnoreCase(y.id);
                }
            });
        }
        return out;
    }

    private void renderList(LinearLayout list) {
        host = list; // 搜索框输入时要直接重绘这块（不走整页重建，键盘不会掉）
        list.removeAllViews();
        List<PanelService.ModelInfo> shown = new ArrayList<PanelService.ModelInfo>();
        for (PanelService.ModelInfo m : all) if (match(m)) shown.add(m);
        shown = sorted(shown);
        // 计数与网页 #mdCount 同文案：未筛时「N 个模型」，筛过「命中 M / N 个模型」。
        if (countText != null) {
            countText.setText(all.isEmpty() ? ""
                    : (shown.size() != all.size()
                        ? "命中 " + shown.size() + " / " + all.size() + " 个模型"
                        : all.size() + " 个模型"));
        }
        if (shown.isEmpty()) {
            list.addView(Theme.empty(a, filtersActive() ? "没有符合筛选条件的模型（可点「重置」）" : "没有可用模型"));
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
