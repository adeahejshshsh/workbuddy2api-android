package com.workbuddy.api;

import android.app.AlarmManager;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.ServiceInfo;
import android.graphics.PixelFormat;
import android.net.wifi.WifiManager;
import android.provider.Settings;
import android.view.View;
import android.view.WindowManager;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.Network;
import android.os.Build;
import android.os.IBinder;
import android.os.PowerManager;
import android.os.SystemClock;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStreamWriter;
import java.io.Writer;
import java.net.HttpURLConnection;
import java.net.Inet4Address;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.Socket;
import java.net.URL;
import java.util.Map;
import java.util.TimeZone;
import java.util.UUID;

/**
 * 前台服务：把随 APK 一起分发的 Go 网关跑起来（lib/arm64-v8a/libwb2api.so）。
 *
 * 为什么二进制叫 .so：Android 只允许 app 执行 nativeLibraryDir 里的东西
 * （自己 data 目录 execve 会被 SELinux 拒）。打包成 lib 前缀的 .so，安装器会把它
 * 解到 nativeLibraryDir；若该文件带 x 位就直接 exec，否则退回系统 linker 代跑。
 *
 * 对外状态：status + reason（**机器可读**）。界面绝不许去猜 state 那串中文 —— 踩过：
 * 串一变（"直接 exec pid=1" 不含任何关键词）UI 就误报"已停止/未知"。state 只给人看，
 * 一切判断读 statusOf()。
 *
 * 看门狗（四层）：
 *   1) 进程级：每 10s 看孩子还在不在，不在就按退避拉起来；
 *   2) 健康级：进程在但 /healthz 超过 45s 没响应（僵死）→ 杀掉重拉；
 *   3) 系统级：AlarmManager 每 5 分钟兜一下，App 被系统整个杀掉后也能自己回来；
 *      + BOOT_COMPLETED 开机自启（BootReceiver）。
 *   4) 保活级：服务在跑就一直持 partial wakelock —— 不持的话屏幕一灭 CPU 就进 suspend，
 *      看门狗线程和 Go 里的定时器全被冻住，症状正是「只有 App 在前台时才生效」。
 *      锁是**带超时**的（WAKE_TIMEOUT_MS，由看门狗每轮续期，issue #177①）：
 *      无参 acquire() 会被系统的耗电归因直接点名成「在后台阻止系统休眠」。
 */
public class GatewayService extends Service {
    public static final String ACTION_STOP = "com.workbuddy.api.action.STOP";
    public static final String ACTION_WATCH = "com.workbuddy.api.action.WATCH";
    public static final String EXTRA_RESTART = "restart";
    static final String CH_ID = "wb2api";
    static final int NOTIF_ID = 0x1001;

    static final long TICK_MS = 10_000L;        // 看门狗心跳
    static final long GRACE_MS = 45_000L;       // 启动宽限：这段时间内不响应不算僵死
    static final long STABLE_MS = 120_000L;     // 稳定这么久 → 退避计数清零
    static final long ALARM_MS = 5 * 60_000L;   // 系统级兜底间隔
    static final int ALARM_REQ = 7;
    /** wakelock 单次持有上限（issue #177①）。看门狗每 TICK_MS 续一次，
     *  3 个 tick 的余量足够跨过一轮 GC / 慢盘写；而看门狗真被冻住 ≥ 30s 时
     *  锁会自动释放 —— 那正是「设备该睡了」的唯一正确表达。 */
    static final long WAKE_TIMEOUT_MS = 3 * TICK_MS;

    static volatile Process proc;
    static volatile String state = "未启动";
    static volatile String lastLine = "";
    static volatile String mode = "";
    static volatile int restarts = 0;
    static volatile boolean external = false;   // 7863 被别的实例占着（比如 DSH 里那个）
    /** 复用态下「端口能 accept 但 /healthz 不应答」的连续轮数（issue #176④）。
     *  >0 说明这个「外部实例」很可能不是真在服务，而是上次停止后残留的孤儿网关。 */
    static volatile int extStale = 0;
    public static int externalStale() { return extStale; }

    // ── 被杀诊断：7863 老被杀，光说"又挂了"没用，得知道是谁杀的、杀了几次
    static final String PREF = "wb2api";
    static volatile int appRestarts = 0;        // App 进程被系统杀掉后又被拉起来的次数
    // overlayErr 常驻图层失败原因（bug B15）：独立字段，不占用 reason（那是界面上的
    // 「为什么不可用」，关键原因不该被次要提示覆盖）。
    static volatile String overlayErr = "";
    public static String overlayError() { return overlayErr; }
    static volatile String lastExit = "";       // 上一次网关退出的原因（跨 App 重启保留）
    static volatile boolean userStop = false;     // 用户在通知里点了"停止"：那就不再自愈
    // fgsBlocked 前台服务起不来（startForeground 被拒/超窗）→ onDestroy 不许再挂复活链。
    // 没有这个出口的话，失败路径 stopSelf() 会走 onDestroy 的 `if (!userStop)`，
    // 无条件重挂 alarm + JobScheduler：5 分钟后拉回来再失败再挂，无限循环、日志刷屏。
    static volatile boolean fgsBlocked = false;
    static volatile boolean startCounted = false; // 本进程是否已统计过"被杀重启"（bug #5）
    public static int appRestartCount() { return appRestarts; }
    public static String lastExitText() { return lastExit; }

    /** 用户是不是主动停过（持久化标记，跨进程/跨重启保留）。issue #176②：
     *  「打开 App」不再撤销它，只有显式的「启动网关」才清 —— 所以这里必须可读。 */
    public static boolean userStopped(Context c) {
        try {
            return c.getSharedPreferences(PREF, MODE_PRIVATE).getBoolean("user_stop", false);
        } catch (Throwable t) {
            return false;
        }
    }

    /** 用户显式要跑：清掉「用户停止」标记（只给「启动网关」按钮与开机自启用）。 */
    public static void clearUserStop(Context c) {
        try {
            c.getSharedPreferences(PREF, MODE_PRIVATE).edit()
                    .putBoolean("user_stop", false).apply();
        } catch (Throwable ignored) {}
    }

    // ── 保活：三个锁（CPU / Wi-Fi）+ 一个"常驻图层"，还有一个"我被冻过多久"的账
    static volatile WifiManager.WifiLock wifiLock;
    static volatile View overlay;               // 1x1 全透明的常驻窗口（见 installOverlay）
    static volatile int freezes = 0;            // 心跳断了（= 被系统冻过）的次数
    static volatile String freezeText = "";
    static volatile long lastTickAt = 0;
    /** 上次 armAlarm 的时刻（elapsedRealtime）。issue #177⑤：用来节流重臂 —— 见 watchLoop。 */
    static volatile long alarmArmedAt = 0;
    public static int freezeCount() { return freezes; }
    public static String freezeText() { return freezeText; }

    // ── 详细日志：App 侧事件落盘，和网关自己的 server.log 拼成完整证据链 ──
    /** App 事件日志（超过 512KB 翻成 app.log.1，只留两代） */
    public static File appLogFile(Context c) {
        File dir = new File(c.getFilesDir(), "logs");
        try { dir.mkdirs(); } catch (Throwable ignored) {}
        return new File(dir, "app.log");
    }

    /** 网关自己的日志：App 把它的 stdout+stderr 追加写到这里（redirectErrorStream） */
    public static File gwLogFile(Context c) {
        File dir = new File(c.getFilesDir(), "gateway/data");
        try { dir.mkdirs(); } catch (Throwable ignored) {}
        return new File(dir, "server.log");
    }

    /**
     * 记一条 App 事件。为什么必须单独记：网关日志能看出"任务做了什么、上游回了什么"，
     * 但"系统什么时候冻了我/杀了我、前台服务有没有被拒启动、alarm 精不精确"只有 App 知道。
     */
    // synchronized（报告 #23）：onStartCommand（主线程）、watchLoop、pump、waiter
    // 四处并发调用，f.length() 判断与 renameTo 之间无互斥会重复翻代并丢日志。
    static synchronized void appLog(Context c, String s) {
        try {
            File f = appLogFile(c);
            if (f.length() > 512 * 1024) {
                File old = new File(f.getParentFile(), "app.log.1");
                if (old.exists()) old.delete();
                // renameTo 的返回值必须看（issue B10）：失败（存储满/被占用）时
                // f 仍指向原文件继续追加，512KB 上限彻底失效，能把 files/ 撑满。
                if (f.renameTo(old)) {
                    f = appLogFile(c);
                } else {
                    // 兜底：原地截断重写，至少不让它无限涨。
                    try (FileOutputStream os = new FileOutputStream(f, false)) {
                        os.write(("[app] 日志翻代失败（rename 被拒），已截断重写\n").getBytes("UTF-8"));
                    } catch (Throwable ignored) {}
                }
            }
            String ts = new java.text.SimpleDateFormat("MM-dd HH:mm:ss", java.util.Locale.US)
                    .format(new java.util.Date());
            try (Writer w = new OutputStreamWriter(new FileOutputStream(f, true), "UTF-8")) {
                w.write(ts + "  " + s + "\n");
            }
        } catch (Throwable ignored) {}
    }

