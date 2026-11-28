package com.workbuddy.api;

import android.content.Context;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.ArrayList;
import java.util.List;

/**
 * 网关数据层：**只负责取数与解析**，不含任何 android.view / widget 引用。
 *
 * UI（Console.java / ConfigActivity.java）只与本类打交道，拿到的是这里定义的模型对象，
 * 不再自己读 JSONObject —— 这样「界面长什么样」与「接口返回什么形状」彻底解耦：
 *   - 接口加字段：改本类；
 *   - 界面改版：改 Console；
 *   - 两者都不需要动另一边的代码。
 *
 * 传输层仍是 PanelApi（鉴权/超时/错误文案），本类只做「路径 + 解析 + 模型」。
 */
final class PanelService {

    private final Context ctx;

    PanelService(Context c) { this.ctx = c.getApplicationContext(); }

    // ── 回调 ───────────────────────────────────────────────────────────────
    interface Cb<T> {
        void ok(T value);
        void fail(String msg);
    }

    /** 二进制下载回调（导出账号）。 */
    interface FileCb {
        void ok(byte[] data, String filename);
        void fail(String msg);
    }

    // ── 模型 ───────────────────────────────────────────────────────────────
    static final class Account {
        String uid = "", nickname = "", remark = "", group = "", realm = "", override = "";
        long credits, creditsTotal;
        /**
         * 积分到期（issue #167 第 3 条）。后端 pool.Status 已经在 /panel/api/overview 的
         * accounts[] 里给出这三个键。
         *
         * 注意 earliestExpiry **永远有值**：Go 的 time.Time 是 struct，`omitempty` 对它
         * 无效，无到期时序列化成 0001-01-01T00:00:00Z。所以判定必须看「解析出来的年份
         * 是否 < 2000」，不能只看字符串空不空（网页端 hasRealTime() 同一个理由）。
         */
        String earliestExpiry = "";
        long earliestRemaining, creditsExpiring;
        int success, errTotal, inFlight;
        boolean cooling, disabled, paused, enterprise, apiKey;
        /** 令牌来自企业切换会话（token_source=enterprise_switch）：改定性改不了它。 */
        boolean enterpriseSession;
        String disabledReason = "";
        String statusText() {
            if (disabled) return "已禁用";
            if (paused) return "已暂停选号";
            if (cooling) return "冷却中";
            return "可用";
        }
        /**
         * 国际版账号（realm=global）。与网页的 `s.realm === 'global'` 同一口径。
         *
         * 为什么单列一个方法而不是各处比字符串：国际区有多处**独立**的「不适用」——
         * 没有 daily-checkin 端点、任务只读、成长任务体系不开放。散着比字符串迟早漏一处，
         * 而漏掉的地方长出来的就是「点了必然失败」的按钮。
         */
        boolean isGlobal() { return "global".equals(realm); }
    }

    static final class Overview {
        int total, healthy, cooling, disabled, paused, sticky;
        String version = "", redisMode = "";
        boolean authRequired;
        long uptimeSec;
        final List<Account> accounts = new ArrayList<Account>();
        final List<ModelLock> modelLocks = new ArrayList<ModelLock>();
    }

    /**
     * 模型锁池的一行（/panel/api/overview 的 model_locks[]，Go 侧 pool.ModelLockRow）。
     *
     * 为什么原生端需要它：上游按 (账号, 模型) 记限流，一个模型被全池锁住时，聊天只会
     * 回 no_healthy_account —— 用户看不出「是这个模型不能用」还是「号都挂了」。
     * 网页面板早就有这张表（视图「账号池 → 模型锁池」），原生端此前完全没有。
     */
    static final class ModelLock {
        /** 模型 id（不带 realm 前缀）。 */
        String model = "", realm = "";
        /** 参与选号的账号数（禁用/暂停号不计，与 ModelBlocked 同口径）。 */
        int total, servable, locked;
        /** locked（全被模型冷却挡住）/ starved（没有号空闲，等一会就好）/ partial（部分被锁）。 */
        String state = "";
        /** 最早 / 全部解锁时刻（RFC3339；零值会是 0001-01-01，判定看年份）。 */
        String unlockAt = "", fullyUnlockAt = "";
        /** 上游原文（取最早解锁那个号的冷却原因）。 */
        String reason = "";

        /** 能否此刻服务该模型：有号、且不是 locked/starved。 */
        boolean usable() { return servable > 0; }

        String stateText() {
            if ("locked".equals(state)) return "全部锁定";
            if ("starved".equals(state)) return "无号空闲";
            if ("partial".equals(state)) return "部分锁定";
            return state;
        }
    }

    static final class Usage {
        long requests, errors, promptTokens, completionTokens, totalTokens;
        double cacheHitRate, avgLatencyMs, avgTps, credits, creditsPer1M;
        String from = "", to = "";
        static final class Row { String key = "", extra = "", realm = ""; long requests, tokens; double credits; }
        final List<Row> byAccount = new ArrayList<Row>(), byModel = new ArrayList<Row>();
        /**
         * 时间序列点（后端 Snapshot.series）。scope = "hour" | "day"，后端把「日桶升序 +
         * 小时桶升序」拼成一条，**两段混在一起**：24H 只取 hour、更长的区间只取 day，
         * 否则同一段会被画两遍（issue #167 第 2 条）。
         */
        static final class Point { String t = "", scope = ""; long requests, tokens; double credits; }
        final List<Point> series = new ArrayList<Point>();
    }

