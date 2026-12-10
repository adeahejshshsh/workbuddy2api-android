# WorkBuddy2API · Android 自托管网关

把 [workbuddy2api-panel](https://github.com/linguo2625469/workbuddy2api-panel)（上游
[Sliverkiss/workbuddy2api](https://github.com/Sliverkiss/workbuddy2api)）打包成**能装在手机上常驻运行**的安卓 App：
网关二进制 + 管理面板 + 看门狗 + 保活，全部塞进一个 APK。

一台手机 = 一个 OpenAI 兼容网关：`http://127.0.0.1:7863/v1`（局域网访问把 `127.0.0.1` 换成手机 IP）。

> [!IMPORTANT]
> **使用声明与免责声明见文末（必读）**：本项目仅供个人管理自己的账号；反对并禁止批量注册、
> 售卖额度、二次加壳与卡密分发。上游已于 2026-10-21 停止维护，上游随时可能彻底收紧导致不可用，
> 风险自担。本项目协议为**保留所有权利（All Rights Reserved）**。

* 包名 `com.workbuddy.api`，minSdk 24 / targetSdk 34
* 下载：[Releases](../../releases) —— 装 APK，覆盖安装即升级（账号与 api_key 保留）
* 版本号唯一来源：仓库根 `VERSION`

---

## 能做什么

**对外提供 OpenAI 兼容接口**

* `/v1/chat/completions`（流式 / 非流式）、`/v1/models`
* **OpenAI Responses 兼容**：`/v1/responses` —— Codex 这类只认 Responses 协议的
  客户端可直接接入；推理走 `reasoning_summary_*` 事件族，截断如实报
  `response.incomplete`，每事件带 `sequence_number`；`GET /v1/responses` 回 426
  让 Codex 立刻粘性回落 HTTPS（网关不做连接内状态复用）
* **Anthropic 兼容**：`/v1/messages`（含 `/messages` 别名）、`/v1/messages/count_tokens`
  —— Claude Code 这类只认 Messages 协议的客户端可直接接入，流式按 Anthropic SSE
  事件（`message_start` / `content_block_delta` / `message_stop`）下发；
  两种协议声明联网检索服务端工具时都由网关侧代执行
* 兼容入口：`/v1/search`（DeepSeek Search；带 `"deep":true` 走综述式检索，
  单次 40~66s 换回带引用的综述 + 整页正文）、`/v1/fetch`（网页抓取）、
  `/v2/chat/busy`（模型忙预检）、`/v1/capacity?model=`（按模型查可用账号容量）、
  `/v1/images/generations` 与 `/v1/images/edits`（文生图 / 图生图，模型名按
  `cn:` / `global:` 前缀路由；出图模型在 `/v1/models` 里带 `image_generation: true`
  单列）、`/v1/embeddings`（路由挂了就可用，无单独开关）、`/metrics`（需开 metrics）
* **出视频**：`POST /v1/videos/generations`（缺省阻塞到出片，`wait=false` 秒回
  `task_id`）、`GET /v1/videos/{task_id}`、`POST /v1/videos/tasks`。任务只对**提交它的
  账号**可见（进程内台账）；视频模型在 `/v1/models` 里带 `video_generation: true` 单列
* **MCP 服务端**：`POST /mcp`（JSON-RPC 2.0，无状态、无 SSE）。把生图 / 改图 / 出视频 /
  查任务包成工具面（`list_generation_models` / `generate_image` / `edit_image` /
  `generate_video` / `get_video_task`，可选 `strip_watermark`），Claude Desktop / Cursor /
  Codex / DSH 这类客户端配一个 URL 就能用；工具内部直接调网关自己的 handler，换号 /
  错误策略 / 记账 / 请求日志与 REST 同一条路径
* **续写与救援**：`finish_reason=length` 时同账号补发「已输出内容 + 续写指令」，把多段
  拼成一条客户端可见流；「说一句就停」的语义救援（`features.tool_only_rescue`）**缺省
  关闭** —— 判据只能看「末条是工具结果 + 正文短」，而 agent 循环里的正常收尾完全一样，
  实测会把 1608B 的完整回答当成截断、白打一次上游。打开后仍要求尾部预告动手才救
* **去水印（可选，`features.watermark_strip_enabled`，缺省关）**：
  `POST /v1/images/strip-watermark` —— 把成品图底部的纯白留白整条裁掉，右下角水印随之
  消失。纯本地图像处理、不扣积分；留白不足回 422 并给出实测像素数（绝不硬裁）
* 运维接口（`admin.enabled`，缺省关闭）：`POST /admin/tasks/{name}/run` 手动补跑排程
  （`checkin` / `activity` / `keepalive` / `travel` / `balance_refresh` / `streak_bonus` /
  `growth` —— 后者由面板成长队列执行），
  立刻 202、后台执行、同名任务不并发；`admin.audit_enabled` 时每次操作追加一行 JSONL
  审计（只写 8 位密钥指纹，绝不写明文 Key）
* 多账号池 + 轮转：失败自动换号、模型级冷却、成本分层（优先免费号）、会话粘性
* 可用性告警（`alerting.enabled`，缺省关闭）：健康号低于阈值 / 熔断号过多 / IP 级
  WAF 拦截触发时推 webhook，**连续 N 个 tick 都坏才告警、连续 M 个 tick 都恢复才解除**
  （单次抖动不叫人起床）；可配 HMAC-SHA256 签名头给接收方验真
* 上游目录改版监控（`watchdog.enabled`，缺省关闭）：定期对「客户端实际看到的
  `/v1/models`」取指纹，模型增删或字段变动就经告警通道推一条（首轮只建基线）
* 双域路由：`[realm:]model` 前缀区分国内（cn）与海外（global），跨域自动隔离
* 上游错误原样透传（code / requestId / 原文），并附带 `gateway_hint` 说明该怎么处理

**管理面板**（App 内就是这套网页，`/panel/`）

* 绑账号（OAuth 设备授权 / cockpit 导入）、签到、余额刷新、保活、猫猫旅行、活跃上报
* 账号页可「全部接受 / 领取 / 一键完成可自动任务」
* 模型目录、请求记录、用量统计、配置在线修改（部分字段需重启）
* 手机端已做窄屏适配（触控目标 ≥40px、弹层改底部抽屉）

**手机上常驻的保障**

* **看门狗五层**：进程级（10s tick，退避 2→60s）/ 健康级（`/healthz` 45s 无响应判僵死）/
  AlarmManager / JobScheduler（系统托管，跨重启仍在）/ partial wakelock（锁屏不停摆）
* **被杀诊断**：网关退出码翻成人话（`rc=137` = 被强杀）显示在状态条；顶栏「系统重启 N」= 进程被杀过几次
* **防冻结**：常驻 1×1 全透明图层 + Wi-Fi 锁 + 冻结自检（治「过一会儿连不上、拉回前台就好」）
* **任务列表划掉不停服务**（`stopWithTask=false`），只有通知栏「停止」才真停

**关于耗电**：这个 App 的定位是常驻网关，不可能做到「零耗电」，但强度按最小必要设置：

| 项 | 取值 | 为什么 |
|---|---|---|
| partial wakelock | **带 30s 超时**，看门狗每 10s 续期 | 带超时解决的是**语义**问题：看门狗真被冻住 ≥30s 时锁自动释放，那正是设备该睡的时刻。它**不改变**在线期间的占空比（30s / 每 10s 续期 = 100%），所以系统的「耗电异常」判定该出现还是会出现 —— 这一条不要当成优化承诺 |
| Wi-Fi 锁 | `WIFI_MODE_FULL` | 只要屏幕熄灭后 Wi-Fi 不进休眠即可；`HIGH_PERF`（射频永不降档）是给低延迟游戏用的，对 HTTP 网关是浪费 |
| 兜底 alarm | 每 2.5 分钟重臂到 +5 分钟 | 原来每 10s 重臂，等于这个 5 分钟兜底**永远不会到期**；现在它真能 fire |
| `balance_refresh_minutes` | **30**（模板默认） | 每轮对池内每个账号发一次真实上游额度查询，5 分钟太密 |

**这个 App 会持续阻止设备休眠**（为了在看门狗被系统冻住之前先自愈），所以系统弹出
「耗电异常 / 在后台阻止系统休眠」**属于预期行为，不是缺陷**。实测：带超时的
wakelock + 每 10s 续期，在线期间的占空比仍是 100% —— 对系统来说和 `acquire()` 常驻
没有区别，因此这条提示该出现时会照样出现。App 首页有一行可关闭的说明，点「调整」
直达「设置 → 余额刷新」，关掉一次就不再显示。

已装的老版本不会自动改配置（`files/gateway/config.json` 不会被覆盖）——
现在不必手改 JSON：**设置 → 定时任务 → 余额刷新** 有 5 / 10 / 30 / 60 分钟与「关闭」
四档，保存后**立即生效、不需要重启网关**（`scheduler.SetBalanceInterval` 热生效）。
「关闭」写的是 `balance_refresh_enabled=false`；把分钟数改成 0 是不行的 ——
配置校验会把 `<=0` 回落成 5。

---

## 模型名与域前缀

请求里的 `model` 可带 `cn:` / `global:` 前缀（`cn:deepseek-v4.1-flash` /
`global:deepseek-v4.1-flash`）。它是**网关侧的选号协议**：出站前剥掉，上游只认裸名。

**不带前缀固定走 cn 域，不是两域负载均衡。** `/v1/models` 的条目全部带前缀，没有裸名条目。

两个域是**不同站点** —— 模型目录、免费窗口、积分各自独立，同名模型的价格常不一样
（例：`cn:deepseek-v4.1-flash` 倍率 `x0.11`，`global:` 同名限时 `x0.00`），所以跨域要**点名**。

想改裸名的默认落点，用 `models.bare_realm` 三档（`cn` / `global` / `auto`，默认零变更）：

| 档位 | 裸名的行为 |
|---|---|
| `cn`（默认） | 恒落国内站 |
| `global` | 恒落国际站；**不受「CN 目录未知」那条闸影响** |
| `auto` | 按两域可用性挑 |

客户端只肯发裸名、又想让它走别的域：用 `models.aliases` 配一条映射（面板「模型映射」是
同一份配置，键不带前缀 = 两域都生效，保存即热生效）：

```
deepseek-v4.1-flash=global:deepseek-v4.1-flash
```

**别名是单目标映射**（`modelAlias` 返回一个目标，不参与 `model_fallback` 的降级链）：
改道后这个裸名只走映射目标域，该域号池满了就是 429，不会回落另一个域。要保留跨域兜底
就别改道，让客户端直接发 `global:` 前缀。

## 怎么用

### 1. 装 APK

从 [Releases](../../releases) 下 `WorkBuddy2API.apk` 安装。

打开 App 后按提示点完「保活设置」三项：**省电白名单 → 显示在其他应用上层 → 闹钟与提醒**。
国产 ROM 再放行三处：**自启动 / 省电策略无限制 / 任务列表锁定后台**（各家叫法不同）。

### 2. 绑账号

App 内打开面板 → 添加账号 → 走 CodeBuddy 的 OAuth 设备授权（或导入 cockpit 导出的 JSON）。

### 3. 客户端接入

```
Base URL : http://<手机IP>:7863/v1
API Key  : 客户端 key（「复制密钥」里的 API Key 那一行）
```

本机自用就把 `<手机IP>` 换成 `127.0.0.1`。

> **两把 key 别混（W6-H-03）**：`api_key` 是发给下游客户端的；`admin_api_key` 只在本机
> 面板用（配置 / 导出 / 导入 / 账号增删这些管理接口只认它）。「复制密钥」会把两行分开
> 写清楚，面板「设置」页也能看到 admin key 的状态。

> **局域网访问（W6-H-03）**：出厂 `listen` 是 `":7863"`，也就是**安装后同网段就能访问**
> `/v1` 与 `/panel/`。首次启动会自动生成 32 hex 的 `admin_api_key` 写进 `config.json`
> （日志里会有一行「已生成 admin_api_key」），面板管理面从此只认它 —— 它是这条链路上
> 的**唯一防线**：不要把 admin key 发给客户端，也不要在公共 Wi-Fi 下开着面板。
> 只想本机用就把 `listen` 改成 `127.0.0.1:7863`（改完重启网关），局域网就彻底连不进来；
> 要保留局域网用法就别动 `listen`，改用强 admin key（默认已自动生成）。

### 4. 从源码构建

本仓库只分发**源码**。可安装的 APK 请直接取 [Releases](https://github.com/adeahejshshsh/workbuddy2api-android/releases)
里的产物，不需要自己编译。

要自己出包，需要一条完整的 Android 构建链：

| 组件 | 用途 |
|---|---|
| JDK 17（`javac` / `keytool`） | 编译 App 的 Java 源码、签名 |
| Android SDK：`android.jar`（**platform 36**） | 编译期 stub。`GatewayService` 用到 API 36 的 `Service.onTimeout(int,int)`，platform 34/35 会编译失败 |
| `aapt2`（16.0.0.4 及以上） | 编译 `res/`、链接清单 |
| `d8`（随 `r8.jar`） | Java 字节码 → dex |
| `apksigner` | 签名 APK |
| 自备 keystore | 仓库不含签名密钥；口令通过 `WB2API_KS_PASS` 环境变量传入 |

构建分两步：先 `go build ./cmd/server`，把产物改名为 `libwb2api.so` 放进 APK 的
`lib/arm64-v8a/`（Android 只允许从 `nativeLibraryDir` 执行原生二进制，这是唯一可行
的位置），再走上面这套 Android 工具链把 `apk-src/` 打成 APK。

**服务端**（Go 1.21+）：

```bash
cd workbuddy2api-panel
go build ./cmd/server     # 主网关
go build ./cmd/login      # 登录辅助
go build ./cmd/credit     # 额度查询
```

面板资源（`internal/panel/*.html|js|css`）通过 `go:embed` 编进二进制，改完必须重新
`go build`。`patches/panel-mobile.css` 是手机端的样式覆盖，需要在构建前追加进
`internal/panel/index.html` 的 `<style>` 块末尾（文件里按屏幕宽度分档，与桌面样式
共用同一套 CSS 变量）。

**测试**：

```bash
cd workbuddy2api-panel && go test ./...            # 全部 Go 单测
WB2A_PARITY=1 go test ./internal/upstream -run TestOfficialParity   # 上游协议对齐
python3 tests/android/check_*.py                    # 源码级回归断言（纯文本，不需要 JDK）
```

---

## 目录结构

```
VERSION                  版本唯一来源
apk-src/                 App 源码（无 Gradle：AndroidManifest + java + res + assets + test）
patches/                 打包与移植辅助（panel-mobile.css / zip_align.py / make_icons.py）
workbuddy2api-panel/     上游服务端源码（Go，含手机端 CSS 补丁）
tests/                   源码级回归断言（android/check_*.py）
CHANGELOG.md             变更记录
```

---

## 许可与致谢

* 上游来源：[Sliverkiss/workbuddy2api](https://github.com/Sliverkiss/workbuddy2api)（原始项目），
  本移植基于 [linguo2625469/workbuddy2api-panel](https://github.com/linguo2625469/workbuddy2api-panel)；
  其版权声明作为来源归属保留在 `NOTICE.md`
* **本仓库全部文件：保留所有权利（All Rights Reserved）**，见 `LICENSE`（含 `workbuddy2api-panel/`）
* 上游版权声明（Copyright Sliverkiss / linguo2625469）作为**来源归属**保留在 `NOTICE.md`，不构成本仓库的授权来源
* **使用声明 / 免责声明 / 上游停止维护声明：本文文末已全文收录**，`NOTICE.md` 保留同一份原文与上游版权声明
* 本仓库**不含**任何账号凭据、签名密钥与本机运行数据（见 `.gitignore`）

---

## 使用声明与免责声明（必读）

### 免责声明

本项目仅供学习和研究使用。使用者需遵守 CodeBuddy 服务条款，自行承担使用风险
（包括账号封禁、条款违约等）。作者不对任何因使用本项目产生的直接或间接损失负责。

### 使用声明

本项目（含上游 Sliverkiss/workbuddy2api，下同）的开发初衷只有一个：**方便个人管理自己的
CodeBuddy 账号**——自动签到、保活、给自己的本地工具提供一个 OpenAI 兼容入口。它是免费、
按「原样」提供的个人自用工具。

近期发现有人将本项目用于以下行为：

- **批量注册小号 / 收购账号，对外提供付费 API、共享池、代充等业务**；
- **二次加壳、捆绑卡密（授权码）售卖**，或以「公益服」「低价中转」等名义变相收费分发。

我们对上述行为**表达最强烈的反对**，并声明如下：

1. **一切商用 / 售卖行为与本项目及作者无关。** 本项目不授权、不支持、不参与任何面向公众的
   API 售卖、账号池出租、卡密收费分发；行为人由此产生的一切后果（包括但不限于账号封禁、
   条款违约与法律风险）由其自行承担，与作者和贡献者无任何关系。
2. **批量注册与转售接口配额违反目标平台服务条款。** CodeBuddy / 腾讯系服务条款禁止批量注册
   账号及商业转售接口。上游仓库已删除、停止公开维护——我们无法断定具体原因，但此类滥用行为
   正在毁掉所有正常使用者的环境，请勿再消耗社区的善意。
3. **请勿购买任何「收费版」「卡密版」「公益中转版」。** 本项目永远免费。任何加壳、加密、捆绑
   收费的「版本」都是他人篡改的产物，与本项目无关；且此类分发无法审计，存在被植入后门、回传
   并窃取你 CodeBuddy 凭证的风险（`auths/` 中保存的是明文 accessToken / refreshToken）。
4. **关于开源协议的诚实说明。** 上游基于 MIT 协议开源，协议允许自由使用与修改源码——这是开源
   的本意；但 MIT 赋予的是代码层面的自由，**不赋予**以本项目名义宣传、售卖、捆绑分发，或要求
   作者提供支持与背书的权利。作者不为任何第三方分发版本提供支持、更新承诺或安全保证。
5. **作者保留止损的权利。** 若滥用行为持续，作者可能随时停止维护、关闭或删除仓库，且不另行通知。

如果你的用途是管理自己的账号，欢迎正常使用。

### 上游停止维护声明（2026-10-21）

> **项目已停止维护（2026-10-21）**：后续不再更新代码、不跟进上游变化、不再处理新的 issue / PR。
>
> 原因有三：① **上游已开始禁用反代**——WorkBuddy 对非官方客户端的识别与拦截正在收紧，
> 反代通道的稳定性与存活周期已不可控；② **个人精力有限**——无力长期跟进协议变化与风控对抗；
> ③ **非法转卖泛滥**——大量批量注册小号、售卖额度、二次加壳 / 卡密分发，与初衷完全相悖。
>
> 仓库保持现状可用（已合入的修复不会回退），但请自行评估风险：**上游随时可能彻底收紧导致
> 不可用**；因使用非官方客户端导致的账号风控 / 封禁，由使用者自行承担。
>
> **维护方式披露**：上游近期的 issue / PR 处置、代码审查、测试与修复实现**大量由 AI 辅助完成**
> （自动化编码 agent），合并与发布决策由维护者作出。

### 本项目的授权

**本仓库全部文件保留所有权利（All Rights Reserved）** —— 未经书面许可不得复制、分发、修改、
商用、二次打包或以「公益服 / 低价中转 / 卡密」名义对外服务，也不得移除声明。详见 `LICENSE`。

上游版权声明（Copyright Sliverkiss / linguo2625469）作为**来源归属**保留在 `NOTICE.md`，
不构成本仓库的授权来源。