    /** 精确 alarm 权限在不在（Android 12+ 的「闹钟与提醒」特殊权限） */
    static boolean exactAlarmOk(Context c) {
        try {
            if (Build.VERSION.SDK_INT < 31) return true;
            AlarmManager am = (AlarmManager) c.getSystemService(Context.ALARM_SERVICE);
            return am == null || am.canScheduleExactAlarms();
        } catch (Throwable t) { return false; }
    }

    /** 退出码翻成人话：137 基本就是被系统强杀（内存不够或清后台），143 是收到停止信号 */
    static String exitMeaning(int rc) {
        if (rc == 0) return "rc=0 正常退出";
        if (rc == 137) return "rc=137 被强杀 SIGKILL（内存不足或系统清后台）";
        if (rc == 139) return "rc=139 段错误 SIGSEGV";
        if (rc == 143) return "rc=143 收到停止信号 SIGTERM";
        if (rc == 141) return "rc=141 写 stdout 撞 EPIPE（SIGPIPE）：日志读取端被关掉了 —— 网关本身可能是健康的，问题在日志管道";
        return "rc=" + rc + (rc > 128 ? "（信号 " + (rc - 128) + "）" : "");
    }

    // ── 对外状态：机器可读（UI 只读这两个，不解析下面的中文 state）
    public static final int ST_STOPPED = 0, ST_STARTING = 1, ST_RUNNING = 2, ST_EXTERNAL = 3;

    /** server.log 单代上限：pump 超过它就只读空、不落盘（**绝不关读端**，见 pump 注释）。 */
    static final long LOG_PUMP_MAX = 2L * 1024 * 1024;
    static volatile int status = ST_STOPPED;
    static volatile String reason = "服务尚未启动";
    public static int statusOf() { return status; }
    public static String reasonText() { return reason; }
    /** status/state/reason 三件套一起改，免得漏一个（上一个版本就是漏了才误报） */
    static void setState(int st, String text, String why) {
        status = st; state = text;
        if (why != null) reason = why;
    }
    static volatile long startedAt = 0;         // elapsedRealtime，用于算启动宽限
    /** onStartCommand 是否进过。用来区分「还没开始」和「启动失败」（issue #176 的回归）：
     *  进程刚起时 status 就是默认的 ST_STOPPED，UI 若把它当失败会误报 ——
     *  冷启动路径上 Console 1.2s 后就来加载面板，那时网关通常还没开始监听。 */
    static volatile boolean everStarted = false;
    public static boolean everStarted() { return everStarted; }
    static volatile PowerManager.WakeLock wake; // 保活：持着它 CPU 才不会睡

    Thread reader, waiter, watchdog;
    volatile boolean watching = false;

    public static void start(Context c) { kick(c, false); }
    public static void restart(Context c) { kick(c, true); }

    static void kick(Context c, boolean restart) {
        Intent i = new Intent(c, GatewayService.class);
        if (restart) i.putExtra(EXTRA_RESTART, true);
        try {
            if (Build.VERSION.SDK_INT >= 26) c.startForegroundService(i); else c.startService(i);
        } catch (Throwable t) {   // 后台起前台服务被系统拒：把原因留下来，别静默
            reason = "服务启动被系统拒：" + t.getClass().getSimpleName();
        }
    }
    /** 落盘「用户主动停止」的唯一实现（issue #176①）。
     *
     *  为什么必须抽出来：ACTION_STOP 分支此前只写 service_up=false，没写 user_stop ——
     *  而 user_stop 是 BootReceiver 与 ReviveJobService 判断「用户停过就别再拉起」的
     *  唯一依据。于是从通知栏点停止等于告诉系统「用户没停过」：开机自启、15 分钟的
     *  Job 都会把它拉回来，用户以为停了其实没停。
     *
     *  连带影响：service_up 同时是 appRestarts（「系统重启 N」）的计数依据，写成 false
     *  会让「进程被系统杀过」这一次不计入 —— 诊断数字永远少一次。
     *
     *  两个入口（通知栏 ACTION_STOP、静态 stop()）从此共用这一处，语义不可能再漂。 */
    static void persistUserStop(Context c) {
        try {
            c.getSharedPreferences(PREF, MODE_PRIVATE).edit()
                    .putBoolean("service_up", false)
                    .putBoolean("user_stop", true)
                    .apply();
        } catch (Throwable ignored) {}
    }

    /** 用户主动停止：必须与 ACTION_STOP 分支同语义（bug #10）。
     *  只 stopService 的话，onDestroy 里 `if (!userStop)` 会重挂 alarm + JobScheduler，
     *  服务 5 分钟内自己回来 —— 用户以为停了其实没停。 */
    public static void stop(Context c) {
        userStop = true;
        // 持久化「用户主动停止」（bug 22）：只置内存标记的话，重启手机后
        // BootReceiver 会无条件把网关拉起来 —— 与「不再自愈」的承诺相反。
        persistUserStop(c);
        cancelAlarm(c);
        ReviveJobService.cancel(c);
        // 状态复位（bug B3）：与 ACTION_STOP 分支同语义，否则界面永远「启动中」。
        setState(ST_STOPPED, "已停止", "用户点了停止，不再自愈");
        // issue #113：停止即撤通知。stopService 之后系统会在服务销毁时撤「前台那条」，
        // 但 refreshNotification 投递的普通通知不属于前台服务，这里显式兜一层。
        try {
            NotificationManager nm = (NotificationManager) c.getSystemService(Context.NOTIFICATION_SERVICE);
            if (nm != null) nm.cancel(NOTIF_ID);
        } catch (Throwable ignored) {}
        try { c.stopService(new Intent(c, GatewayService.class)); } catch (Throwable ignored) {}
    }

    /** 读整个文本文件（UTF-8）；失败返回 null。 */
    static String readTextFile(File f) {
        try (java.io.InputStream is = new java.io.FileInputStream(f)) {
            java.io.ByteArrayOutputStream bo = new java.io.ByteArrayOutputStream();
            byte[] buf = new byte[8192];
            int n;
            while ((n = is.read(buf)) > 0) bo.write(buf, 0, n);
            return new String(bo.toByteArray(), "UTF-8");
        } catch (Throwable t) {
            return null;
        }
    }

    /** 指定进程是否还活着（bug P1-1：静态 alive() 只看 proc，而 killProc 已把它置 null）。 */
    static boolean isAlive(Process p) {
        if (p == null) return false;
        try { p.exitValue(); return false; } catch (IllegalThreadStateException e) { return true; }
    }

    public static boolean alive() {
        Process p = proc;
        if (p == null) return false;
        try { p.exitValue(); return false; } catch (IllegalThreadStateException e) { return true; }
    }
    public static String stateText() { return state; }
    public static String lastLogLine() { return lastLine; }
    public static String modeText() { return mode; }
    public static int restartCount() { return restarts; }
    public static boolean externalInstance() { return external; }

    @Override public IBinder onBind(Intent i) { return null; }

    /** 探针是 static 的，需要一个 Context 去读 config.json 里的 listen（见 GwConfig）。 */
    static volatile Context appCtx;