    /**
     * 「模型与档位」一行。
     *
     * 字段与网页面板同源：GET /panel/api/models（?all=1 时连「本池每个号都用不了」的
     * 模型一起返回并打 tier_denied）。壳侧**不做任何推断** —— 价格口径、档位列表、
     * 网关实际会注入的档位全部由后端算好，否则手机与网页会各说一套。
     */
    static final class ModelInfo {
        String id = "", name = "", description = "", vendor = "", tier = "", tags = "";
        String promoLabel = "", promoNote = "";
        String defaultEffort = "", gatewayEffort = "", busy = "";
        double credits, promoCredits, promoFactor;
        boolean hasPromoFactor;
        boolean reasoning, images, tools, canDisableThinking, onlyReasoning, isDefault;
        boolean gatewayPolicyEnabled = true;
        boolean hidden, tierDenied, imageGeneration;
        long contextLength, maxOutputTokens;
        final List<String> efforts = new ArrayList<String>();

        /** 生效价与牌价不同（限时优惠）时才算有优惠。 */
        boolean hasPromo() { return hasPromoFactor && promoCredits > 0; }
    }

    /**
     * 模型限流映射的一行（GET /panel/api/model_limits 的 view.rows）。
     *
     * 壳侧只取「看板需要的十几项」：口径、配额、已用、剩余、状态、降级链。
     * 数字一律用后端算好的（页面与请求路径读同一份口径），壳里不做任何额度算术。
     */
    static final class LimitRow {
        String realm = "", model = "", fullName = "", rate = "", source = "", onHit = "";
        String limitState = "", chainSource = "", quotaResetAt = "", note = "";
        long windowSec, quotaTokens, usedTokens, remainTokens;
        double quotaCredits, usedCredits, remainCredits, pct, creditPct;
        int routableAccounts, limitedAccounts, retryAfterSec;
        boolean inferred, zeroRate, degrading;
        final List<String> chain = new ArrayList<String>();

        boolean tight() {
            return "tight".equals(limitState) || "over".equals(limitState) || pct >= 0.8 || creditPct >= 0.8;
        }
        String realmLabel() {
            if ("cn".equals(realm)) return "国内版";
            if ("global".equals(realm)) return "国际版";
            return realm;
        }
    }

    static final class Queue {
        boolean running, started;
        int total, conc;
        static final class Item { String uid = "", nickname = "", code = "", status = "", message = ""; }
        final List<Item> items = new ArrayList<Item>();
    }

    static final class Job {
        String uid = "", status = "", message = "", error = "", updatedAt = "";
        String jobId = "", currentTask = "";
        int total, completed, failed, skipped;

        static Job from(JSONObject j) {
            Job x = new Job();
            if (j == null) return x;
            x.uid = j.optString("uid"); x.status = j.optString("status");
            x.message = j.optString("message"); x.error = j.optString("error");
            x.updatedAt = j.optString("updated_at");
            x.jobId = j.optString("job_id"); x.currentTask = j.optString("current_task");
            x.total = j.optInt("total"); x.completed = j.optInt("completed");
            x.failed = j.optInt("failed"); x.skipped = j.optInt("skipped");
            return x;
        }

        /** 已处理项数（作业总项数未知时用它当分母的下界）。 */
        int handled() { return completed + failed + skipped; }
    }

    static final class Pkg {
        String name = "", endTime = "";
        long remain, size;
    }
    static final class PkgAccount {
        String uid = "", nickname = "", realm = "", plan = "", planEvidence = "", error = "";
        long remain, size;
        final List<Pkg> packages = new ArrayList<Pkg>();
    }

    static final class BalanceSeries {
        String uid = "", name = "", realm = "";
        long current, min, max, change;
        final List<Float> values = new ArrayList<Float>();
    }

    static final class Voucher {
        String prize = "", code = "", validTo = "";
    }
    static final class VoucherAccount {
        String uid = "", nickname = "", error = "";
        final List<Voucher> vouchers = new ArrayList<Voucher>();
    }

    static final class ErrStat {
        String account = "", kind = "", code = "", model = "", last = "", sev = "warn",
                until = "", sample = "";
        int count;
    }
    static final class ErrSummary {
        int scanned;
        String updatedAt = "";
        final List<ErrStat> rows = new ArrayList<ErrStat>();
    }

    static final class Metrics {
        long completed, inFlight, succeeded, failed;
        double successRate, httpSuccessRate, avgDurationMs;
        boolean archiveEnabled;
        int archiveFiles;
        double archiveBytes;
    }

    static final class LogRow { String time = "", channel = "", text = ""; }

    static final class ReqEvent {
        String time = "", requestId = "", path = "", account = "", model = "", modelEff = "",
                outcome = "", clientIp = "", userAgent = "", context = "";
        int status;
        long durationMs, ttfbMs, promptTokens, completionTokens, totalTokens;
        double credit;
        boolean creditKnown;
        long cacheHit, cacheMiss;
        int toolsDeclared, toolCalls;
    }

    static final class TaskItem {
        String code = "", title = "", acceptStatus = "";
        int current, target, credit;
        boolean claimable, claimed, locked;
    }
    static final class TasksView {
        String realm = "", message = "";
        boolean canAccept = true, canClaim = true, canAuto = true;
        final List<TaskItem> tasks = new ArrayList<TaskItem>();
    }

    static final class TaskResult {
        String message = "", error = "";
        /** 签到四态：checked / already / pending / failed / skipped（其它接口留空）。 */
        String state = "";
        /** 本次真实发放的积分；-1 = 上游没带回（不能当 0 显示）。 */
        int credit = -1;
        int accepted, done, skipped, failed;
    }

    static final class ProbeResult { String verdict = "", detail = ""; }

    static final class ModelSwitch { String model = ""; boolean off; }

    static final class ImportResult {
        int imported, skipped, total;
        final List<String> errors = new ArrayList<String>();
    }

    static final class LoginStart { String state = "", url = ""; }
    static final class LoginPoll { boolean done; String uid = "", error = ""; }