    @Override public int onStartCommand(Intent intent, int flags, int startId) {
        appCtx = this;
        everStarted = true;   // 见字段注释：UI 靠它区分「还没开始」与「启动失败」
        if (intent != null && ACTION_STOP.equals(intent.getAction())) {   // 用户主动停：别再自愈
            userStop = true;
            // issue #176①：与 stop(Context) 共用同一处落盘。此前这里只写
            // service_up=false，user_stop 一直是 false —— 通知栏停止在系统眼里
            // 等于「用户没停过」，BootReceiver 和 15 分钟的 Job 都会拉回来。
            persistUserStop(this);
            watching = false;
            cancelAlarm(this);
            ReviveJobService.cancel(this);
            // issue #176④：用户明确要停，不需要优雅排空 —— 直接强杀。
            // 走 destroy() + 3s 延时强杀的话，那一发 destroyForcibly 在 daemon 线程里，
            // 紧跟其后的 stopSelf() 一旦让进程被系统回收，强杀永远不会发生，
            // Go 子进程活过 SIGTERM 就成了占着 7863 的孤儿（详见 killProc 注释）。
            killProc(true);
            releaseWake();
            stopForegroundCompat();
            // 状态必须复位（bug B3）：此前只关通知/关端口，静态 status 仍停在
            // ST_RUNNING，而 MainActivity.tick 把 ST_RUNNING 读成「启动中」——
            // 用户在通知栏点了停止，界面上却一直是「启动中」，还继续每 2s 探测、
            // 每 2s 尝试加载面板。
            setState(ST_STOPPED, "已停止", "用户在通知栏点了停止，不再自愈");
            appRestarts = 0;
            // issue #113：这里原来调 refreshNotification()，等于刚 stopForeground 撤掉
            // 通知、又用同一个 id 把「已停止 · 端口」挂回去，且 setOngoing 划不掉。
            // 这条通知的语义是「前台服务存活指示器」：服务停了就该消失，状态进 App 看。
            cancelNotification();
            appLog(this, "用户主动停止 → 释放保活、取消 alarm/job，不再自愈");
            stopSelf();
            return START_NOT_STICKY;
        }
        ensureChannel();
        userStop = false;
        // **先起前台**：Android 只给 startForegroundService() 5 秒，而下面的
        // SharedPreferences 读写、appLog 同步写盘、ReviveJobService.schedule 的 binder
        // 调用全在主线程、全在 startForeground 之前 —— 冷启动 + 日志翻代 + 慢盘叠加
        // 就能超窗，抛 ForegroundServiceDidNotStartInTimeException（进程当场被打死）。
        // 通知内容此刻还是上一轮的展示态，拿到真实状态后由 refreshNotification() 刷新。
        String fgsErr = startForegroundCompat();
        if (fgsErr != null) {   // 起不来就别赖着，否则等 5s 被系统判 ANR 崩掉
            fgsBlocked = true;  // 让 onDestroy 别再重挂复活链（见字段注释）
            setState(ST_STOPPED, "前台服务起不来", fgsErr);
            appLog(this, "前台服务起不来：" + fgsErr);
            stopSelf();
            return START_NOT_STICKY;
        }
        // 上一次实例没清"运行中"标记，说明是 App 进程被系统杀掉之后又被拉起来的 → 记一笔
        try {
            SharedPreferences sp = getSharedPreferences(PREF, MODE_PRIVATE);
            // 只统计「进程被系统杀掉后重建」，且每个进程只记一次（bug #5）。
            // onStartCommand 不只在进程重建时调用：MainActivity 每次 onCreate、
            // BootReceiver、JobScheduler、5 分钟一次的 ACTION_WATCH alarm 都会进来，
            // 而 service_up 一直是 true —— 此前等于统计"onStartCommand 被调用次数"，
            // 界面上的「系统重启 N」会随每次打开 App / 每次 alarm 无限增长。
            if (!startCounted) {
                startCounted = true;
                if (sp.getBoolean("service_up", false)) {
                    appRestarts = sp.getInt("app_restarts", 0) + 1;
                    sp.edit().putInt("app_restarts", appRestarts).apply();
                }
            }
            lastExit = sp.getString("last_exit", "");
            sp.edit().putBoolean("service_up", true).apply();
            if (!lastExit.isEmpty())
                reason = "上次网关退出：" + lastExit + (appRestarts > 0 ? "（服务被系统杀过 " + appRestarts + " 次）" : "");
        } catch (Throwable ignored) {}
        userStop = false;
        appLog(this, "服务启动 startId=" + startId
                + (appRestarts > 0 ? "，App 进程已被系统杀过 " + appRestarts + " 次" : "")
                + (lastExit.isEmpty() ? "" : "，上次网关退出：" + lastExit));
        ReviveJobService.schedule(this);   // 第五层：JobScheduler，系统托管，跨重启仍在
        // 前台已在 ensureChannel 之后立刻起过（5 秒窗口），这里只刷新通知内容。
        refreshNotification();
        holdWake();   // 保活：不持它，后台时看门狗线程与 Go 定时器都会被冻住
        // 局域网地址打进日志（启动一次）：用户报「局域网 connect error」时，第一件要确认的
        // 就是「你以为的地址」和「手机实际地址」是否一致 —— 手翻系统设置翻错一位就是
        // connect error，而那个错误指不到真实原因。
        String lanIp = GwConfig.lanIPv4();
        int port = GwConfig.port(this);
        appLog(this, lanIp.isEmpty()
                ? "局域网：未取到本机 IPv4（未连 Wi-Fi？）；仅本机可用 http://127.0.0.1:" + port
                : "局域网：http://" + lanIp + ":" + port + "/v1 （手机当前 IP；换网络后会变）");
        appLog(this, "保活状态：wakelock=" + wakeHeld() + "，常驻图层=" + (overlay != null)
                + "，alarm=" + (exactAlarmOk(this) ? "精确" : "非精确（未授予「闹钟与提醒」）") + "，任务列表=划掉也不停");
        // 重启：必须等旧进程真的退出再拉新的（destroy 是异步的，句柄清空 ≠ 进程已死）。
        // 否则新进程 bind: address already in use → 直接退出 → 只能等看门狗 10s 一拍
        // 兜底；有在途 SSE 时（Go 侧要排空最多 5 秒）尤其明显。
        boolean restarting = false;
        if (intent != null && intent.getBooleanExtra(EXTRA_RESTART, false)) {
            restartGateway();
            restarting = true;
        }
        if (!restarting && !alive()) {
            if (portUp()) {               // 本机已有实例在跑（比如 DSH 里那个），复用不抢
                external = true;
                mode = "复用";
                int extPort = GwConfig.port(this);
                // issue #176④：同 watchLoop 的 external 分支 —— 能 accept 不等于在服务。
                // 重开 App 时最常见的一帧就是「孤儿进程还在 Shutdown、端口还没释放」，
                // 此时报「复用现有实例」是在撒谎，用户会一直等一个不会来的面板。
                boolean healthy = httpUp();
                extStale = healthy ? 0 : extStale + 1;
                setState(ST_EXTERNAL,
                        healthy ? "端口 " + extPort + " 上有另一个实例在服务（非本应用拉起）"
                                : "端口 " + extPort + " 有进程但不应答 HTTP（疑似残留）",
                        healthy ? extPort + " 上已有一个 workbuddy2api 实例在服务，本服务不接管"
                                        + "（不抢端口、不杀进程）。它可能来自命令行/容器侧，"
                                        + "也可能是本应用早先拉起后句柄丢失的进程；"
                                        + "面板可以连它，但要用**它自己的** admin_api_key"
                                : extPort + " 能连上但 /healthz 无响应：很可能是上次停止后残留的"
                                        + "网关进程（本服务不抢端口、不杀进程）；"
                                        + "杀掉本 App 的后台进程可释放它");
                refreshNotification();
            } else {
                extStale = 0;
                external = false;
                startGateway();
            }
        }
        armAlarm(this);
        startWatchdog();
        return START_STICKY;
    }

    @Override public void onDestroy() {
        super.onDestroy();
        watching = false;      // 系统杀我时 alarm 还挂着 → 5 分钟内自己回来
        // 用户主动停的那条路径必须强杀（issue #176④）：服务已经要没了，
        // 3 秒后那发 destroyForcibly 的 daemon 线程会跟着进程一起消失。
        killProc(userStop);
        releaseWake();
        // 必须复位展示态（报告 #9）：静态 status 停在 ST_RUNNING 时，MainActivity.tick()
        // 会一直显示「启动中」，直到 5 分钟后的 alarm 把服务拉回来 —— 用户以为卡死了。
        setState(ST_STOPPED, "已停止",
                userStop ? "用户点了停止，不再自愈" : "服务被系统销毁，等待 alarm/Job 拉起");
        // fgsBlocked：前台服务起不来的设备不再重挂复活链 —— 否则 5 分钟一次
        // 「拉起来 → 起不来 → stopSelf → onDestroy 再挂」的静默无限循环。
        // issue #113：用户主动停止的那条路径上，服务本来就该「什么都不留」。
        if (userStop) cancelNotification();
        if (!userStop && !fgsBlocked) {       // 不是用户点的停止 → alarm + job 两条路把服务拉回来
            appLog(this, "服务被销毁（非用户操作）→ 已重挂 alarm + JobScheduler 兜底");
            armAlarm(this);
            ReviveJobService.schedule(this);
        }
    }

    /** 任务列表被划掉：stopWithTask="false" 时服务还活着，但兜底要重挂一遍 */
    @Override public void onTaskRemoved(Intent root) {
        // issue #176⑤：用户点过停止就不能再重挂复活链 —— 否则「停止后划掉任务列表」
        // 等于把刚停掉的网关重新挂回 alarm + JobScheduler，5 分钟内自己回来，
        // 与「不再自愈」的承诺相反（这条路径此前完全没有 userStop 判断）。
        if (userStop) {
            appLog(this, "任务列表被划掉：用户已停止服务，不重挂兜底");
            super.onTaskRemoved(root);
            return;
        }
        setState(status, "任务被划掉，服务继续",
                 "App 任务被划掉（stopWithTask=false 服务继续跑），已重挂 alarm/job 兜底");
        appLog(this, "任务列表被划掉：服务继续跑（stopWithTask=false），已重挂兜底");
        armAlarm(this);
        ReviveJobService.schedule(this);
        super.onTaskRemoved(root);
    }

    // ---------- 看门狗 ----------
    void startWatchdog() {
        if (watching) return;
        watching = true;
        watchdog = new Thread(this::watchLoop);
        watchdog.setDaemon(true);
        watchdog.start();
    }

    void watchLoop() {
        while (watching) {
            sleep(TICK_MS);
            if (!watching) return;
            try {
                long now = SystemClock.elapsedRealtime();
                // 心跳断了 30s 以上 = 这期间整个进程（连看门狗线程一起）被系统冻住了。
                // 症状正是"过一会儿连不上，把 App 拉回前台立刻就好" —— 记下来，别让人猜。
                if (lastTickAt > 0 && now - lastTickAt > 3 * TICK_MS) {
                    freezes++;
                    long gap = (now - lastTickAt) / 1000;
                    freezeText = "系统冻了我 " + gap + " 秒（"
                            + new java.text.SimpleDateFormat("HH:mm", java.util.Locale.US)
                                    .format(new java.util.Date()) + " 恢复）";
                    setState(status, freezeText, freezeText + " —— 拉回前台/放进白名单后已恢复");
                    appLog(this, freezeText);
                }
                lastTickAt = now;
                // issue #177⑤：原来**每轮**都重臂到「现在 + 5 分钟」（TICK_MS = 10s），
                // 于是这个 5 分钟兜底 alarm 永远不会到期 —— 每分钟 6 次 binder 调用，
                // 换一个不存在的保险。改成过半程才续：重臂间隔 2.5min < ALARM_MS，
                // alarm 仍能在看门狗死掉后的 5 分钟内 fire；binder 降到 0.4 次/分。
                //
                // 位置仍留在循环体开头（BUG-3）：下面几条分支都会 continue 提前跳过，
                // 放末尾的话「外部实例复用」态与反复自愈态下第 3 层会整体失效。
                if (SystemClock.elapsedRealtime() - alarmArmedAt > ALARM_MS / 2) armAlarm(this);
                // W6-H-01：wakelock 现在是**带超时**的（WAKE_TIMEOUT_MS = 30s），必须每轮续期，
                // 否则 30 秒后锁自动释放、看门狗线程与 Go 定时器一起被冻 —— 正好退回
                // 「过一会儿连不上、拉回前台就好」那个原始故障。
                //
                // 这是 #185（issue #177①）留下的真实回归：注释写了「看门狗每 10s 一轮自动
                // 续期」，实现却只在 onStartCommand 调过一次 holdWake()。而当时的门禁
                // check_wake_semantics.py 只断言了 holdWake 函数体的写法（acquire 带超时），
                // 没断言「有人在循环里调它」—— 于是红线是绿的，功能是坏的。
                // 现在续期放在心跳路径上：能走到这一行，说明这一轮看门狗确实活着。
                holdWake();
                if (!alive()) {
                    if (portUp()) {        // 端口有主但没有我的孩子 → 外部实例，不插手
                        external = true;
                        mode = "复用";
                        // issue #176④：「端口能 accept」不等于「有人在服务」。孤儿进程
                        // （见 killProc 注释）占着 7863 但已进入 Shutdown 时，这里直接
                        // continue 会让看门狗**永远跳过下面的 httpUp() 检查**，把一个
                        // 死端口一直当成健康的外部实例 —— 用户看到的是永久「网关启动中」。
                        // 所以复用态也要探一次 HTTP，连续不应答就把成因写进状态里。
                        int port = GwConfig.port(this);
                        if (httpUp()) {
                            extStale = 0;
                            setState(ST_EXTERNAL, "外部实例在跑（复用）",
                                     "本服务没持有子进程，" + port + " 由外部实例服务");
                        } else {
                            extStale++;
                            setState(ST_EXTERNAL,
                                     "端口 " + port + " 有进程但不应答 HTTP（第 " + extStale + " 轮）",
                                     port + " 能连上但 /healthz 无响应：很可能是上次停止后残留的"
                                             + "网关进程（本服务不抢端口、不杀进程）；"
                                             + "杀掉本 App 的后台进程可释放它");
                            // 只在跨过阈值那一刻记一笔，别每 10s 刷一行日志。
                            if (extStale == 3) appLog(this, "端口 " + port
                                    + " 连续 3 轮能连上但不应答 HTTP：疑似残留网关进程占用");
                        }
                        continue;
                    }
                    extStale = 0;
                    external = false;
                    selfHeal("网关进程已退出");
                    // 自愈里 sleep(backoffMs) 可能长达 60s，而 lastTickAt 在进入本轮时
                    // 就已更新 —— 不复位的话下一轮 now-lastTickAt 会超过 3*TICK_MS，
                    // 被误判成「系统冻了我 N 秒」（bug-6），把排查方向带偏。
                    lastTickAt = SystemClock.elapsedRealtime();
                    continue;
                }
                if (!httpUp() && now - startedAt > GRACE_MS) {
                    selfHeal("健康检查 45s 无响应（僵死）");
                    lastTickAt = SystemClock.elapsedRealtime(); // 同上（bug-6）
                    continue;
                }
                if (restarts > 0 && now - startedAt > STABLE_MS) {   // 自愈后稳住 → 退避清零
                    restarts = 0;
                    setState(ST_RUNNING, mode + " 运行正常（自愈后已稳定）", null);
                    refreshNotification();
                }
            } catch (Throwable ignored) {
                // 看门狗自己绝不能死：吞掉一切异常继续下一轮
            }
        }
    }

    /** 重启用的后台线程：等待旧进程退出不能放在主线程（阻塞 3~4 秒会挤进 ANR 窗口）。 */
    static final java.util.concurrent.ExecutorService boot =
            java.util.concurrent.Executors.newSingleThreadExecutor();

    /**
     * 重启网关：先拿到旧句柄、杀掉，再在后台等它真的退出（有界），最后拉起新的。
     * 与 startGateway 同锁，避免和看门狗线程交叉执行。
     */
    void restartGateway() {
        final Process old;
        synchronized (this) {
            old = proc;                 // 先捕获：killProc 会把静态 proc 置 null
        }
        killProc();
        boot.execute(new Runnable() {
            public void run() {
                // 等旧进程真正退出，窗口要 ≥ 网关的优雅停机预算（bug P1-1）。
                // Go 侧 srv.Shutdown 用的是 5s：有在途 SSE 时必然跑满，窗口结束仍活着
                // 就强杀再走（bug #4），否则新进程必然撞端口。poll 而非固定 waitFor：
                // 旧进程提前退出就不用干等。（实现与自愈路径共用，见 awaitExit）
                awaitExit(old, 8000);
                // 等待窗口里用户点了「停止」（userStop=true 且已 stopSelf）：
                // 这时再拉起就是一个没人看门狗、没 wakelock、没 alarm 的孤儿进程，
                // 占着 7863 直到系统杀 App —— 用户还会以为"停了"。
                if (userStop) {
                    appLog(GatewayService.this, "重启任务被取消：等待期间用户已停止服务");
                    return;
                }
                startGateway();
            }
        });
    }

    /** 等旧进程真正退出，最多 maxMs；仍活着就强杀再等一小会儿（bug 2 的共用实现）。 */
    void awaitExit(Process old, long maxMs) {
        if (old == null) return;
        // 单调时钟（报告 #8）：用 currentTimeMillis 时系统时间被回拨会把窗口无限拉长、
        // 前跳会让窗口提前结束（旧进程还占着 7863 就往下走）。同文件其它定时逻辑
        // 都按 elapsedRealtime 计算。
        long deadline = android.os.SystemClock.elapsedRealtime() + maxMs;
        while (android.os.SystemClock.elapsedRealtime() < deadline && isAlive(old)) {
            try { Thread.sleep(150); }
            catch (InterruptedException e) { Thread.currentThread().interrupt(); break; }
        }
        if (isAlive(old)) {
            try {
                if (Build.VERSION.SDK_INT >= 26) old.destroyForcibly();
                else old.destroy();
            } catch (Throwable ignored) {}
            try { Thread.sleep(300); } catch (InterruptedException ignored) {}
        }
    }

    void selfHeal(String why) {
        int n = ++restarts;
        setState(ST_STARTING, "看门狗自愈 #" + n + "：" + why, "看门狗正在重拉网关：" + why);
        appLog(this, "看门狗自愈 #" + n + "：" + why + "（退避 " + (backoffMs(n) / 1000) + "s）");
        // 先捕获旧句柄再杀（bug 2）：killProc 会把静态 proc 置 null，之后就拿不到它了。
        final Process old;
        synchronized (this) {
            old = proc;
        }
        killProc();
        refreshNotification();
        sleep(backoffMs(n));            // 退避，别打连环炮
        // 退避窗口（首次 2s）短于网关优雅停机预算（Go 侧 srv.Shutdown 5s，有在途 SSE
        // 时必然跑满）→ 旧进程还占着 7863，新进程启动即 bind: address already in use
        // 退出，看门狗再算一次自愈，真正恢复被推迟一到两个周期（bug 2）。
        // restartGateway 早就为此写了「轮询等旧进程退出至多 8s」，这里复用它。
        awaitExit(old, 8000);
        if (!watching) return;
        // 退避窗口里主线程可能已经手动重启过（onStartCommand 的 killProc + startGateway）：
        // 这时再拉起就是第二个进程 —— P1 变孤儿占着 7863，P2 bind 失败退出，看门狗下一拍
        // 把「端口有人但 proc 已死」判成外部实例，界面永久停在「运行中（外部）」，点停止
        // 也杀不掉孤儿。二次检查（startGateway 内另有锁 + 同样的检查，双保险）。
        if (alive()) return;
        startGateway();
    }

    /** 自愈退避：2s,4s,8s,16s,32s,60s 封顶（public 只为 apk-src/test 的自检能调） */
    public static long backoffMs(int n) {
        long d = 2000L << Math.min(5, Math.max(0, n - 1));
        return Math.min(d, 60_000L);
    }

    static void sleep(long ms) {
        try { Thread.sleep(ms); } catch (InterruptedException e) { Thread.currentThread().interrupt(); }
    }