    // ── 账号池 ─────────────────────────────────────────────────────────────
    void overview(final Cb<Overview> cb) {
        PanelApi.get(ctx, "/panel/api/overview", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                Overview v = new Overview();
                v.total = o.optInt("total"); v.healthy = o.optInt("healthy");
                v.cooling = o.optInt("cooling"); v.disabled = o.optInt("disabled");
                v.paused = o.optInt("paused"); v.sticky = o.optInt("sticky_sessions");
                v.version = o.optString("version", ""); v.redisMode = o.optString("redis_mode", "");
                v.authRequired = o.optBoolean("auth_required");
                v.uptimeSec = o.optLong("uptime_sec");
                JSONArray arr = o.optJSONArray("accounts");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject s = arr.optJSONObject(i);
                    if (s == null) continue;
                    Account a = new Account();
                    a.uid = s.optString("uid"); a.nickname = s.optString("nickname");
                    a.remark = s.optString("remark"); a.group = s.optString("group");
                    a.realm = s.optString("realm");
                    a.override = s.optString("enterprise_override");
                    a.credits = s.optLong("credits"); a.creditsTotal = s.optLong("credits_total");
                    a.earliestExpiry = s.optString("credits_earliest_expiry");
                    a.earliestRemaining = s.optLong("credits_earliest_remaining");
                    a.creditsExpiring = s.optLong("credits_expiring");
                    a.success = s.optInt("success_count"); a.errTotal = s.optInt("err_total");
                    a.inFlight = s.optInt("in_flight");
                    a.cooling = s.optBoolean("cooling"); a.disabled = s.optBoolean("disabled");
                    a.paused = s.optBoolean("paused"); a.enterprise = s.optBoolean("enterprise");
                    a.enterpriseSession = s.optBoolean("enterprise_session");
                    a.apiKey = s.optBoolean("api_key");
                    a.disabledReason = s.optString("disabled_reason");
                    v.accounts.add(a);
                }
                JSONArray locks = o.optJSONArray("model_locks");
                for (int i = 0; locks != null && i < locks.length(); i++) {
                    JSONObject s = locks.optJSONObject(i);
                    if (s == null) continue;
                    ModelLock m = new ModelLock();
                    m.model = s.optString("model");
                    m.realm = s.optString("realm");
                    m.total = s.optInt("total");
                    m.servable = s.optInt("servable");
                    m.locked = s.optInt("locked");
                    m.state = s.optString("state");
                    m.unlockAt = s.optString("unlock_at");
                    m.fullyUnlockAt = s.optString("fully_unlock_at");
                    m.reason = s.optString("reason");
                    v.modelLocks.add(m);
                }
                cb.ok(v);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void reloadAccounts(final Cb<String> cb) {
        PanelApi.post(ctx, "/panel/api/accounts/reload", new JSONObject(), new PanelApi.Cb() {
            public void ok(JSONObject o) { cb.ok("目录已重载"); }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void checkin(String uid, final Cb<TaskResult> cb) {
        PanelApi.post(ctx, account(uid) + "/checkin", null, new PanelApi.Cb() {
            public void ok(JSONObject o) {
                TaskResult r = new TaskResult();
                r.message = o.optString("checkin_message");
                // 四态是权威答复：只凭 checkin_done 会把「今天早就签过」说成签到成功。
                r.state = o.optString("checkin_state");
                if (o.has("checkin_credit")) r.credit = o.optInt("checkin_credit");
                if (o.optBoolean("checkin_skipped")) r.error = "skipped";
                else if (!o.optBoolean("checkin_done")) r.error = "not_done";
                if (o.has("balance_error")) r.error = o.optString("balance_error");
                if (o.has("credits")) r.message = r.message + "|" + o.optLong("credits")
                        + "|" + o.optLong("credits_total");
                cb.ok(r);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void balance(String uid, final Cb<long[]> cb) {
        PanelApi.post(ctx, account(uid) + "/balance", null, new PanelApi.Cb() {
            public void ok(JSONObject o) { cb.ok(new long[]{o.optLong("credits"), o.optLong("credits_total")}); }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void pause(String uid, boolean paused, final Cb<String> cb) {
        post(account(uid) + (paused ? "/resume" : "/pause"), null, cb);
    }

    void disable(String uid, boolean disable, final Cb<String> cb) {
        post(account(uid) + (disable ? "/disable" : "/revive"), null, cb);
    }

    void remove(String uid, final Cb<String> cb) { post(account(uid) + "/remove", null, cb); }

    void enterprise(String uid, String override, final Cb<Boolean> cb) {
        try {
            JSONObject body = new JSONObject();
            body.put("override", override);
            PanelApi.post(ctx, account(uid) + "/enterprise", body, new PanelApi.Cb() {
                public void ok(JSONObject o) { cb.ok(o.optBoolean("changed")); }
                public void fail(String msg) { cb.fail(msg); }
            });
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    void probeBan(String uid, final Cb<ProbeResult> cb) {
        PanelApi.post(ctx, account(uid) + "/probe_ban", null, new PanelApi.Cb() {
            public void ok(JSONObject o) {
                ProbeResult r = new ProbeResult();
                r.verdict = o.optString("verdict");
                r.detail = o.optString("detail");
                cb.ok(r);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void setRemark(String uid, String text, final Cb<String> cb) {
        try {
            JSONObject body = new JSONObject();
            body.put("remark", text);
            post(account(uid) + "/remark", body, cb);
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    void setGroup(String uid, String text, final Cb<String> cb) {
        try {
            JSONObject body = new JSONObject();
            body.put("group", text);
            post(account(uid) + "/group", body, cb);
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    void clearSkip(String uid, final Cb<String> cb) {
        try {
            JSONObject body = new JSONObject();
            body.put("clear", true);
            body.put("uid", uid);
            post("/panel/api/tasks/skip", body, cb);
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    // ── 模型开关 ───────────────────────────────────────────────────────────
    /** 模型与档位。showAll=true 时连「本池每个号都用不了」的模型也返回（带 tier_denied）。 */
    void models(final boolean showAll, final Cb<List<ModelInfo>> cb) {
        PanelApi.get(ctx, "/panel/api/models" + (showAll ? "?all=1" : ""), new PanelApi.Cb() {
            public void ok(JSONObject o) {
                List<ModelInfo> out = new ArrayList<ModelInfo>();
                JSONArray arr = o.optJSONArray("models");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject m = arr.optJSONObject(i);
                    if (m == null) continue;
                    ModelInfo mi = new ModelInfo();
                    mi.id = m.optString("id");
                    mi.name = m.optString("name", mi.id);
                    mi.description = m.optString("description");
                    mi.vendor = m.optString("vendor");
                    mi.tier = m.optString("tier");
                    mi.tags = m.optString("tags");
                    mi.credits = m.optDouble("credits", 0);
                    mi.promoCredits = m.optDouble("promo_credits", 0);
                    if (m.has("promo_factor")) { mi.promoFactor = m.optDouble("promo_factor", 0); mi.hasPromoFactor = true; }
                    mi.promoLabel = m.optString("promo_label");
                    mi.promoNote = m.optString("promo_note");
                    mi.reasoning = m.optBoolean("supports_reasoning");
                    mi.images = m.optBoolean("supports_images");
                    mi.tools = m.optBoolean("supports_tool_call");
                    mi.canDisableThinking = m.optBoolean("can_disable_thinking");
                    mi.onlyReasoning = m.optBoolean("only_reasoning");
                    mi.isDefault = m.optBoolean("is_default");
                    mi.defaultEffort = m.optString("default_effort");
                    mi.gatewayEffort = m.optString("gateway_effort");
                    mi.busy = m.optString("busy");
                    mi.hidden = m.optBoolean("hidden");
                    mi.tierDenied = m.optBoolean("tier_denied");
                    mi.imageGeneration = m.optBoolean("image_generation");
                    mi.contextLength = m.optLong("context_length", 0);
                    mi.maxOutputTokens = m.optLong("max_output_tokens", 0);
                    if (m.has("gateway_policy_enabled")) mi.gatewayPolicyEnabled = m.optBoolean("gateway_policy_enabled", true);
                    JSONArray ef = m.optJSONArray("supported_efforts");
                    for (int k = 0; ef != null && k < ef.length(); k++) {
                        String e = ef.optString(k);
                        if (e != null && e.length() > 0) mi.efforts.add(e);
                    }
                    out.add(mi);
                }
                cb.ok(out);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    /** 兼容旧调用：默认只要「本池有号能用」的模型。 */
    void models(final Cb<List<ModelInfo>> cb) { models(false, cb); }

    /** 下游可见性：POST model_hidden（关掉 = /v1/models 不列 + 点名调用直接拒绝，热生效）。 */
    void setModelHidden(String id, boolean hidden, final Cb<Boolean> cb) {
        try {
            JSONObject body = new JSONObject();
            body.put("id", id);
            body.put("hidden", hidden);
            post("/panel/api/model_hidden", body, new Cb<String>() {
                public void ok(String s) { cb.ok(true); }
                public void fail(String msg) { cb.fail(msg); }
            });
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    /** 网关思考档位：POST model_effort（写进 config 的思考档位策略，热生效）。 */
    void setModelEffort(String id, String effort, final Cb<Boolean> cb) {
        try {
            JSONObject body = new JSONObject();
            body.put("id", id);
            body.put("effort", effort);
            post("/panel/api/model_effort", body, new Cb<String>() {
                public void ok(String s) { cb.ok(true); }
                public void fail(String msg) { cb.fail(msg); }
            });
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    /**
     * 模型限流映射：GET /panel/api/model_limits。
     *
     * tracker 未装配时后端回 503「模型限流映射未启用」—— 这个文案要原样透给用户，
     * 不能用空列表糊弄（空列表会被读成「额度全用光了」，与事实完全相反）。
     */
    void modelLimits(final Cb<List<LimitRow>> cb) {
        PanelApi.get(ctx, "/panel/api/model_limits", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                List<LimitRow> out = new ArrayList<LimitRow>();
                JSONObject view = o.optJSONObject("view");
                JSONArray rows = view == null ? null : view.optJSONArray("rows");
                for (int i = 0; rows != null && i < rows.length(); i++) {
                    JSONObject r = rows.optJSONObject(i);
                    if (r == null) continue;
                    LimitRow x = new LimitRow();
                    x.realm = r.optString("realm");
                    x.model = r.optString("model");
                    x.fullName = r.optString("full_name", x.model);
                    x.rate = r.optString("rate");
                    x.source = r.optString("source");
                    x.onHit = r.optString("on_hit");
                    x.limitState = r.optString("limit_state");
                    x.chainSource = r.optString("chain_source");
                    x.quotaResetAt = r.optString("quota_reset_at");
                    x.note = r.optString("note");
                    x.zeroRate = r.optBoolean("zero_rate");
                    x.degrading = r.optBoolean("degrading");
                    x.routableAccounts = r.optInt("routable_accounts");
                    x.limitedAccounts = r.optInt("limited_accounts");
                    x.retryAfterSec = r.optInt("retry_after_sec");
                    JSONObject q = r.optJSONObject("quota");
                    if (q != null) {
                        x.windowSec = q.optLong("window_sec");
                        x.quotaTokens = q.optLong("token_per_pool");
                        x.quotaCredits = q.optDouble("credit_per_pool", 0);
                        x.inferred = q.optBoolean("inferred");
                    }
                    JSONObject p = r.optJSONObject("pool");
                    if (p != null) {
                        x.quotaTokens = p.optLong("quota_tokens", x.quotaTokens);
                        x.usedTokens = p.optLong("used_tokens");
                        x.remainTokens = p.optLong("remaining_tokens");
                        x.pct = p.optDouble("pct", 0);
                        x.quotaCredits = p.optDouble("quota_credits", x.quotaCredits);
                        x.usedCredits = p.optDouble("used_credits", 0);
                        x.remainCredits = p.optDouble("remaining_credits", 0);
                        x.creditPct = p.optDouble("credit_pct", 0);
                    }
                    JSONArray ch = r.optJSONArray("chain");
                    for (int k = 0; ch != null && k < ch.length(); k++) {
                        JSONObject st = ch.optJSONObject(k);
                        if (st == null) continue;
                        String nm = st.optString("model");
                        if (st.optBoolean("zero_rate")) nm += "(免费)";
                        x.chain.add(nm);
                    }
                    out.add(x);
                }
                // 与网页一致：池级已用额度降序（先看谁在烧钱），同已用按剩余升序。
                java.util.Collections.sort(out, new java.util.Comparator<LimitRow>() {
                    public int compare(LimitRow a, LimitRow b) {
                        int c = Double.compare(b.usedCredits, a.usedCredits);
                        if (c != 0) return c;
                        c = Long.compare(a.remainTokens, b.remainTokens);
                        if (c != 0) return c;
                        return a.fullName.compareTo(b.fullName);
                    }
                });
                cb.ok(out);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void modelsOff(String uid, final Cb<List<String>> cb) {
        PanelApi.get(ctx, account(uid) + "/models_off", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                List<String> out = new ArrayList<String>();
                JSONArray arr = o.optJSONArray("list");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject it = arr.optJSONObject(i);
                    if (it != null) out.add(it.optString("model"));
                }
                cb.ok(out);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void setModelOff(String uid, String model, boolean off, final Cb<String> cb) {
        try {
            JSONObject body = new JSONObject();
            body.put("model", model);
            body.put("off", off);
            post(account(uid) + "/model_toggle", body, cb);
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    // ── 任务 ───────────────────────────────────────────────────────────────
    void tasks(String uid, final Cb<TasksView> cb) {
        PanelApi.get(ctx, account(uid) + "/tasks", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                TasksView v = new TasksView();
                v.realm = o.optString("realm"); v.message = o.optString("message");
                JSONObject caps = o.optJSONObject("capabilities");
                if (caps != null) {
                    v.canAccept = caps.optBoolean("accept", true);
                    v.canClaim = caps.optBoolean("claim", true);
                    v.canAuto = caps.optBoolean("automate", true);
                }
                JSONArray arr = o.optJSONArray("tasks");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject t = arr.optJSONObject(i);
                    if (t == null) continue;
                    TaskItem it = new TaskItem();
                    it.code = t.optString("task_code");
                    it.title = t.optString("title", it.code);
                    it.current = t.optInt("current"); it.target = t.optInt("target");
                    it.credit = t.optInt("credit");
                    it.claimable = t.optBoolean("claimable");
                    it.claimed = t.optBoolean("claimed");
                    it.locked = t.optBoolean("locked");
                    it.acceptStatus = t.optString("accept_status");
                    v.tasks.add(it);
                }
                cb.ok(v);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void acceptTask(String uid, String code, final Cb<String> cb) {
        try {
            JSONObject body = new JSONObject();
            JSONArray codes = new JSONArray();
            codes.put(code);
            body.put("task_codes", codes);
            post(account(uid) + "/tasks/accept", body, cb);
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    void claimTask(String uid, String code, final Cb<String> cb) {
        try {
            JSONObject body = new JSONObject();
            body.put("task_code", code);
            post(account(uid) + "/tasks/claim", body, cb);
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    void acceptAll(String uid, final Cb<TaskResult> cb) {
        PanelApi.post(ctx, account(uid) + "/tasks/accept_all", null, new PanelApi.Cb() {
            public void ok(JSONObject o) {
                TaskResult r = new TaskResult();
                r.accepted = o.optInt("accepted");
                cb.ok(r);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    /**
     * 一键完成（异步）：立刻返回受理的作业，进度靠 {@link #taskJob} 轮询。
     *
     * 以前这里是同步 POST，服务端要跑完整条流水线才回（几十秒到十几分钟），
     * 客户端那条连接一直被占住 —— 表现就是「点了一键完成，界面一个数据都刷不出来」。
     * 现在服务端 202 立即返回作业 ID，客户端拿着它轮询作业记录。
     *
     * 兼容旧网关：若响应里没有 async 标记（说明对面还是同步实现），把 results
     * 直接折算成一个终态作业交回去，不再轮询。
     */
    void autoAllAsync(String uid, final Cb<Job> cb) {
        PanelApi.postSlow(ctx, account(uid) + "/tasks/auto_all?async=1", null, new PanelApi.Cb() {
            public void ok(JSONObject o) {
                Job j = new Job();
                j.uid = uid;
                j.jobId = o.optString("job_id");
                if (!o.optBoolean("async")) {
                    JSONArray rs = o.optJSONArray("results");
                    for (int i = 0; rs != null && i < rs.length(); i++) {
                        JSONObject it = rs.optJSONObject(i);
                        String st = it == null ? "" : it.optString("status");
                        if ("done".equals(st)) j.completed++;
                        else if ("skipped".equals(st)) j.skipped++;
                        else j.failed++;
                    }
                    j.total = j.handled();
                    j.status = j.failed > 0 && j.completed > 0 ? "partial"
                            : j.failed > 0 ? "error" : "done";
                    j.message = "同步形态已完成";
                } else {
                    j.status = "running";
                    j.message = o.optString("message");
                }
                cb.ok(j);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    /** 单账号最新作业（异步一键完成的进度来源）。没有记录时 job 为 null。 */
    void taskJob(String uid, final Cb<Job> cb) {
        PanelApi.get(ctx, account(uid) + "/tasks/job", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                JSONObject j = o.optJSONObject("job");
                cb.ok(j == null ? null : Job.from(j));
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void queue(final Cb<Queue> cb) {
        PanelApi.get(ctx, "/panel/api/queue", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                Queue q = new Queue();
                q.running = o.optBoolean("running"); q.started = o.optBoolean("started");
                q.total = o.optInt("total"); q.conc = o.optInt("conc");
                JSONArray arr = o.optJSONArray("items");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject it = arr.optJSONObject(i);
                    if (it == null) continue;
                    Queue.Item x = new Queue.Item();
                    x.uid = it.optString("uid"); x.nickname = it.optString("nickname");
                    x.code = it.optString("code"); x.status = it.optString("status");
                    x.message = it.optString("message");
                    q.items.add(x);
                }
                cb.ok(q);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void jobs(final Cb<List<Job>> cb) {
        PanelApi.get(ctx, "/panel/api/tasks/jobs", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                List<Job> out = new ArrayList<Job>();
                JSONArray arr = o.optJSONArray("jobs");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject j = arr.optJSONObject(i);
                    if (j == null) continue;
                    out.add(Job.from(j));
                }
                cb.ok(out);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    // ── 统计 ───────────────────────────────────────────────────────────────
    void usage(int hours, final Cb<Usage> cb) {
        PanelApi.get(ctx, "/panel/api/usage?hours=" + hours, new PanelApi.Cb() {
            public void ok(JSONObject o) {
                Usage u = new Usage();
                u.from = o.optString("window_from"); u.to = o.optString("window_to");
                JSONObject t = o.optJSONObject("totals");
                if (t != null) {
                    u.requests = t.optLong("requests"); u.errors = t.optLong("errors");
                    u.promptTokens = t.optLong("prompt_tokens");
                    u.completionTokens = t.optLong("completion_tokens");
                    u.totalTokens = t.optLong("total_tokens");
                    u.cacheHitRate = t.optDouble("cache_hit_rate", 0);
                    u.avgLatencyMs = t.optDouble("avg_latency_ms", 0);
                    u.avgTps = t.optDouble("avg_tokens_per_second", 0);
                    u.credits = t.optDouble("credits", 0);
                    u.creditsPer1M = t.optDouble("credits_per_1m_tokens", 0);
                }
                readUsageRows(o.optJSONArray("by_account"), u.byAccount);
                readUsageRows(o.optJSONArray("by_model"), u.byModel);
                JSONArray ser = o.optJSONArray("series");
                for (int i = 0; ser != null && i < ser.length(); i++) {
                    JSONObject p = ser.optJSONObject(i);
                    if (p == null) continue;
                    Usage.Point x = new Usage.Point();
                    x.t = p.optString("t"); x.scope = p.optString("scope");
                    x.requests = p.optLong("requests");
                    x.tokens = p.optLong("total_tokens");
                    x.credits = p.optDouble("credits", 0);
                    u.series.add(x);
                }
                cb.ok(u);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    private static void readUsageRows(JSONArray arr, List<Usage.Row> out) {
        for (int i = 0; arr != null && i < arr.length(); i++) {
            JSONObject r = arr.optJSONObject(i);
            if (r == null) continue;
            Usage.Row x = new Usage.Row();
            x.key = r.optString("key"); x.extra = r.optString("extra");
            x.realm = r.optString("realm");
            x.requests = r.optLong("requests"); x.tokens = r.optLong("total_tokens");
            x.credits = r.optDouble("credits", 0);
            out.add(x);
        }
    }

    void packages(final Cb<List<PkgAccount>> cb) {
        PanelApi.get(ctx, "/panel/api/packages", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                List<PkgAccount> out = new ArrayList<PkgAccount>();
                JSONArray arr = o.optJSONArray("accounts");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject r = arr.optJSONObject(i);
                    if (r == null) continue;
                    PkgAccount a = new PkgAccount();
                    a.uid = r.optString("uid"); a.nickname = r.optString("nickname");
                    a.realm = r.optString("realm"); a.plan = r.optString("plan");
                    a.planEvidence = r.optString("plan_evidence");
                    a.error = r.optString("error");
                    a.remain = r.optLong("remain"); a.size = r.optLong("size");
                    JSONArray ps = r.optJSONArray("packages");
                    for (int j = 0; ps != null && j < ps.length(); j++) {
                        JSONObject p = ps.optJSONObject(j);
                        if (p == null) continue;
                        Pkg x = new Pkg();
                        x.name = p.optString("name"); x.endTime = p.optString("end_time");
                        x.remain = p.optLong("remain"); x.size = p.optLong("size");
                        a.packages.add(x);
                    }
                    out.add(a);
                }
                cb.ok(out);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void balanceHistory(int days, final Cb<List<BalanceSeries>> cb) {
        PanelApi.get(ctx, "/panel/api/balance_history?days=" + days, new PanelApi.Cb() {
            public void ok(JSONObject o) {
                List<BalanceSeries> out = new ArrayList<BalanceSeries>();
                JSONArray arr = o.optJSONArray("series");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject s = arr.optJSONObject(i);
                    if (s == null) continue;
                    BalanceSeries b = new BalanceSeries();
                    b.uid = s.optString("uid"); b.name = s.optString("name", b.uid);
                    b.realm = s.optString("realm");
                    b.current = s.optLong("current");
                    b.min = s.optLong("min"); b.max = s.optLong("max");
                    b.change = s.optLong("change");
                    JSONArray pts = s.optJSONArray("points");
                    for (int j = 0; pts != null && j < pts.length(); j++) {
                        JSONObject p = pts.optJSONObject(j);
                        if (p != null) b.values.add((float) p.optDouble("c", 0));
                    }
                    out.add(b);
                }
                cb.ok(out);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void vouchers(final Cb<List<VoucherAccount>> cb) {
        PanelApi.get(ctx, "/panel/api/school/vouchers", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                List<VoucherAccount> out = new ArrayList<VoucherAccount>();
                JSONArray arr = o.optJSONArray("accounts");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject r = arr.optJSONObject(i);
                    if (r == null) continue;
                    VoucherAccount a = new VoucherAccount();
                    a.uid = r.optString("uid"); a.nickname = r.optString("nickname");
                    a.error = r.optString("error");
                    JSONArray vs = r.optJSONArray("vouchers");
                    for (int j = 0; vs != null && j < vs.length(); j++) {
                        JSONObject v = vs.optJSONObject(j);
                        if (v == null) continue;
                        Voucher x = new Voucher();
                        x.prize = v.optString("prize_name", v.optString("sku_code", "券"));
                        x.code = v.optString("code"); x.validTo = v.optString("valid_to");
                        a.vouchers.add(x);
                    }
                    out.add(a);
                }
                cb.ok(out);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void errors(final Cb<ErrSummary> cb) {
        PanelApi.get(ctx, "/panel/api/error_summary", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                ErrSummary s = new ErrSummary();
                s.scanned = o.optInt("scanned"); s.updatedAt = o.optString("updated_at");
                JSONArray arr = o.optJSONArray("rows");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject r = arr.optJSONObject(i);
                    if (r == null) continue;
                    ErrStat e = new ErrStat();
                    e.account = r.optString("account"); e.kind = r.optString("kind");
                    e.code = r.optString("code"); e.model = r.optString("model");
                    e.last = r.optString("last"); e.sev = r.optString("sev", "warn");
                    e.until = r.optString("until");
                    e.sample = r.optString("sample_full", r.optString("sample"));
                    e.count = r.optInt("count");
                    s.rows.add(e);
                }
                cb.ok(s);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void metrics(final Cb<Metrics> cb) {
        PanelApi.get(ctx, "/panel/api/request_metrics", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                Metrics m = new Metrics();
                m.completed = o.optLong("completed"); m.inFlight = o.optLong("in_flight");
                m.succeeded = o.optLong("succeeded"); m.failed = o.optLong("failed");
                m.successRate = o.optDouble("success_rate", 0);
                m.httpSuccessRate = o.optDouble("http_success_rate", 0);
                m.avgDurationMs = o.optDouble("avg_duration_ms", 0);
                JSONObject a = o.optJSONObject("archive");
                if (a != null) {
                    m.archiveEnabled = a.optBoolean("enabled");
                    m.archiveFiles = a.optInt("files");
                    m.archiveBytes = a.optDouble("bytes", 0);
                }
                cb.ok(m);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    // ── 日志 ───────────────────────────────────────────────────────────────
    void logs(final Cb<List<LogRow>> cb) {
        PanelApi.get(ctx, "/panel/api/logs", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                List<LogRow> out = new ArrayList<LogRow>();
                JSONArray arr = o.optJSONArray("entries");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject e = arr.optJSONObject(i);
                    if (e == null) continue;
                    LogRow r = new LogRow();
                    r.time = e.optString("ts"); r.channel = e.optString("ch");
                    r.text = e.optString("text");
                    out.add(r);
                }
                cb.ok(out);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void requestLogs(final Cb<List<ReqEvent>> cb) {
        PanelApi.get(ctx, "/panel/api/request_logs?limit=100", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                List<ReqEvent> out = new ArrayList<ReqEvent>();
                JSONArray arr = o.optJSONArray("entries");
                for (int i = 0; arr != null && i < arr.length(); i++) {
                    JSONObject e = arr.optJSONObject(i);
                    if (e == null) continue;
                    ReqEvent r = new ReqEvent();
                    r.time = e.optString("time"); r.requestId = e.optString("request_id");
                    r.path = e.optString("path"); r.account = e.optString("account");
                    r.model = e.optString("model"); r.modelEff = e.optString("model_eff");
                    r.status = e.optInt("status"); r.outcome = e.optString("outcome");
                    r.durationMs = e.optLong("duration_ms"); r.ttfbMs = e.optLong("ttfb_ms");
                    r.promptTokens = e.optLong("prompt_tokens");
                    r.completionTokens = e.optLong("completion_tokens");
                    r.totalTokens = e.optLong("total_tokens");
                    r.credit = e.optDouble("credit", 0); r.creditKnown = e.optBoolean("credit_known");
                    r.cacheHit = e.optLong("cache_hit_tokens"); r.cacheMiss = e.optLong("cache_miss_tokens");
                    r.toolsDeclared = e.optInt("tools_declared"); r.toolCalls = e.optInt("tool_calls");
                    r.clientIp = e.optString("client_ip"); r.userAgent = e.optString("user_agent");
                    Object ctxObj = e.opt("context");
                    r.context = ctxObj == null ? "" : String.valueOf(ctxObj);
                    out.add(r);
                }
                cb.ok(out);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void clearArchive(final Cb<String> cb) {
        post("/panel/api/request_logs/clear", null, cb);
    }

    // ── 配置 ───────────────────────────────────────────────────────────────
    interface ConfigCb { void ok(JSONObject cfg, String path); void fail(String msg); }

    /** 设置页那几个常用开关（值 + 保存时用到的原始配置）。 */
    static final class Settings {
        boolean checkin = true, travel = true, activity = true, webActivity = false,
                keepalive = true, panelLog = true;
        // 余额刷新（issue #194）：schedule.balance_refresh_minutes + balance_refresh_enabled。
        // 这是 #177 里除 wakelock 之外唯一一个用户可调、又真正影响耗电的项：每轮会对池内
        // 每个账号发一次真实上游额度查询。缺省 30（与 assets 模板一致）；老用户配置文件
        // 里可能是 5，load 时按实际值填，别用缺省盖掉。
        int balanceMinutes = 30;
        boolean balanceEnabled = true;
        String path = "";
    }

    private JSONObject rawConfig;

    void loadSettings(final Cb<Settings> cb) {
        loadConfig(new ConfigCb() {
            public void ok(JSONObject cfg, String path) {
                rawConfig = cfg;
                Settings st = new Settings();
                st.path = path;
                JSONObject sch = cfg.optJSONObject("schedule");
                if (sch != null) {
                    st.checkin = sch.optBoolean("checkin_enabled", true);
                    st.travel = sch.optBoolean("travel_enabled", true);
                    st.activity = sch.optBoolean("activity_enabled", true);
                    st.webActivity = sch.optBoolean("web_activity_enabled", false);
                    st.keepalive = sch.optBoolean("keepalive_enabled", true);
                    st.balanceMinutes = sch.optInt("balance_refresh_minutes", 30);
                    st.balanceEnabled = sch.optBoolean("balance_refresh_enabled", true);
                }
                JSONObject lg = cfg.optJSONObject("logging");
                if (lg != null) st.panelLog = lg.optBoolean("panel_log_enabled", true);
                cb.ok(st);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    /** 只把设置页那几个开关写回原始配置，其余字段原样保留。 */
    void saveSettings(Settings st, final Cb<String> cb) {
        if (rawConfig == null) { cb.fail("配置尚未加载"); return; }
        try {
            JSONObject sch = rawConfig.optJSONObject("schedule");
            if (sch == null) { sch = new JSONObject(); rawConfig.put("schedule", sch); }
            sch.put("checkin_enabled", st.checkin);
            sch.put("travel_enabled", st.travel);
            sch.put("activity_enabled", st.activity);
            sch.put("web_activity_enabled", st.webActivity);
            sch.put("keepalive_enabled", st.keepalive);
            // issue #194：0 不是"关闭"——config 校验会把 <=0 回落成 5（见 config.go:1501）。
            // 真正的关闭开关是 balance_refresh_enabled；分钟数在关闭时保持原值不动，
            // 用户下次打开开关还是原来的节奏。
            if (st.balanceMinutes > 0) sch.put("balance_refresh_minutes", st.balanceMinutes);
            sch.put("balance_refresh_enabled", st.balanceEnabled);
            JSONObject lg = rawConfig.optJSONObject("logging");
            if (lg == null) { lg = new JSONObject(); rawConfig.put("logging", lg); }
            lg.put("panel_log_enabled", st.panelLog);
            saveConfig(rawConfig, cb);
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    void loadConfig(final ConfigCb cb) {
        PanelApi.get(ctx, "/panel/api/config", new PanelApi.Cb() {
            public void ok(JSONObject o) {
                JSONObject cfg = o.optJSONObject("config");
                if (cfg == null) { cb.fail("配置接口不可用"); return; }
                cb.ok(cfg, o.optString("path"));
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void saveConfig(JSONObject cfg, final Cb<String> cb) {
        PanelApi.post(ctx, "/panel/api/config", cfg, new PanelApi.Cb() {
            public void ok(JSONObject o) {
                JSONArray need = o.optJSONArray("restart_required");
                String extra = need == null || need.length() == 0 ? ""
                        : "（需重启：" + need.toString() + "）";
                cb.ok(extra);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    // ── 导入 / 导出 / 登录 ─────────────────────────────────────────────────
    void importFile(String name, byte[] data, final Cb<ImportResult> cb) {
        PanelApi.upload(ctx, "/panel/api/import/cockpit", name, data, new PanelApi.Cb() {
            public void ok(JSONObject o) {
                ImportResult r = new ImportResult();
                r.imported = o.optInt("imported"); r.skipped = o.optInt("skipped");
                r.total = o.optInt("total");
                JSONArray errs = o.optJSONArray("errors");
                for (int i = 0; errs != null && i < errs.length(); i++) r.errors.add(errs.optString(i));
                cb.ok(r);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void exportAccounts(final FileCb cb) {
        PanelApi.download(ctx, "/panel/api/export/accounts", new PanelApi.FileCb() {
            public void ok(byte[] data, String filename) { cb.ok(data, filename); }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    void addApiKey(String uid, String token, String nickname, final Cb<String> cb) {
        try {
            JSONObject body = new JSONObject();
            body.put("uid", uid);
            body.put("access_token", token);
            body.put("nickname", nickname);
            PanelApi.post(ctx, "/panel/api/accounts/add_apikey", body, new PanelApi.Cb() {
                public void ok(JSONObject o) { cb.ok(o.optString("uid")); }
                public void fail(String msg) { cb.fail(msg); }
            });
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    void loginStart(String realm, final Cb<LoginStart> cb) {
        try {
            JSONObject body = new JSONObject();
            body.put("realm", realm);
            PanelApi.post(ctx, "/panel/api/login/start", body, new PanelApi.Cb() {
                public void ok(JSONObject o) {
                    LoginStart s = new LoginStart();
                    s.state = o.optString("state");
                    s.url = o.optString("url");
                    if (s.state.isEmpty() || s.url.isEmpty()) { cb.fail("缺少 state / url"); return; }
                    cb.ok(s);
                }
                public void fail(String msg) { cb.fail(msg); }
            });
        } catch (Throwable t) { cb.fail(String.valueOf(t)); }
    }

    void loginPoll(String state, final Cb<LoginPoll> cb) {
        PanelApi.get(ctx, "/panel/api/login/poll?state=" + enc(state), new PanelApi.Cb() {
            public void ok(JSONObject o) {
                LoginPoll p = new LoginPoll();
                p.done = o.optBoolean("done");
                p.uid = o.optString("uid");
                p.error = o.optString("error");
                cb.ok(p);
            }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    // ── 内部 ───────────────────────────────────────────────────────────────
    private void post(String path, JSONObject body, final Cb<String> cb) {
        PanelApi.post(ctx, path, body, new PanelApi.Cb() {
            public void ok(JSONObject o) { cb.ok(o.optString("message", "完成")); }
            public void fail(String msg) { cb.fail(msg); }
        });
    }

    private static String account(String uid) {
        return "/panel/api/accounts/" + enc(uid);
    }

    private static String enc(String s) {
        try { return java.net.URLEncoder.encode(s, "UTF-8"); } catch (Throwable t) { return s; }
    }
}