    // ---------- 启动网关 ----------
    /**
     * 拉起网关进程。
     *
     * synchronized + 入口 alive() 二次检查是必需的：调用方有两个线程 —— 主线程
     * （onStartCommand）与看门狗线程（selfHeal）。此前没有任何互斥，看门狗在
     * selfHeal 的 sleep 退避里时用户点「重启网关」，主线程先拉起 P1，看门狗醒来
     * 再拉起 P2 并覆盖静态 proc → P1 成孤儿占着 7863，P2 bind 失败退出，之后
     * killProc() 只作用在已死的 P2 上，孤儿再也杀不掉。
     */
    synchronized void startGateway() {
        if (userStop) return;           // 用户已点停止：任何路径都不许再拉起（B2）
        if (alive()) return;            // 已有存活进程：不重复拉起（锁内二次检查）
        try {
            File gwDir = new File(getFilesDir(), "gateway");
            new File(gwDir, "auths").mkdirs();
            new File(gwDir, "data").mkdirs();
            ensureConfig(gwDir);
            // 自举必须发生在**进程起来之前**，而且这条路径（看门狗自愈重拉、开机自启、
            // 用户在通知栏点「重启」）不经过 MainActivity —— 此前只有 MainActivity /
            // BootReceiver / Console / WebPanelActivity 调过 ensure。
            // 少了这两行，网关可能先于 instance_id 存在而启动，由 Go 侧自己生成一份；
            // 壳之后读到的那份与网关内存里缓存的（进程内缓存，不重读文件）不是同一个，
            // 表现就是面板恒报「实例校验不过」、密钥怎么注都不生效。
            // 两者都幂等：已有合法内容时原样返回，不会覆盖。
            AdminKey.ensure(this);
            InstanceId.ensure(this);
            File resolv = writeResolvConf(gwDir);

            String bin = getApplicationInfo().nativeLibraryDir + "/libwb2api.so";
            boolean canExec = new File(bin).canExecute();
            ProcessBuilder pb;
            if (canExec) {
                mode = "直接 exec";
                pb = new ProcessBuilder(bin);
            } else {
                mode = "linker 代跑";
                // bionic 手动模式: argv[1] 必须是程序的绝对路径
                pb = new ProcessBuilder("/system/bin/linker64", bin, bin);
            }
            pb.directory(gwDir);
            pb.redirectErrorStream(true);
            Map<String, String> env = pb.environment();
            env.put("WB2API_RESOLV_CONF", resolv.getAbsolutePath());  // Go 纯 resolver 读它
            env.put("HOME", gwDir.getAbsolutePath());
            env.put("TMPDIR", getCacheDir().getAbsolutePath());
            // 时区必须由我们传：Android 上没有 /etc/localtime，Go 的 time.Local 会退化成
            // UTC，server.log 每行与面板运行日志都比当地时间慢 8 小时（用户报的就是这个）。
            // 网关侧读 TZ → time.LoadLocation → time.Local（见 internal/localtime）。
            env.put("TZ", TimeZone.getDefault().getID());

            Process p = pb.start();
            proc = p;
            startedAt = SystemClock.elapsedRealtime();
            String pid = "?";
            try { pid = String.valueOf(p.pid()); } catch (Throwable ignored) {}
            setState(ST_RUNNING,
                     mode + " pid=" + pid + " 运行中" + (restarts > 0 ? "（自愈 " + restarts + " 次）" : ""),
                     null);
            appLog(this, "拉起网关：" + mode + " pid=" + pid + "，工作目录 " + gwDir.getAbsolutePath());
            File lf = new File(gwDir, "data/server.log");
            if (lf.length() > LOG_PUMP_MAX) {           // 与 pump 上限同口径：超了先翻代，重启从小文件起算
                File old = new File(gwDir, "data/server.log.1");
                if (old.exists()) old.delete();
                // 翻代失败必须原地截断（bug #5）：renameTo 的返回值此前没看，
                // 而 pump 起始处 `writeOn = logFile.length() <= LOG_PUMP_MAX` ——
                // 翻代失败时原文件仍 > 上限，于是本次运行的网关日志**只读不写**，
                // 用户看到的证据链只剩通知栏和最后一行。与 appLog 的兜底同口径。
                if (!lf.renameTo(old)) {
                    try (java.io.FileOutputStream os = new java.io.FileOutputStream(lf, false)) {
                        os.write(new byte[0]);          // 截断到 0，保证 pump 的 writeOn 为 true
                    } catch (Throwable t) {
                        appLog(this, "日志翻代失败且截断失败：" + t);
                    }
                }
            }
            final File logFile = lf;
            reader = new Thread(() -> pump(p.getInputStream(), logFile));
            reader.setDaemon(true);
            reader.start();
            final Process me = p;
            waiter = new Thread(() -> {
                try {
                    int rc = me.waitFor();
                    String why = exitMeaning(rc);
                    // issue #189：用户主动停止这条路径上必须**先**退出。
                    // killProc(true) 是「先把 proc 置空、再 destroyForcibly」的，所以子进程
                    // 死亡时 `proc == null` —— 下面那道 `proc != null && proc != me` 的
                    // 「已被新实例接管」守卫判不出来，代码一路落到 refreshNotification()，
                    // 在 ACTION_STOP 的 cancelNotification() 之后把「已停止 · 端口」重新贴回去
                    // （同一 NOTIF_ID，且 setOngoing(true) 划不掉，看着像停不掉）。
                    // 停止就是停止：不写状态、不落 lastExit、不重贴通知。
                    if (userStop) {
                        appLog(this, "网关进程退出（" + why + "）：用户已停止服务，不再更新状态与通知");
                        return;
                    }
                    // 先判「我还是不是当前进程」（bug #4）：看门狗自愈先 SIGTERM 旧进程
                    // 再退避 2s 拉新的，而 Go 侧优雅停机最长 5s —— 旧进程的 waitFor
                    // 可能在新进程 setState(RUNNING) **之后**才返回，把状态和 lastExit
                    // 一起覆盖成「已停止 / rc=143」，而 7863 其实正在服务。
                    // proc == null 是 killProc() 置空的（用户停止/重启），**不是**被新实例
                    // 接管 —— 混在一起会把「旧进程正常退出」记成「已被新实例接管」（报告 #10）。
                    if (proc != null && proc != me) {
                        appLog(this, "旧网关进程退出（已被新实例接管）：" + why);
                        return;
                    }
                    lastExit = why;
                    appLog(this, "网关进程退出：" + why);
                    try { getSharedPreferences(PREF, MODE_PRIVATE).edit().putString("last_exit", lastExit).apply(); } catch (Throwable ignored) {}
                    setState(ST_STOPPED, "已退出 " + why,
                             "网关进程退出：" + why + "，看门狗按退避重拉");
                } catch (Exception e) {
                    // issue #189：停止路径上 waitFor 抛异常（进程被杀时的竞态）同样不该
                    // 覆盖「已停止 · 用户点了停止」这个状态。
                    if (userStop) return;
                    if (proc != null && proc != me) return; // 同上：真被接管了就别写全局状态
                    setState(ST_STOPPED, "等待异常 " + e, "等待网关进程出错：" + e);
                }
                if (proc == me) proc = null;      // 只清自己那个句柄，别把看门狗刚拉起的顶掉
                refreshNotification();
            });
            waiter.setDaemon(true);
            waiter.start();
            refreshNotification();
        } catch (Throwable t) {
            setState(ST_STOPPED, "启动失败: " + t, "拉起网关失败：" + t);
            refreshNotification();
        }
    }

    /**
     * 把网关的 stdout/stderr 灌进 server.log。
     *
     * ⚠ 铁律（rc=141 老 bug 的根因）：**任何时候都不能关掉这个管道的读端**。
     * 旧实现写满 2MB 就 `break` 跳出 try-with-resources → BufferedReader 被关闭 →
     * 读端消失 → 网关下一次打日志写入 EPIPE，而 Go 运行时对 fd 1/2 的 EPIPE 会
     * **直接以 SIGPIPE 退出（exit 141）**。更毒的是：重启时 bytes 从 logFile.length()
     * 起算，文件早已 >2MB → 第一行就 break → **每次拉起几秒内必死**；而日志轮转要到
     * 4MB 才做，2~4MB 那段就是"看门狗怎么拉都是 rc141"。
     *
     * 现在的做法：超限（或写文件出错）之后只**继续把管道读空**、不再落盘；循环只在
     * EOF（子进程退出/主动关闭 stdout）时结束 —— 那才是唯一安全的关闭时机。
     */
    void pump(InputStream in, File logFile) {
        BufferedReader r = null;
        Writer w = null;
        try {
            r = new BufferedReader(new InputStreamReader(in, "UTF-8"));
            long bytes = logFile.length();
            boolean writeOn = bytes <= LOG_PUMP_MAX;
            if (writeOn) {
                try { w = new OutputStreamWriter(new FileOutputStream(logFile, true), "UTF-8"); }
                catch (Throwable t) { writeOn = false; w = null; }
            }
            String line;
            while ((line = r.readLine()) != null) {
                lastLine = line;
                if (!writeOn) continue;              // 只读空，保持管道通畅
                try {
                    w.write(line); w.write('\n'); w.flush();
                    // 按**实际写出的字节数**累计（issue B7）：String.length() 是
                    // UTF-16 字符数，中文日志每字符写 3 字节 UTF-8 —— 用字符数当字节数，
                    // LOG_PUMP_MAX=2MB 实际能落 6MB，而翻代判断用的是 logFile.length()
                    // （真实字节），两处口径不一致，2MB/4MB 边界行为会跳变。
                    bytes += line.getBytes(java.nio.charset.StandardCharsets.UTF_8).length + 1;
                    if (bytes > LOG_PUMP_MAX) {      // 超限：停写，但**不关读端**
                        writeOn = false;
                        try { w.close(); } catch (Throwable ignored) {}
                        w = null;
                    }
                } catch (Throwable t) {
                    writeOn = false;
                    try { if (w != null) w.close(); } catch (Throwable ignored) {}
                    w = null;
                }
            }
        } catch (Throwable ignored) {
            // 读取线程自身异常：也要把管道读空，别让子进程撞 EPIPE。
            try { byte[] buf = new byte[8192]; while (in.read(buf) > 0) { /* drain */ } } catch (Throwable ignored2) {}
        } finally {
            try { if (w != null) w.close(); } catch (Throwable ignored) {}
            try { if (r != null) r.close(); } catch (Throwable ignored) {}
        }
    }

    void ensureConfig(File gwDir) {
        File cfg = new File(gwDir, "config.json");
        // W6-H-03(b)：admin_api_key 的首启自举也必须覆盖「配置已存在、但只走 headless 自愈
        // 重拉」这条路径 —— 那种情况下没有 Activity 参与，MainActivity/BootReceiver 的
        // ensure() 都不会跑，面板就只能退回用客户端 api_key 鉴权。
        // 幂等且已存在时只补空值，放在这里等于给所有拉起路径兜底。
        try { AdminKey.ensure(this); } catch (Throwable ignored) {}
        String key = "wb2api-" + UUID.randomUUID().toString().replace("-", "").substring(0, 20);
        // 文件已存在也要检查 api_key（bug-03）：首次生成被打断、或用户手改留下
        // "CHANGE_ME"/"test_key"/空串时，网关的 checkListenKey 会直接 log.Fatalf 退出
        // （rc=1），看门狗每 10s 一拍按退避无限重拉也永远起不来，界面只有「启动中」。
        // 这里**只**在 api_key 仍是占位/空时原地替换，绝不碰用户其它配置。
        if (cfg.exists() && cfg.length() > 0) {
            String cur = readTextFile(cfg);
            if (cur == null || cur.isEmpty()) return;
            java.util.regex.Matcher m = java.util.regex.Pattern
                    .compile("\"api_key\"\\s*:\\s*\"([^\"]*)\"")
                    .matcher(cur);
            if (!m.find()) {
                // 配置里**没有** api_key 键时也要补（bug-7）：listen 若是非回环地址，
                // 网关的 checkListenKey 会判「非回环 + 空密钥」直接 log.Fatalf 退出，
                // 看门狗按退避无限重拉、界面永远「启动中」。
                // 在最后一个 } 前插入该键，其余内容一个字不动。
                int brace = cur.lastIndexOf('}');
                if (brace <= 0) return;            // 不是对象：别乱改
                // 分隔符按前缀末字符决定（bug #4）：此前无条件拼一个前导逗号，
                // 对空对象 `{}` 会写出 `, "api_key": "..."` —— **以逗号开头的非法 JSON**，
                // 网关 Load() 报 parse config 后 log.Fatalf 退出（rc=1），看门狗按退避
                // 无限重拉，界面永久停在「启动中」，用户完全看不出是配置被写坏了。
                String head = cur.substring(0, brace).replaceAll("\\s+$", "");
                String sep = (head.isEmpty() || head.endsWith("{")) ? "" : ",";
                String injected = head + sep + " \"api_key\": \"" + key + "\"\n" + cur.substring(brace);
                try {
                    writeFileAtomic(cfg, injected.getBytes("UTF-8"));
                } catch (Throwable t) {
                    appLog(this, "config.json 缺 api_key 且补写失败：" + t);
                    return;
                }
                appLog(this, "config.json 缺 api_key，已补写随机 key（否则网关拒绝启动）");
                return;
            }
            String curKey = m.group(1).trim();
            boolean bad = curKey.isEmpty()
                    || "CHANGE_ME".equalsIgnoreCase(curKey)
                    || "test_key".equalsIgnoreCase(curKey)
                    || "sk-xxx".equalsIgnoreCase(curKey);
            if (!bad) return;                      // 正常 key：一个字都不改
            String fixed = m.replaceFirst("\"api_key\": \"" + key + "\"");
            try {
                writeFileAtomic(cfg, fixed.getBytes("UTF-8"));
            } catch (Throwable t) {
                appLog(this, "config.json 的占位 api_key 替换失败：" + t);
                return;
            }
            appLog(this, "config.json 里是占位/空 api_key，已替换为随机 key（否则网关拒绝启动）");
            return;
        }
        try (InputStream is = getAssets().open("config.json")) {
            // 必须读到 EOF：单次 read() 只保证「至少读到 1 字节」，assets 一旦涨过缓冲
            // 上限就被截成半截 JSON，网关读配置失败起不来；按字节切 UTF-8 还会切出乱码。
            java.io.ByteArrayOutputStream bo = new java.io.ByteArrayOutputStream();
            byte[] buf = new byte[8192];
            int n;
            while ((n = is.read(buf)) > 0) bo.write(buf, 0, n);
            String tpl = (bo.size() > 0) ? new String(bo.toByteArray(), "UTF-8") : "{}";
            // 模板里的 api_key 是占位符 CHANGE_ME（旧版是 test_key，两个都换）。
            // 换成随机 key 后网关才肯在非回环监听下启动（config.normalize 的守卫）。
            tpl = tpl.replace("\"api_key\": \"CHANGE_ME\"", "\"api_key\": \"" + key + "\"");
            tpl = tpl.replace("\"api_key\": \"test_key\"", "\"api_key\": \"" + key + "\"");
            if (!tpl.contains(key)) tpl = tpl.replace("CHANGE_ME", key).replace("test_key", key);
            writeFileAtomic(cfg, tpl.getBytes("UTF-8"));
        } catch (Throwable t) {
            try {
                writeFileAtomic(cfg, ("{\"listen\":\":7863\",\"api_key\":\"" + key + "\",\"auth_dir\":\"./auths\",\"state_file\":\"./data/state.json\"}").getBytes("UTF-8"));
            } catch (Throwable ignored) {}
        }
    }

    /**
     * 原子写文件：先写同目录的 .tmp，再 rename 覆盖目标。
     *
     * 为什么必须：这段代码恰好在「服务被反复杀」的路径上（看门狗每 10s 一拍、用户点停止、
     * 低内存）。直接 new FileOutputStream(cfg) 覆盖时写到一半被杀 → 留下半截 JSON →
     * 下一轮正则找不到 api_key、`cur.lastIndexOf('}') <= 0` 直接 return → 坏文件原样保留 →
     * 网关 Load() 失败 log.Fatalf → 起不来 → 看门狗无限重拉。
     * 同分区 rename 是原子的：要么旧内容、要么新内容，不会出现半截。
     */
    void writeFileAtomic(File target, byte[] data) throws java.io.IOException {
        File tmp = new File(target.getParentFile(), target.getName() + ".tmp");
        java.io.FileOutputStream os = new java.io.FileOutputStream(tmp);
        try {
            os.write(data);
            os.flush();
            os.getFD().sync();   // 落盘后再 rename，掉电也不会留下空文件
        } finally {
            try { os.close(); } catch (Throwable ignored) {}
        }
        if (!tmp.renameTo(target)) {
            // 个别文件系统 rename 会失败（目标已存在且不允许覆盖）：退回一次直接写，
            // 但至少保证不是「半个文件 + 不报错」。
            tmp.delete();
            throw new java.io.IOException("rename " + tmp + " -> " + target + " failed");
        }
    }

    /** 写 resolv.conf：优先用系统当前 DNS，取不到则回落公共 DNS（Go 不做系统解析，只能读文件） */
    File writeResolvConf(File gwDir) {
        StringBuilder sb = new StringBuilder();
        try {
            ConnectivityManager cm = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
            for (Network n : cm.getAllNetworks()) {
                LinkProperties lp = cm.getLinkProperties(n);
                if (lp == null) continue;
                for (InetAddress a : lp.getDnsServers()) {
                    if (a instanceof Inet4Address) sb.append("nameserver ").append(a.getHostAddress()).append('\n');
                }
            }
        } catch (Throwable ignored) {}
        if (sb.length() == 0) sb.append("nameserver 8.8.8.8\nnameserver 223.5.5.5\n");
        File f = new File(gwDir, "resolv.conf");
        try (FileOutputStream os = new FileOutputStream(f)) { os.write(sb.toString().getBytes("UTF-8")); }
        catch (Throwable ignored) {}
        return f;
    }

    /** 杀掉当前网关句柄（默认路径：先 SIGTERM 优雅停，3s 后强杀兜底）。
     *  与 startGateway 同锁：proc 的读改写必须串行，否则两个线程
     *  交叉执行会出现「拉起后立刻被另一个线程的 killProc 清空句柄」（孤儿进程）。 */
    synchronized void killProc() { killProc(false); }

    /** hard=true：用户明确要停（或服务正在销毁），不等优雅排空，立即强杀。
     *
     *  issue #176④ —— 孤儿进程的真正来源就在这里。默认路径的强杀是
     *  `forceKillLater(p, 3000)`：一个 daemon 线程 sleep 3s 再 destroyForcibly。
     *  ACTION_STOP 分支紧接着就 stopSelf()，服务销毁后 App 没有活跃组件，
     *  系统随时可以回收进程 —— 那条 daemon 线程跟着一起消失，强杀永远不会发生。
     *  Go 侧 SIGTERM 后的 Shutdown 预算是 5s（在途 SSE 要排空），活过 3s 窗口的
     *  子进程就成了孤儿：继续占着 7863，且 App 进程已经没了、没人再管它。
     *
     *  重开 App 时 proc 是 null（alive()=false）而 portUp()=true，onStartCommand
     *  判定「端口有主 → 复用现有实例」，watchLoop 的同名分支又直接 continue，
     *  连 httpUp() 都不做 —— 于是一个**不应答 HTTP 的残留进程**能被当成健康实例
     *  一直复用下去，只有杀掉 App 后台进程（连带杀掉子进程组、释放端口）才恢复。
     *
     *  用户点了停止就是不要了，没有「优雅」可讲：直接 destroyForcibly。 */
    synchronized void killProc(boolean hard) {
        Process p = proc;
        proc = null;
        if (p == null) return;
        if (hard) {
            try {
                if (Build.VERSION.SDK_INT >= 26) p.destroyForcibly();
                else p.destroy();
            } catch (Throwable ignored) {}
            return;
        }
        try { p.destroy(); } catch (Throwable ignored) {}
        // 强杀兜底（bug #4）：只发 SIGTERM 的话，Go 侧一旦卡在优雅停机（在途 SSE 排空 /
        // 锁竞争）就会留下一个**占着 7863 的旧进程** —— 新进程 bind 失败立刻退出，
        // 看门狗反复自愈也救不回来，只有系统杀掉 App 才恢复。
        forceKillLater(p, 3000);
    }

    /** 延时强杀：到点仍活着就 destroyForcibly（API 26+；更低版本只能再 destroy 一次）。 */
    static void forceKillLater(final Process p, final long delayMs) {
        if (p == null) return;
        Thread t = new Thread(new Runnable() {
            public void run() {
                try { Thread.sleep(delayMs); } catch (InterruptedException e) { return; }
                if (!isAlive(p)) return;
                try {
                    if (Build.VERSION.SDK_INT >= 26) p.destroyForcibly();
                    else p.destroy();
                } catch (Throwable ignored) {}
            }
        }, "wb2api-forcekill");
        t.setDaemon(true);
        t.start();
    }

    // ---------- 保活三件套 ----------
    /**
     * 为什么必须有 partial wakelock：看门狗是用户态定时器。屏幕一灭 SoC 进 suspend，
     * 10s 的 tick 直接停摆，Go 里的签到/保活定时器同理 —— 症状就是"只有 App 在前台时才生效"。
     * 代价是耗电（CPU 不睡）。不想常驻就在通知栏点「停止」，会一并释放。
     */
    void holdWake() {
        try {
            if (wake == null) {
                PowerManager pm = (PowerManager) getSystemService(Context.POWER_SERVICE);
                wake = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "wb2api:gateway");
                wake.setReferenceCounted(false);   // 反复 acquire 不叠加，release 一次就放
            }
            // issue #177①：无参 acquire() = 永久持有。系统的耗电归因正是按「持有无超时
            // wakelock 的进程」来点名的，用户看到的「耗电异常 / 在后台阻止系统休眠」
            // 弹窗就是它。改成带超时后：看门狗每 10s 一轮走到这里自动续期，实际效果
            // 仍是常驻；而看门狗真被冻住 ≥ WAKE_TIMEOUT_MS 时锁自动释放 —— 那正是
            // 设备该睡的时刻，也是「被冻住」这个事实的正确表达（而不是继续按住 CPU）。
            //
            // W6-H-01：这里**不能**再套 `if (!wake.isHeld())`。带超时的锁在到期前
            // `isHeld()` 一直是 true，条件永远不成立 → 续期一次都不会发生，30 秒后
            // 锁照样释放。`setReferenceCounted(false)` 下重复 acquire 不会叠加引用，
            // 只会把到期时间往后推（PowerManager 文档语义），所以无条件 acquire 才是
            // 正确的续期写法。
            wake.acquire(WAKE_TIMEOUT_MS);
        } catch (Throwable ignored) {}
        holdWifi();
        installOverlay();
    }

    /**
     * Wi-Fi 锁：从电脑/别的设备经局域网连过来时，屏幕一灭 Wi-Fi 就进省电甚至休眠，
     * 表现同样是"连不上"。127.0.0.1 本机连不受影响，所以这条是给局域网场景的。
     *
     * issue #177②：原来用的是 WIFI_MODE_FULL_HIGH_PERF —— 那是给低延迟游戏/串流用的，
     * 它让射频**永不降档**，是整个 App 里最贵的一项。HTTP 网关不需要低延迟，
     * WIFI_MODE_FULL 已经能保证屏幕熄灭后 Wi-Fi 不进休眠，这就是局域网访问需要的全部。
     */
    void holdWifi() {
        try {
            if (wifiLock == null) {
                WifiManager wm = (WifiManager) getApplicationContext().getSystemService(Context.WIFI_SERVICE);
                if (wm == null) return;
                try { wifiLock = wm.createWifiLock(WifiManager.WIFI_MODE_FULL, "wb2api:wifi"); }
                catch (Throwable t) { wifiLock = wm.createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "wb2api:wifi"); }
                wifiLock.setReferenceCounted(false);
            }
            if (!wifiLock.isHeld()) wifiLock.acquire();
        } catch (Throwable ignored) {}
    }

    /**
     * 「常驻图层」：一个 1×1、全透明、不接收触摸的悬浮窗。
     *
     * 为什么它可以治"过一会儿连不上"：系统按进程的**可见性**分级调度 —— 有可见窗口的进程
     * 不会被判定为缓存态，也就不会被 app-freezer 冻住（被冻住的进程连线程都停摆，
     * 看门狗自然也救不了自己）。代价是需要在系统设置里给「显示在其他应用上层」权限；
     * 没给就静默跳过，不影响任何其它功能。
     */
    /**
     * 常驻 1x1 全透明图层。**必须 synchronized**（issue B6）：
     * 判空 → addView → 赋值不是原子操作，而 onStartCommand（主线程）与 watchLoop
     * （看门狗线程）都会经 holdWake() 走到这里 —— 最坏情况加两个悬浮窗，静态字段
     * 只记住后一个，前一个再也 removeView 不掉（WindowManager token 泄漏，且系统
     * 仍认为该进程有可见窗口，保活语义被放大）。
     */
    // 一把显式静态锁（bug #17）：installOverlay 原来是 synchronized（锁 Service 实例），
    // removeOverlay 是 static 且无同步 —— 两者不是同一把锁。releaseWake（主线程）与
    // installOverlay（看门狗线程）交错时，overlay=null 之后另一线程才 addView 并覆盖
    // 静态字段，前一个 View 永远 remove 不掉（系统仍认为进程有可见窗口）。
    static final Object OVERLAY_LOCK = new Object();

    void installOverlay() {
        synchronized (OVERLAY_LOCK) {
            installOverlayLocked();
        }
    }

    private void installOverlayLocked() {
        if (overlay != null) return;
        try {
            if (Build.VERSION.SDK_INT < 23 || !Settings.canDrawOverlays(this)) return;
            int type = Build.VERSION.SDK_INT >= 26
                    ? WindowManager.LayoutParams.TYPE_APPLICATION_OVERLAY
                    : WindowManager.LayoutParams.TYPE_PHONE;
            WindowManager.LayoutParams lp = new WindowManager.LayoutParams(
                    1, 1, type,
                    WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE
                            | WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE
                            | WindowManager.LayoutParams.FLAG_NOT_TOUCH_MODAL,
                    PixelFormat.TRANSLUCENT);
            View v = new View(this);
            v.setAlpha(0f);
            WindowManager wm = (WindowManager) getSystemService(Context.WINDOW_SERVICE);
            if (wm == null) return;
            wm.addView(v, lp);
            overlay = v;
        } catch (Throwable t) {
            // 不要覆盖 reason（bug B15）：reason 是界面第三行展示的「为什么不可用」，
            // 例如「启动被系统拒」这类关键原因会被这条次要提示盖掉，用户看到的解释
            // 与真实故障无关。改用独立字段，由 MainActivity 拼在保活状态串里。
            overlayErr = "常驻图层没加上（" + t.getClass().getSimpleName() + "）";
            appLog(this, "常驻图层失败：" + t + "（系统可能仍会冻结本进程）");
        }
    }

    static void removeOverlay() {
        synchronized (OVERLAY_LOCK) {
            removeOverlayLocked();
        }
    }

    private static void removeOverlayLocked() {
        final View v = overlay;
        overlay = null;
        if (v == null) return;
        try {
            WindowManager wm = (WindowManager) v.getContext().getSystemService(Context.WINDOW_SERVICE);
            if (wm != null) wm.removeView(v);
        } catch (Throwable ignored) {}
    }

    static void releaseWake() {
        try { if (wake != null && wake.isHeld()) wake.release(); } catch (Throwable ignored) {}
        try { if (wifiLock != null && wifiLock.isHeld()) wifiLock.release(); } catch (Throwable ignored) {}
        removeOverlay();
    }

    static boolean wakeHeld() {
        try { return wake != null && wake.isHeld(); } catch (Throwable t) { return false; }
    }

    // ---------- 系统级兜底：alarm ----------
    static void armAlarm(Context c) {
        try {
            AlarmManager am = (AlarmManager) c.getSystemService(Context.ALARM_SERVICE);
            Intent i = new Intent(c, GatewayService.class).setAction(ACTION_WATCH);
            int fl = PendingIntent.FLAG_UPDATE_CURRENT;
            if (Build.VERSION.SDK_INT >= 23) fl |= PendingIntent.FLAG_IMMUTABLE;
            PendingIntent pi = PendingIntent.getService(c, ALARM_REQ, i, fl);
            long due = SystemClock.elapsedRealtime() + ALARM_MS;
            // 能精确就精确：Doze 里 setAndAllowWhileIdle 会被从 5 分钟拖到 ~9 分钟一次
            boolean exact = Build.VERSION.SDK_INT < 31 || am.canScheduleExactAlarms();
            if (exact) am.setExactAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, due, pi);
            else am.setAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, due, pi);
            // 只有真的下发了才记时间（issue #177⑤）：抛异常时保持旧值，下一轮再试。
            alarmArmedAt = SystemClock.elapsedRealtime();
        } catch (Throwable ignored) {}
    }

    static void cancelAlarm(Context c) {
        try {
            AlarmManager am = (AlarmManager) c.getSystemService(Context.ALARM_SERVICE);
            Intent i = new Intent(c, GatewayService.class).setAction(ACTION_WATCH);
            int fl = PendingIntent.FLAG_UPDATE_CURRENT;
            if (Build.VERSION.SDK_INT >= 23) fl |= PendingIntent.FLAG_IMMUTABLE;
            am.cancel(PendingIntent.getService(c, ALARM_REQ, i, fl));
            // 取消之后就没有挂着的 alarm 了，下次 arm 必须真的下发（issue #177⑤ 的节流
            // 依赖这个时间戳，留着旧值会让「取消 → 重新 arm」这一步被误判成「还新鲜」）。
            alarmArmedAt = 0;
        } catch (Throwable ignored) {}
    }

    // ---------- 探针 ----------
    /** 端口探测（带超时，避免主线程卡顿） */
    static boolean portUp() {
        Socket s = new Socket();
        try {
            // 端口来自 config.json 的 listen（报告 #8）：写死 7863 时，面板里改了端口，
            // 探针打的是一个没人监听的端口 → 看门狗判「僵死」并反复杀健康网关。
            s.connect(new InetSocketAddress("127.0.0.1", GwConfig.port(appCtx)), 150);
            return true;
        } catch (Throwable t) {
            return false;
        } finally {
            try { s.close(); } catch (Throwable ignored) {}
        }
    }

    /** 健康探针：拿到任何 HTTP 响应都算活着（还没绑账号时 /healthz 是 503，也算活着） */
    static boolean httpUp() {
        HttpURLConnection c = null;
        try {
            int port = GwConfig.port(appCtx);
            c = (HttpURLConnection) new URL("http://127.0.0.1:" + port + "/healthz").openConnection();
            c.setConnectTimeout(2000);
            c.setReadTimeout(2000);
            return c.getResponseCode() > 0;
        } catch (Throwable t) {
            return false;
        } finally {
            if (c != null) c.disconnect();
        }
    }

    boolean isUp() { return httpUp(); }

    // ---------- 通知 ----------
    void ensureChannel() {
        if (Build.VERSION.SDK_INT < 26) return;
        NotificationManager nm = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
        if (nm.getNotificationChannel(CH_ID) != null) return;
        NotificationChannel ch = new NotificationChannel(CH_ID, "网关服务", NotificationManager.IMPORTANCE_LOW);
        ch.setShowBadge(false);
        nm.createNotificationChannel(ch);
    }

    Notification buildNotification() {
        Intent open = new Intent(this, MainActivity.class);
        int fl = PendingIntent.FLAG_UPDATE_CURRENT;
        if (Build.VERSION.SDK_INT >= 23) fl |= PendingIntent.FLAG_IMMUTABLE;
        PendingIntent pi = PendingIntent.getActivity(this, 0, open, fl);

        Intent stopI = new Intent(this, GatewayService.class);
        stopI.setAction(ACTION_STOP);
        PendingIntent stopPi = PendingIntent.getService(this, 1, stopI, fl);

        Notification.Builder b = (Build.VERSION.SDK_INT >= 26)
                ? new Notification.Builder(this, CH_ID)
                : new Notification.Builder(this);
        b.setSmallIcon(android.R.drawable.stat_notify_sync)
         .setContentTitle("WorkBuddy2API 网关")
         .setContentIntent(pi)
         .setOngoing(true)
         .addAction(android.R.drawable.ic_menu_close_clear_cancel, "停止", stopPi);
        // 不在这里发网络探针：调用方常是主线程（onStartCommand 里要 5s 内进前台），
        // 探测最长拖 2s 会把自己拖成 ANR。只看缓存状态。
        int stNow = statusOf();
        boolean up = (stNow == ST_RUNNING || stNow == ST_EXTERNAL);
        // 三态（报告 #22）：此前非运行态一律拼「启动中」，停止后也显示「启动中」。
        String head = up ? "运行中 · "
                : (stNow == ST_STOPPED ? "已停止 · " : "启动中 · ");
        // 端口跟随配置（报告 #17）：探针与面板都走 GwConfig.port()，通知里写死 7863
        // 会让「改了 listen」的用户看到错误端口，以为没生效。
        String s = head + "127.0.0.1:" + GwConfig.port(this)
                + (restarts > 0 ? " · 自愈 " + restarts + " 次" : "");
        b.setContentText(s);
        return b.build();
    }

    /**
     * 进前台。@return null = 成功；非 null = 失败原因（**别吞异常**，界面要显示它）。
     *
     * 类型用 specialUse 而不是 dataSync：dataSync 在 Android 15+ 有「6 小时/天」上限，
     * 对一个要 7×24 常驻的自托管网关是致命的（到点被系统掐，且只在 onTimeout 里说一声）。
     */
    String startForegroundCompat() {
        Notification n = buildNotification();
        try {
            if (Build.VERSION.SDK_INT >= 34) {
                try {
                    startForeground(NOTIF_ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
                    return null;
                } catch (Throwable t34) {
                    // 个别 ROM/权限组合不认显式类型 → 退回不带类型的老调用，别直接死
                }
            }
            if (Build.VERSION.SDK_INT >= 26) startForeground(NOTIF_ID, n);
            else { n.flags |= Notification.FLAG_ONGOING_EVENT; startForeground(NOTIF_ID, n); }
            return null;
        } catch (Throwable t) {
            return "startForeground 被拒：" + t.getClass().getSimpleName()
                    + (t.getMessage() == null ? "" : "（" + t.getMessage() + "）");
        }
    }

    /** 前台服务被系统判超时回收（Android 14+ 的 onTimeout / 15+ 的 FGS 时限）→ 立刻挂兜底 */
    // onTimeout 的语义是「你自己停下来，几秒内不停就 ANR / 直接打死进程」（bug #4）。
    // 此前只 setState + armAlarm、不 stopSelf，本该靠 alarm 兜底自愈的路径变成进程
    // 被系统当场杀掉。服务是 START_STICKY，停掉后 alarm / JobScheduler 照常拉回。
    @Override public void onTimeout(int startId) {
        setState(ST_STARTING, "前台服务超时被系统回收",
                 "系统按 FGS 时限回收了前台服务，已挂 5 分钟 alarm 兜回来自启");
        appLog(this, "前台服务被系统按 FGS 时限回收，已挂 alarm 兜底");
        armAlarm(this);
        try { stopSelf(startId); } catch (Throwable ignored) {}
    }

    @Override public void onTimeout(int startId, int fgsType) {
        setState(ST_STARTING, "前台服务超时被系统回收",
                 "系统按 FGS 时限回收了前台服务（type=" + fgsType + "），已挂 5 分钟 alarm 兜回来自启");
        appLog(this, "前台服务被系统按 FGS 时限回收（type=" + fgsType + "），已挂 alarm 兜底");
        armAlarm(this);
        try { stopSelf(startId); } catch (Throwable ignored) {}
    }

    void stopForegroundCompat() {
        try { stopForeground(true); } catch (Throwable ignored) {}
    }

    /**
     * 撤掉本服务的通知（issue #113）。
     *
     * 为什么必须有：`refreshNotification()` 走的是 `nm.notify(NOTIF_ID, …)`，那是本进程
     * 投递的**普通通知**，所有权不在前台服务身上 —— `stopSelf()` 之后它仍在通知栏，
     * 且 `buildNotification()` 里 `setOngoing(true)`，用户划不掉。停止路径必须先撤。
     */
    void cancelNotification() {
        try {
            NotificationManager nm = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
            if (nm != null) nm.cancel(NOTIF_ID);
        } catch (Throwable ignored) {}
    }

    void refreshNotification() {
        // issue #189：用户主动停止之后，本进程**任何**通知投递都是幽灵 ——
        // 停止路径的顺序是 killProc → stopForeground → setState → cancelNotification，
        // 而子进程的 waiter 线程是异步的，它可能在 cancelNotification 之后才醒过来，
        // 用同一个 NOTIF_ID 把「已停止 · 端口」重新贴成一条 setOngoing(true)、
        // 带「停止」按钮、又划不掉的通知。用户必须再点一次才能清掉。
        //
        // 门放在这里而不是只放在 waiter 里，是因为投递点不止一个（startGateway 的
        // 成功/失败分支、看门狗自愈、onStartCommand 的状态刷新）。只要 userStop 为真，
        // 一次性全挡掉；「启动网关」按钮会先 clearUserStop 再 start，不会误伤。
        if (userStop) return;
        try {
            NotificationManager nm = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
            nm.notify(NOTIF_ID, buildNotification());
        } catch (Throwable ignored) {}
    }
}
