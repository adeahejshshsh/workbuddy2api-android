# 变更记录

## 未发布（2026-12-16 上游同步 + 两个已拍板特性）

> VERSION 仍为 1.35.29（未发版）。本段汇总 main 上本次连续合并的 PR #293–#302。

### 同步上游新批次（`6cc16168..3e19b9d9`，25 条）

- **网关/计费/媒体**（#293，对应 `8bc18819` / `4eddf465` / `8724bc4b` / `f9e1a25e` / `a00743c4` / `3cd9f52a`）：
  SSE 终态 abort/aborted/error/network_error 记入 `finish_reason` 并归 `stream_error`；裸 HTTP 500 不罚号（`Bare500`）；
  `WWW-Authenticate` 纳入刷新失败错误；余额聚合只统计积分包（CN + global，summary 与明细都按 `CapacityUnit` 过滤）；
  媒体派发按「余额 − 本次预估 ≥ 保留线」选号（出图 7.3、视频 26/s）；出站 chat 体剔除 `store` / `prompt_cache_retention`；
  `upstream.model_idle_timeout_seconds` 按模型/档位覆盖流空闲超时；媒体 14401 自动下线 30 分钟（按 realm）+ global 窄表媒体名单兜底。
- **指纹跟版**（#294，`4065421a` / `277745e3`）：CN 5.13.1 / CLI 2.185.0、GL 5.12.5 / CLI 2.181.0；CN `/v2/report` 三元组同步
  （61cd03a9… / 1796898248490；本仓 GL 仍共用 CN 三元组，既有口径）；`/v3/config` 两域带 `X-Requested-With: XMLHttpRequest` 并改三段 RPC UA；
  签到族 UA 改为 Electron 浏览器全串。夹具 `official_v3config_head.txt` 与头序表同步。
- **出站 prompt 双向脱敏**（#296，`a3123b8d`）：`features.redact_enabled`（默认 false）/ `redact_words` / `redact_allow`；
  outbound messages 命中 API key / 私钥 / JWT / Bearer / URL 口令 / 口令赋值/自定义词 → `{{KIND_xxxxxxxx}}`；
  流式（含跨 chunk 碎片、流尾 drain）与非流式 `Aggregate` 还原原值；原值只在内存；面板配置页可编辑，保存热生效。
- **面板**（#295，`04d7ef63` / `efa0039f` / `25d2f84c` / `44f8f3df` / `c00df85c` / `b242c71a` / `1f1e9fa9` / `a81092f3`）：
  分组/状态筛选空池守卫；状态筛选新增「已暂停选号」（非 ok 的 `auth_state` 原样保留）；到期提醒三档（已暂停仍计入日均、已禁用不可消耗）；
  账号池多选 + 批量暂停/恢复 + 「只留已选，其余暂停」；状态色条移到多选框左侧；主题三态（跟随系统 → 浅色 → 深色）；
  国际版签到启用（面板单号/组内签到/行内按钮不再按 realm 跳过，`ErrHardCredit` 文案更新）。
- **请求记录思考档位**（#297，`cc8fb0c1` 语义）：上游该提交依赖未移植的 timing 观测；本仓从请求体/出站体解析
  `reasoning_effort` 与 `reasoning_effort_requested` 写入事件；请求记录模型列标 `off`/生效档位，新增推理筛选（关闭思考 / 开启思考）。
- **N/A**：`3e19b9d9` 改的是上游仓库自有 `scripts/autobot.py`，本仓没有该脚本。

### 两个已拍板特性 + 旧 pending 清零

- **① `/v1/responses` 有状态**（#298，`36a02a12` + `89100b05`）：进程内 `responsesStore`（24h TTL、512 条 / 64MiB 双上限）；
  显式 `store=true` 或带 `previous_response_id` 才落库；链式回放展开历史（链深 64、回放上限 8MiB）；缺失回 404 `previous_response_not_found`；
  子资源 `GET/DELETE /v1/responses/{id}`、`POST .../cancel`、`GET .../input_items`（分页）；网关生成 `resp_<24hex>`；
  cancel 终态 409；单条 4MiB 在 begin 判；积分闸拒绝/异常/失败 discard 在途档案。
- **② 浏览器 CORS**（#299，`c02ffb33` CORS 层 + `13884462`）：`ServeHTTP` 最前面写 `Access-Control-*`；
  只认 localhost / 127.0.0.1 / ::1；`null` / `file://` / `app://` 仅在配置了 API Key 时放行；Allow-Headers 含
  `anthropic-dangerous-direct-browser-access`；`/panel/*` 与 `/admin/*` 不回 CORS；预检 204。
- **11‑-128 同号同 body 重发 + 大请求体图片整形**（#301，`67c18f5d`）：`IsAdvisoryBlock` / `isAdvisoryResponse`；
  400 advisory 同号重发 2 次（400ms/800ms），耗尽后 400 `channel_verification_blocked`（不罚号/不解绑，hint 点名换号无用）；
  `WB2A_SHAPE_MAX_BYTES` / `WB2A_SHAPE_MAX_IMAGES` 开启图片去重/限量/超预算丢最旧，丢光仍超 413；`/status` 暴露 `shape`。
- **伪流式 pseudo_stream**（#302，`e1ab0e0a`）：`server.pseudo_stream` 默认 false；流式请求先聚合成功再 `SynthesizeStream`；
  断流（`ErrStreamCut`）/空完成（`EmptyCompletion`）零内容阶段换号；`PseudoKeepalive` 喂活连接。
- **加油站真机探针**（#300，`308e8fab`）：`zz_live_377_test.go`，`WB_PROBE_AUTHDIR` 未设自动跳过。

测试：每批 `bash tests/run.sh all` 30/30 + `tests/android/check_*.py` 14/14；CORS、stateful responses、脱敏、伪流式、重发/整形、
多选/过期三档均有新增用例；CI（含 official-head parity）全绿。

## v1.35.29（2026-12-14）

### 同步上游：导入前批次备份 + 整批回滚（`9847f2af` 的备份部分）

导入是**不可逆**的批量覆盖：导错一份旧文件、或勾错了号，此前只能逐个重新登录。现在每次导入
前先把要动的凭据原件留一份快照。

| 端点 | 语义 |
|---|---|
| `GET /panel/api/accounts/transfer/backups` | 列出批次备份的元数据（不返回内容） |
| `POST /panel/api/accounts/transfer/rollback` | `{"backup_id":"..."}` 整批还原 |

三条设计约束：

- **先备份再写盘**：备份发生在任何 `SaveAtomic` 之前，中途失败删掉半成品目录并整批中止
  —— 宁可不导，也不留「写了一半又没有原件」的状态；`backup_id` 随导入结果显示；
- 备份目录与 `auth_dir` **同级**（`account-transfer-backups/`），`LoadDir` 只扫顶层 `*.json`，
  不会把子目录当账号；`auth_dir` 是相对路径或挂在根上时退回 `auth_dir` 内的隐藏目录；
- 清单只记 basename 与运行态标签，token 落在 `.bin`（0600），清单权限同样 0600。

回滚还原：凭据文件（字节级）、池成员、分组/备注、暂停/禁用状态。**不**还原冷却剩余时间与
熔断计数（时间衰减量按回滚那一刻重算不会更差）；同一批次重复回滚 409。

**本仓差异（真 bug 修复）**：回滚入库走 `AdoptVerified` 而不是 `Add`。`Add` 的新旧判据是
「`ExpiresAt` 更大才算新」（W4-12），而回滚的凭据是**更早**那份 —— 用 `Add` 会被静默丢弃，
池里继续用导入进来的新凭据，**回滚看着成功、实际没退回去**。这是照抄上游会踩的坑，
用例 `TestImportBackupThenRollbackRestoresFile` 就是先红后绿钉住的。

测试 3 条：覆盖导入 → 备份列表 → 回滚（文件字节级 + 池内 RT 双还原）→ 重复回滚 409；
新建号回滚 = 出池 + 删文件；`backup_id` 格式非法 400。全量 30/30、`check_*.py` 14/14。

### 同步上游：账号导入导出支持 ZIP + 逐个勾选 / 按号子集（`9847f2af` 的 ZIP 部分）

**导出**：`GET /panel/api/export/accounts?format=zip` 打成 ZIP，含 `accounts.json` 与
`_manifest.tsv`（`id / nickname / realm / expires_at` + 导出时间与条数）。用户解压后能直接核对，
导入侧忽略非 `.json` 成员。

**导入**：同一个端点既吃单个 json，也吃 ZIP —— 判据看**魔数**不看扩展名（把 zip 改名成 `.json`
再上传是真实发生过的操作）。ZIP 内多个 json 依次解析后合并。

**逐个勾选 / 按号子集**（导入前过滤）：

| 参数 | 语义 |
|---|---|
| `selected_indexes=0,2` | 只导勾中的索引（空 = 全选）；越界/非数字直接 400 |
| `uids=u1,u2` | 只导这些 uid（可逗号分隔、可重复出现，自动去重 trim） |

越界索引**必须报错**：静默忽略会让用户以为「勾了 3 个只进来 2 个」。

**安全边界全在 `transfer.go`**，三道闸都在读取前判：

- 成员名白名单：无 `..` / 空段 / 绝对路径 / 反斜杠 / 控制字符（防 zip-slip 与终端注入）；
- 不收符号链接（`archive/zip` 会把链接目标当内容读出来，那不是账号 JSON）；
- 解压炸弹：成员数 128、单 JSON 256KiB、解包总量 16MiB。

**没有跟的部分**：同提交的「导入前批次备份 + 整批回滚」（`transferBackup*` + 两个端点，约 300 行）。
它要给落盘文件留原件快照并支持整批还原，涉及 authdir 写路径与状态目录约定；先落 ZIP 与选择，
备份/回滚下一批单独做 —— 两件事的失败模式不同（一个是解析，一个是数据恢复），不该捆在一起。

测试 8 条：ZIP 往返、6 种非法成员名、符号链接、超大 JSON、无 JSON 成员、勾选索引、uid 去重、
导出→导入端到端（含 ZIP）、勾选导入、zip-slip 走 handler 得 400。全量 30/30、`check_*.py` 14/14。

### 同步上游：会话成本归集 + `/panel/api/usage/conversations`（`0b38bb31`）

回答的是一个运维真问题：**这一次对话花了多少**。做法是把归档里同一会话键的事件加总。

归档事件新增两个字段，来源必须分开标：

| 来源 | 取值 | 含义 |
|---|---|---|
| `conversation_id` | 客户端在 body 里声明 | 确定性事实 |
| `session_key` | 客户端声明的会话键（metadata / prompt_cache_key） | 确定性事实 |
| `derived` | 网关按内容推测（d- 前缀） | **推测**：同一句开场白开两个对话会被并成一笔 |

键在 `chatCompletions` 里算一次（轮转循环外，重试/换号/降级共享同一个键），归档时按
128 字节截断（走 `logfmt.Truncate`，中文键不会被切成乱码）。

**聚合进来源**：`source + "\x00" + key` 才是聚合键 —— 客户端恰好传了一个与派生键同形的
字符串时不能被并进同一笔。

**没有键的事件单列 `unattributed`**（出图/音频等非对话入口、旧归档行）：悄悄并进某个对话
等于把别人的账算到它头上。

**扫描预算**：默认 32MB（归档上限 100MB，而面板是秒级轮询）。超预算置 `partial:true`
并停止，前端能标注「只扫描了最近 N MB」，而不是假装覆盖了整个窗口。

**面板端点**：`GET /panel/api/usage/conversations?limit=&account=&model=&from=&to=`，
结果带 5 秒 TTL 缓存（把「每轮一次全量扫描」压成「TTL 内最多一次」，缓存键取**原始**查询串
—— 解析会丢掉「非法参数」与「没给参数」的区别）。归档关闭时 `enabled:false` + 空数组，
不是 5xx 也不是 null；没接归档才是 501。

**本仓差异**：会话键带 caller 作用域（`"<caller>\x00<key>"`），归档时 NUL 换成 `/`
（`conversationKeyOf`）—— 同一客户端内仍稳定归集，跨客户端不合并，与粘性键的隔离口径一致。

测试：reqlog 5 条（按来源分开/无键单列/关闭/超预算 Partial/limit 只截行）、面板 3 条
（关闭态、未接 501、TTL 缓存）、server 2 条（归档键取客户端声明、caller 作用域剥离）。
全量 30/30、`check_*.py` 14/14。

### 同步上游：余额刷新按活跃分档 + 渠道级 429 退避（`301d30af` 的 scheduler 部分）

余额查询本身是一次上游登录态请求。此前每轮（默认 5 分钟）全池都查，不管那个号是刚服务过
流量还是闲了一整天 —— 闲置号按活跃节奏查只会白烧请求，并抬高被按查询频率限流的概率；
真撞上 429 后继续按原节奏刷，还会把限流窗口越拖越长。

**两条判据，都不新增对外配置**：

| 判据 | 规则 |
|---|---|
| 分档 | 最近 30 分钟出站过、或当前在途 → 活跃（每轮刷）；否则空闲（每 3 轮刷一次，首见立即刷） |
| 429 退避 | 同一 realm **连续 2 轮**查询全 429 → 整域停刷 10 分钟；任意成功即清零 |

三个实现细节：

- **按「轮」计连击，不按「号」计** —— 否则一个 realm 里两个号同时 429 就算「连续两轮被限流」，
  退避来得太早（`outcomes` 每轮每域只记一次）。
- **手动刷新（面板按钮）不分档、不退避**：人点的操作要立即全量生效；分档只作用于后台周期入口
  `runBalanceRefreshDue`。
- 基准间隔用 `balanceTickInterval()`：循环没起（测试 / 纯手动）时按缺省 5 分钟算，避免
  `balance_interval=0` 让分档退化成「永远到期」。

测试：分档 2 条（活跃/空闲节奏、活跃判据）+ 退避 2 条（两轮才退避 / 成功清零 / 过期放行、
退避期内一次都不查 <-> 解除后恢复）。全量 30/30、`check_*.py` 14/14。

### 同步上游：迟到错误帧不再吃掉已生成内容 + 首帧否决窗口延后（`301d30af` 的 sse/否决部分）

**非流式（`Aggregate`）**：以前一撞到 200 流里的错误帧就**立刻**返回失败 —— 哪怕前面已经
吐出了正文。客户端为那段内容付过钱，却被强制重试。现在错误帧只**登记**，等聚合结束再判：

| 流内容 | 结果 |
|---|---|
| 有正文 / 推理 / 任一工具调用 | 照常交付（迟到错误帧只留日志） |
| 三样全空 + 错误帧 | 交回 `ErrorFrame`（带原文），handler 按首帧否决同口径处置账号并换号 |

**流式（首帧否决窗口）**：本仓的否决在 `server.sseCommitWriter`（writer 层），判据原来是
「第一个 SSE 事件」。上游实测形态是**先发 role-only 帧、再发额度错误帧** —— 窗口停在第一个
data 帧时，status 已被 role 帧提交，错误帧只能以 200 透传，客户端把这一轮当成功、拿到空白回复。

现在窗口开到「首个**可见产出**」（正文 / 推理 / 工具调用）：role-only、usage-only、
finish-only 事件继续扣在缓冲里（仍受 64KB 上限约束），

- 期间撞到 error 帧 → 零字节否决，回调真实 HTTP 状态码换号；
- 出现可见产出 → 整批按原顺序一次写出并转直写；
- 整条流只有 role/finish 帧（协议完整、零正文）→ `Settle` **补发**而不是丢弃。

**没有跟的部分：余额刷新按活跃分档 + 渠道 429 退避**（同提交 `internal/scheduler` +182 行）。
它依赖调度器的分档记账与 realm 级退避表，与本仓调度器结构要先对齐，单独一批再做 ——
避免把「流错误语义」和「后台刷新节奏」耦在一次合并里。

测试：upstream 2 条（正文保留 / 零产出判失败）+ server 3 条（role 帧不关窗口、
可见产出关窗口并补发、只有前导帧时 Settle 补发）。全量 30/30、`check_*.py` 14/14。

### 同步上游：CN billing 主域 401 换域重试（`d2c7ff71` + `138e8028`）

现场依据：个别账号在**主域**回 401，换到同族另一个官方域直接 200（`docs/workbuddy.md` §五；
另见本仓 `IsGatewayUnauthorized` 注释里「同 token /v3/config 200、/v2/* 全 401」）。

**默认关闭** —— 这是把用户 token 发到另一台主机，属于凭证外发，不该由程序替运维决定：

```json
"cn": {
  "billing_fallback": ["https://www.codebuddy.cn", "https://copilot.tencent.com"]
}
```

- 只在 realm=cn、且主域返回 **401 + 判 session 失效（`ErrSessionDead`）** 时按顺序重试；
  401 带 11140/14017 等业务码已被归类为账号故障，换域救不了它，重打只是多泄露一次 token。
- 显式配 `cn.billing_base`（自建/反代）时**强制关掉换域**：备用域是官方站点，不能让 token
  被发到运维没选中的主机上。`applyCNBase` 里顺序即语义（先 fallback 后 base 覆盖）。
- 换域时 `X-Domain` 改成**实际目标**主机名（`hostOf`）：拿主域名去打备用域是自相矛盾的形态。
- 请求体是 `io.Reader` 只能用一次，所以每次尝试都重新构造（`billingJSONAt`）。
- 主域与候选都去尾斜杠：否则 `https://x.cn/` + `/v2/report` 拼成双斜杠，去重也会把同一台
  主机当成两台。

`cn.billing_fallback` 进 `restartRequiredFields`（同样只在装配期写进上游 client）。

测试：换域成功（X-Domain 指向备用域）、11140 不换域、候选去重、默认空、config 三条
（默认关/显式配/显式 base 清空 fallback）。全量 30/30、`check_*.py` 14/14。

### 同步上游：`/v1/models` 支持 Anthropic 形状（`c02ffb33` 的 listing 部分）

官方 Anthropic SDK 列模型读的是 `{data:[{type,id,display_name,created_at}], has_more,
first_id, last_id}`，不是 OpenAI 的 `{object:"list",data:[…]}`。同一个端点靠
`anthropic-version` 头或 `?beta` 查询串分流（鉴权早已由本仓的 `withDualAuth` 覆盖
`x-api-key`，这次只补**形状**）。

两个坑写死在实现里：

1. **id 保留 `cn:` / `global:` 前缀** —— 剥掉后 `global:` 模型会被裸名送到 cn（11102）。
   这些 id 原样回传 `/v1/messages` 可用。
2. **`created_at` 是常量** `2025-01-01T00:00:00Z` —— 上游目录没有该字段，按请求时间生成
   会让客户端每次刷新都看到「模型刚被创建」。

别名映射：`cn:x` 出裸名 `x`（裸名默认走 cn，能命中）；裸名配置自动展开的 `cn:/global:`
同目标键只出一条；**只在 global 配的别名出 `global:x`**（裸名在 cn 解不到它）；通配键
（`claude-*`）是模式不是 id，跳过。`limit` / `after_id` 不实现分页，`has_more` 恒 false。

**没有跟的部分：CORS 层**。同一条提交还给本机页面（`file://` / `null` / localhost）回
`Access-Control-*`，并配套一个 `applyCORS`；本仓 `handler.go` 里**一处 `Origin` 处理都没有**。
要不要支持浏览器跨域是产品决定（本仓过往定位是同源面板 + Android 端），不夹在同步里做 ——
`13884462`（CORS 来源收紧）同样等这个决定。

### 同步上游：会话头稳定会话键（`ec3ca640`）

内容派生键（system + 首条 user）在客户端**压缩上下文**后必然漂移：system 被换成摘要、
首条 user 被改写，于是压缩前后被分配到不同账号 —— 而上游 prompt cache 按账号隔离
（`cache_key` 掺 uid），整段前缀直接 miss。

现在认客户端声明的会话头 `X-BuddyHub-Session-ID`（对齐上游 BuddyHub）：

- 头非空即视为「客户端明确说这就是同一会话」，优先于 body 里的 `conversation_id` 与内容派生键；
- 头值做 **sha256 前 16 字节 → `h-<32hex>`** 再入键：客户端字符串长度/字符集不受控，
  原值直接进内存 map 与 Redis 键既无界也可能带分隔符；
- 空 body 也认头（纯工具续写、无 messages 的请求仍要保持会话）。

**本仓差异**：保留 `caller` 作用域（`ExtractKeyWithHeaderScoped(body, sid, caller)`）——
同一头值在不同调用方之间不共用粘性键，否则多客户端复用同一个 SDK 默认值时互相抢号。
请求不带 caller 标识时作用域为空，键就是纯头派生键（与上游一致）。

顺带把额度窗口的结构化字段接到**通用错误出口**：`writeOpenAIErrorHint` 改成变参
`extra ...map[string]any`（最多一个），`firstErrorExtra` / `mergeErrorExtra` 负责并入且
「同名键以既有字段为准」；SSE 已提交时走 `writeErrorFrameExtra`。三十多个既有调用点不受影响。

测试：session 3 条（头压过 body 且跨 body 同键、定长+不原值入键、caller 作用域、空头回落与
空 body 认头）+ handler 1 条（压缩前后落同一账号、绑定键就是头派生键）。

### 同步上游：Codex 首句整句中性化 + 面板按模型解冷却（`2251b79f`）

**Codex 指令首句**：以前是「换一个词」——把 `in the Codex CLI,` 改成
`in the Codex CLI tool,`。上游后来把 **`CLI tool` 变体也纳入逐字匹配**，于是那条改写法
把自己的指纹又发了一遍。现在整句换成中性句：

```
You are a coding agent running in the Codex CLI( tool)?, a terminal-based coding assistant.
  → You are a helpful AI assistant.
```

用一条正则覆盖两种拼写（`(?: tool)?`），句尾按第一个句点收，不会把后面的
`Codex CLI is an open source project…` 一起吃进来；替换结果不再匹配本正则，幂等。
语义（「你是一个编码代理」）由后续句子与行为指令保留。

顺带修掉 `sanitize.go` 里一行重复的注释（历史遗留的拼接产物）。

**面板「按模型解冷却」**：`POST /panel/api/accounts/{uid}/clear_cooldown`，body 可带
`{"model":"..."}`：

| 入参 | 行为 |
|---|---|
| 带 model | 只删该模型条目（6004 重置墙钟 / 14003 短窗 / 11102·11158 负缓存共用一张表，一次 delete 覆盖三类），同号其他模型与账号级 until 不动 |
| 不带 model | 账号级 until/coolKind/softStreak 一并清，**并连 11102/11158 负缓存一起清** |

后者是本仓的刻意差异：`clearCoolingLocked` 只清 6004 族（负缓存是「官方确定、重试无意义」
的事实，不该被成功请求抹掉）；而运维点「清整个冷却域」时那两条同样是他要解的，所以先调它
再置 `modelCooldowns = nil`。

两种情况都**不动** disabled / paused / 熔断 —— 要「无条件恢复」走 revive。面板展示的
`cn:m-a` 这类路由形态会先 `SplitRealmPrefix` 再查表，否则会出现「点了解冻但没生效」。

测试：Codex 两种拼写都断言「输出恰好是中性句」+ 幂等 + 正文不动；pool 4 条
（单模型/整域/保留禁用/未知 uid）；面板 1 条（路由前缀剥除、只解目标模型、禁用保留）。

### 同步上游：面板新增「客户端接入」页（`f6ec848d`）

新建 `internal/agentcfg` 包 + 面板 `#agents` 页：把本网关渲染成常见 AI 客户端**可直接粘贴**
的配置片段（Claude Code / Codex / 各类 OpenAI 兼容客户端等 7 种）。

**只生成「路径 + 内容 + 合并提示」，不写盘**，原因写在包注释里：面板常部署在远端或容器，
服务端碰不到用户浏览器那台机器的 `~/.claude/settings.json`；而且「让 HTTP 参数决定写哪个
文件」等于把面板变成任意文件写入入口。上游 `wb_agents.py` 的 probe/apply/backup/restore
依赖真正本机写入，本仓不移植那一半。

本仓的三处差异：

| 点 | 上游 | 本仓 |
|---|---|---|
| API key 取值 | `p.apiKey()` 单值 | `key, _ := p.apiKey()`（本仓快照优先 + dedicated 标记的既有口径） |
| 鉴权门禁 | 普通面板鉴权 | **admin_api_key 专属门禁**：片段里带真实 api_key，等于凭据导出，沿用本仓「导出凭据必须独立 admin key」策略；只配下游 key 会 403 `admin_key_required` |
| SPA 冒烟 | `#agents` 在哈希列表里 | 同（已补） |

页面：客户端下拉 + 网关地址（留空按请求推导，`X-Forwarded-Proto/Host` 只影响展示地址、
不参与鉴权）+ 默认模型 + 生成；结果区按文件分块、`.ac-pre` 等宽预格式（折行会让 JSON
看着像坏了）、每块一个「复制」。响应带 `Cache-Control: no-store`（片段里可能有密钥）。

测试：`agentcfg` 包用例 + 面板后端 5 条（列表/生成/推导地址/坏 client 400/无凭据 401）+
前端接线 2 条（导航与视图 id、函数体归属）。全量 30/30、`check_*.py` 14/14。

### 同步上游：账号级保留积分覆盖 + 两个只读 MCP 预检工具（`7bed811f`）

**`pool.reserve_credits_by_uid`**（对应上游 #68）：阈值优先级补齐为
**uid > 按域 > 全局**。

- `0` 是合法值：该号允许烧到 0（「指定号清仓、其他号留底」）—— 没有这条时只能全池一起
  烧穿，或者清仓号永远接不了单。
- 负值/空键由 `normalize()` 剔除，**不钳 0**：钳 0 会悄悄变成「允许烧穿」。
- 软线（`reserve_credits_soft`）**让位给账号级覆盖**：那里的语义就是「这个号要烧到底」，
  软线把它挡回来等于配置互相打架。
- `/status` 新增 `reserve_threshold`（该号当前生效阈值）：与 Priority/Share 同款自证字段，
  uid 打错时这里不会等于配置值。

**两个只读 MCP 预检工具**（零上游请求、不扣积分、不产生台账行）：

| 工具 | 读数 | 说明 |
|---|---|---|
| `get_credit_balance` | 池内积分快照（可用 / 快照 / 总额度 / 按域 + 逐账号） | 与 `/status.credits` 同一个 `creditsSummary`，两处各求和迟早漂移 |
| `get_model_remaining` | 各 (域, 模型) 的窗口额度余量 + 逐账号剩余/限流来源 | 读模型限流映射的最近快照；未注入时 **isError + 说明**，不给空表 |

失败一律 `isError + 原因`：空表会被模型读成「额度全用光」而放弃生成；`realm` 参数写错回
`-32602`（参数错误 ≠ 业务失败）。

`creditsSummary(realm)` 从 `/status` 的匿名块抽成方法，`poolCreditsSummary()` 委派它，
MCP 与 state 端点共用一份求和口径。

### 同步上游：面板「测试」改成真实能力探针（`bb963632`）

此前 `ProbeModel` 发的是**最小纯文本请求**，收到任何非空 content 就判「可用」。问题是
只回文本的模型在真实回合里会让客户端白等（上游实测 98s/58s）—— 面板把它标成可用
就是**假绿**，用户点完「测试」再发真实请求才发现不动。

改成两种判据共用同一条发送链路（超时、错误分类、429/限流解析不重复实现）：

| 模式 | 请求 | 通过判据 |
|---|---|---|
| 窗口探针（自动） | 最小纯文本请求 | 非空 content 帧（额度不白扔，语义不变） |
| 能力探针（面板「测试」） | 带 `Read` 工具 + 必须动手的任务 | **恰好一个** `tool_call`，名字 `Read`，参数里带**本次随机 token** |

关键点：

- **随机 token**：任务里给一个 `probe-<nonce>.txt` 路径，模型必须把它原样写进
  `file_path`。名字对但 token 对不上是模型自己编了路径，不算通过 —— 那证明不了它
  真会调工具。
- **分片参数要拼**：流式 `tool_calls` 的 name / arguments 拆在多个帧里，按 `index`
  累积后再判，见第一片就下结论会把正常调用误判成不匹配。
- **只回文本要给出理由**：「模型只返回了文本，没有产生任何 tool_calls」比一句
  「失败」有用得多。
- 兼容少数忽略 `stream:true`、回完整 `message` 的上游（`delta` 缺省时读 `message`）。

面板那条 e2e 用例的假上游也跟着改：照能力判据回一个带随机 token 的 `Read` 调用，
否则它会因为「只回文本」被判不可用（这正是新判据该有的行为）。

### 同步上游：`models.routes` 有序模型路由表（`650aa12b`）

与 `models.aliases` 的分工是这次要记住的重点：

| | aliases | routes |
|---|---|---|
| 语义 | 改名（客户端名 → 真实名） | **改道**（运维把裸名钉到某域/某模型） |
| 命中顺序 | 无序 map | **数组顺序，首条命中** |
| 响应 `model` | 回显客户端原名 | 按上游实际值返回 |
| 同时配置 | — | **routes 优先**（命中即跳过 aliases） |

规则语义：

- `match` 只对**裸名**匹配（客户端写 `cn:`/`global:` 前缀就是点名，路由不介入；
  空 model 回落出的 `auto` 也不接管），`*` / `?` 通配、大小写不敏感。
- `target` 可带 `cn:` / `global:` 锁域，不带则只换名、域按现状。
- `override_catalog=false`（缺省）：**目录里已有的同名模型不劫持**；目录未知时也
  不动 —— 判断不了就不改，否则上游目录探测故障期间一条 `*` 会把整池请求打到规则
  目标上。`true` 才强制改写（把裸名钉到指定渠道）。

配置面在保存时就校验（`normalizeModelRoutes`），写错点名第几项：`match`/`target`
不能空、`target` 不能带通配、`match` 不能带域前缀（永远命中不了，锁渠道请写
`target`）、`target` 前缀只认 `cn:`/`global:` 且后面必须有模型名。

`/v1/models` 会**透出精确路由名**：只列「match 不含通配 + 规则确实命中 + 目标在本次
可见列表里」的规则，克隆目标条目、`id` 换成 match、附 `routed_to`。客户端只认
`/v1/models` 来发现模型名，配了不列等于「配了没人知道」；通配规则不列（`glm-*`
这种字符串点不了名），客户端名被 hidden 时也不列（目标可见 ≠ 允许用它点名）。

**落点**：`livecfg.Snapshot.ModelRoutes`（含切片克隆，防调用方 append 改到底层数组）→
`Handler.Config.ModelsRoutes` / `loadLive()` → `chatCompletions`（在 aliases 之前，
命中后 `routed=true` 并跳过别名与 `bare_realm`）→ `modelList()` 追加路由条目。
启动装配与面板保存两处都接线（热生效）。

测试：`routeModelTarget` 命中表（精确/通配/大小写/锁域/不命中）、`override_catalog=false`
的目录门（目录未知时不动）、`routedModelEntries`（精确才列、hidden 不列、目标不可见
不列、既有条目不改写）、配置校验 7 种坏值。

### 同步上游：`retryable:false` 只给自家窗口停车（`2fab825d`）

429 的额度窗口此前不分来源：上游 6004/6000（**模型级**限流，换个模型就能继续跑）也带
`retryable:false`，客户端据此把整轮打死 —— 它本可以换个模型继续。

现在分两档：

| 来源 | 字段 |
|---|---|
| 上游 6004/6000 全池该模型配额耗尽 | `reset_at`（Unix 秒），**不带** `retryable` |
| 我们自己按窗口百分比停的车（#305） | `reset_at` + `retryable:false` |

窗口短于 **10 分钟**（或上游没给重置时刻）时两档都**不下发**结构化字段：让客户端按普通
可重试退避就行，标 `retryable:false` 反而会让它放弃本可恢复的重试。

字段挂在 429 的 `error` 对象上（`writeModelQuotaError` / `writeOpenAIQuotaError` 共用一个
`extra` 映射），SSE 已提交时走 error 帧，与既有两条出口一致。

测试 `TestModelQuotaWindowFields`：零值 → nil、5 分钟 → nil、30 分钟上游 → 只有 `reset_at`、
30 分钟自家 → `reset_at` + `retryable:false`。

### 同步上游：导入接受单键静态 API Key、备注随备份走（`4ba936cb` 的前半）

**单键静态 Key 能导入了**：BuddyRelay 一类导出把 `ck_`/`pt_` 开头的静态 Key 放在单独的
`token` 键里，没有 `refresh_token`、通常也没有 `uid`。此前导入的必填判据是
`uid && access_token && refresh_token` 三条齐备，这类文件整批落 skipped。

- 判据改成「有 `access_token` 且（有 `refresh_token` 或 它是静态 Key）」，前缀集合复用
  `auth.IsAPIKey`，不在 panel 再写一遍。
- uid 缺省时按 `addAPIKey` 同一口径从 key 派生 `apikey-<id>`（`resolveAPIKeyUID`，同包）。
- **静态 Key 不参与覆盖求证**：它没有 RT 可轮换，`VerifySessionByRefresh` 只会给
  inconclusive，反而把同一份导出再导一次卡成 skipped。
- 普通 OAuth access token 单独出现（有 at 无 rt）**仍然拒掉** —— 无法刷新，导进来就是
  一个很快会死的号。

**备注随备份走**（`remark` / `note` 两个键同义，后者是 workbuddy-switch 备份的写法）：

- 备份带备注 → 写回 `Pool.SetRemark`；
- 备份没带备注 → **绝不清空本地**（覆盖导入换的是凭证，不是运维写的备注）。

**没跟的部分**：同一条 PR 里的「CN 签到活动结束后不再写」依赖「先查活动状态再决定签不签」
这条前置路径，本仓 `checkinOne` 目前没有这次预查（只有签到本身 + 幂等错误兜底）。要跟这条
得先引入 `GetCheckinActivityStatus` 预查，属于独立改动，没夹在本批里。

测试 4 条（remark 写回 / note 同义且不覆盖本地 / 静态 Key 导入并派生 uid / OAuth 无 RT 仍拒），
其中「写回备注」**变异验证过**（删掉 `SetRemark` → 用例红）。

### 同步上游：账号显示名收成「备注 → 昵称 → 兜底」三档（`0d040ef7`）

同一个号在不同页面显示不同名字，是三十多个调用点**各自拼一份兜底**造成的：`uid.slice(0,8)`、
`'未命名'`、`uid`、`"昵称(uid8)"` 各写一遍。没写备注的号尤其明显 —— 备注只在有备注的号上
生效，剩下的各页面各显示各的。

改成判定收在两处：

| 函数 | 用途 | 顺序 |
|---|---|---|
| `remarkName(uid, nameHtml)` | 单列展示 | 备注 + 原标识虚体 → 昵称 → 调用点给的兜底 |
| `remarkNameWithUID(uid, uidHtml)` | 只有一列账号标识的表（限流明细 / 额度扫描 / 用量按账号） | 备注 → 昵称 + uid8 虚体 → uid8 |

`nicknameOf` / `accountOf` 从 `overviewData.accounts` 按**完整 uid** 精确取（此前 `remarkOf`
里内联的 `find` 顺手抽出来复用）。

用量明细的账号行已切到 `remarkNameWithUID`：主文本三档回落 + uid8 虚体保证定位得到；
**副行只在有备注时放昵称** —— 没备注时主文本已经是昵称，副行再写一遍是重复。

测试 `TestAppJSDisplayNameFallback`（5 个断言）**变异验证过**：删掉 `remarkName` 里的
昵称分支 → 用例红。

### 同步上游：到期提醒单列「不可消耗」的禁用/暂停号（`8e2ff9d6`）

禁用 / 暂停的号不参与选号，积分**耗不掉**，却和可用号一起算「到期前日均需耗」——
把到期压力算高了（上游实测 25 个号里 10 个禁用，占未到期批次 35%）。更麻烦的是余额
后台刷新会**跳过**禁用号，这些行的数据停在最后一次成功刷新，日期一过又被静默丢掉，
在面板上看起来像「积分被消耗了」。

两处渲染（逐包明细版 `renderExpiry`、快照版 `renderExpirySnapshot`）都做了同一套处理：

| 元素 | 冻结号 |
|---|---|
| 行内徽标 | 「已禁用·不可消耗」/「已暂停·不可消耗」 |
| 到期日 + 金额 | **照常显示**（重新登录 / 解禁后积分仍在，到期前重登是真实行动信号） |
| 到期前日均需耗 | `—`（明确写「不可消耗」，不能给一个「按可用天数摊」的假数字） |
| 颜色 | 弱化到 `--ink-3`（红色只留给「真的要过期了」） |
| 说明行 | 「（其中 N 个不可消耗）」 |

测试 `TestAppJSExpiryFrozenAccounts`：两条冻结行各带标注、两种原因可区分、冻结行日均需耗
为 `—` 而可用行仍是数值、金额不被隐藏、说明行计数正确。**变异验证过**：把
`renderExpirySnapshot` 里的 `frozen` 判据改成恒 false，用例立刻红。

### 同步上游：usage 里 cache/思考字段为 null 时不再伪造 0（`888f24c7`）

`convertUsage` 旧实现是 `if c, ok := d["cached_tokens"]; ok` —— 键存在、值为 `nil` 时
`ok` 仍为 true，于是把 `"cached_tokens": null` 原样下发。Codex 按 `i64` 反序列化
`response.completed`，遇到 null 直接 **`invalid type: null, expected i64` 整轮断流**。

改成「null / 缺键 = 未观测」：

| 情形 | 旧 | 新 |
|---|---|---|
| `cached_tokens: null` | 下发 null（客户端崩） | 不下发该键 |
| `cached_tokens: 0` | 下发 0 | 下发 0（**量过的未命中**，不是「不知道」） |
| 只给平铺别名 `prompt_cache_hit_tokens` / `cache_read_input_tokens` / `cached_tokens` | 丢掉 | 按优先级回退取到 |
| 无 details | 整个 `input_tokens_details` 缺失 | 两个 details 对象恒存在 |

顺带补 `output_tokens_details.reasoning_tokens`（Responses 规范字段，默认 0）：缺了它，
客户端会把思考 token 全算进正文。取值优先 `completion_tokens_details.reasoning_tokens`，
为 0/缺省时退顶层 `completion_thinking_tokens`（只认正数）。

顶层三个 token 字段只做「是不是数字」的过滤、**不改原值类型**（int 仍是 int）。

### 同步上游：账号池的状态筛选记住选择（`c3883f64`）

复用 #160 的本机偏好（`wb2api.pref.v1` 的 `accState`）：选过「正常」后刷新/重开保持，
选回「全部状态」即删键。**首访仍是「全部状态」**——#338 的可见性不动，新浏览器照样先
看到待重登/封禁号。

空池守卫：`renderAccounts` 会被 5s 轮询用 `d.accounts || []` 调用，一次空快照不能把刚
恢复的偏好清掉（`lastAccountsList` 为空时不做回退判定）。

### 同步上游：总积分副标题区分「没有请求」与「上游没回积分」（`178da9c4`）

只有 6 张卡、请求数 0、总积分显示「—」时，用户读不出是**没流量**还是**统计缺口**。现在：
样本数为 0 时，`requests == 0` → 「本区间无请求」；`requests > 0` → 「有请求·上游未回积分」。
只改副标题文案，数值口径不动。

### 已覆盖，无需再合

`00dd4edd`（时长正则接受裸 `"0"`）：本仓 `DURATION_RE` 早就是
`/^(0|(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+)$/`，`durationBad('0')` 判假。

### 同步上游：国际版出站指纹跟到 5.12.4（`04a6f267`）

国际侧从 5.11.7 直接跳到 **5.12.4**，内置 CLI 升到 **2.181.0**（与 CN 5.12.3 同号）：

| 项 | 旧 | 新 | 证据 |
|---|---|---|---|
| `client_version_global` | 5.11.7 | **5.12.4** | `install-manifest.json` appVersion + `cli/product.json` genieVersion |
| `cli_version_global` | 2.176.0 | **2.181.0** | `cli/package.json` 的 `@genie/agent-cli` |
| 授权链接 `version=` | 5.11.7 | **5.12.4** | 官方写自己的包版本（与 UA 同源） |

三处静态交叉：`install-manifest.json` appVersion、`cli/product.json` genieVersion /
commit / date、`WorkBuddyAI-app.exe` 的 FileVersion/ProductVersion 全是 5.12.4。

UA 形态没变，只换版本号：chat `WorkBuddy/<ver> workbuddy-ai/<ver> CLI/<cli>`、
RPC `workbuddy-ai/<ver> workbuddy-ai/<ver> CLI/<cli>`。`X-Client-Product` 仍是
`applicationName = workbuddy-ai`。

**没有跟的两处**：

1. **国际版 `/v2/report` 三元组**（`59e2205b…` / 1796726880106）：本仓这套指纹
   有意**不分档**，CN / GL 共用一份 CN 分发包的值。要分档得先决定「GL 上报用哪套值」
   —— 那是一次独立改动，不夹在跟版里做。
2. **`checkinUA` 扩到国际版**：上游自己也没做。5.12.4 里签到族覆盖仍是纯版本门限
   （`isClientVersionAtLeast(ver,5,12,0)`，没有 realm 判断），但 GL 那个值是**完整浏览器
   UA 串**（含 `Mozilla/… workbuddy-ai/5.12.4 Chrome/…`），静态推不出来，得动态抓包。
   本仓 `billingUA` 对 GL 发的也是短串形态，与其猜一个不存在的串，不如等实测。

`64d2457d`（对拍门禁把 `x-client-version` 归入版本族）**不适用**：本仓的 parity 门禁
没有 `versionedHeader` 这套口径，没有红要先修。

### 同步上游：国内版出站指纹跟到 5.12.3（`6986f7aa`）

整机换到 WorkBuddy 5.12.3 之后，CN 版本段与内置 CLI 段都旧了：

| 项 | 旧 | 新 | 证据 |
|---|---|---|---|
| `client_version`（CN） | 5.11.3 | **5.12.3** | `install-manifest.json` appVersion + `cli/product.json` genieVersion 三处一致 |
| `cli_version`（CN） | 2.176.0 | **2.181.0** | `cli/package.json` 的 `@genie/agent-cli`，客户端 `resolveBundledCliUserAgent()` 原样拼成 `CLI/<ver>` |
| `/v2/report` 三元组 | 5.11.3 / `ecace0f7…` / 1794502169764 | **5.12.3 / `ecf7b820…` / 1796233767233** | 同为 `cli/product.json` 的 genieVersion / commit / date |

运行时旁证：客户端自带探针 `GET 127.0.0.1:18488/workbuddy/probe` 回
`{"app":"workbuddy-desktop","version":"5.12.3","platform":"win32"}`。

**国际版一律不动**（5.11.7 / CLI 2.176.0）：本机没有国际版 5.12.x 包，没有证据就不改。
`version_pin_test` 里 global 侧的字面量明确不许跟着变。

**没有跟进 `checkinUA`（5.12.0 起签到族单独换 UA）**：上游的 billing UA 默认是
`axios/1.16.1`，所以那条改动是「给签到路径加一个 WorkBuddy 串」；而本仓
`billingUA` 本来就把**所有** billing 路径发成 `WorkBuddy/<clientVersion>` ——
签到族早已是 5.12 形态，再加一层等于同一串写两遍。这是有意的口径差异，不是漏做。

测试：`version_pin` / `useragent` / `report_fingerprint`（三元组字面量）全部跟着改，
`TestDesktopFingerprint593` → `TestDesktopFingerprint523`。

### 同步上游：重登/热重载换上新凭证就撤掉「不可续期」（`eab03247`）

`renewDead` 此前**只在 refresh 成功时清**，而重登走的是另外两条路：

| 路径 | 为什么没清 |
|---|---|
| 面板 OAuth 重登 → `saveLoginAuth` → `Pool.Add` | `Add` 对已在池的号只换 `e.a`，条目上的 `renewDead` / `sessionDeadFails` 原样留着 |
| 往 `auths/*.json` 放新文件 → `Reconcile` → `AdoptNewer` | 搬令牌但不碰标记 |

后果不只是显示错：这种号可能被保活排除，**永远等不到那次能清它的 refresh**。

两处都补上 `ClearSessionDead`（语义：换上新凭证 == refresh 成功 == RT 链路复活）。
顺带把判死种类透出成 `renew_dead_kind`（`revoked` / `expired` / `invalid_grant` /
`12153` / `gateway401` / `unknown`），面板标签显示「不可续期 · revoked」——运维据此
区分「等窗口过了重登就行」与「这个号彻底废了」。与 `renewDead` 同生命周期。

**顺手修一处注释撒谎**：`MarkRenewDead` 的注释写「落盘：重启后仍要知道」，而
`persist.go` 的 `stateAccount` 从来只落 `sessionDeadFails`，`renewDead` 根本不在快照里。
注释按事实改写（运行态，重启后下一轮余额刷新重新置位）。

测试：`TestReconcileNewTokenClearsRenewDead`（含「没换凭证不许清」的反向断言）、
`TestSaveLoginAuthClearsRenewDead`。

### 同步上游：每账号每日积分预算 `pool.daily_credit_limit`（`8bcd43c5`）

整池闸拦不住「一个号被烧穿、其他号还闲着」——上游额度是按账号算的。新增单账号闸：
当日累计实扣 `usage.credit`（跨模型求和，CST 自然日切日）达到 `pool.daily_credit_limit`
即退出选号，**次日 0 点自动恢复**。默认 **0 = 关闭**（钱相关开关，升级不该静默开始拒流）。

判据落点：

| 位置 | 行为 |
|---|---|
| `pickLocked` / 最早到期兜底 | 满额 continue（兜底是最后一道选号路径，不能把满额号捞回来） |
| 粘性 `PickByUID` / `PickByUIDForModel` | 满额返回 nil → 解绑换号（只拦新会话等于没拦） |
| `AvailableUIDs*` / `AvailableUIDsForRealm*` | 不出现在可用集合（否则面板报可用、请求报 no_healthy） |
| `ServableNow` / `ServableForRealm` / `SlotWaitForRealm` | 满额不算可服务、不报「等名额」（等不来） |
| `NoPick` | 新增 `daily_capped` 计数（不混进 cooling，处置不同：等次日而不是等解封） |
| `/status` | 透出 `daily_credit_spent` / `daily_credit_limit` / `daily_credit_capped` |

**`tokens<=0`（3D 按次计费）也计入日预算**：没有 token 观测只是算不出单价，实扣是真的，
漏掉就等于满额判定对整条计费线失明。

落盘：`stateAccount.daily_credit_spent` / `daily_credit_day` 只落**当天**的数，跨天不写不恢复
—— 重启不该把昨天的用量带进今天，也不该重启就绕过预算。

测试 5 条（默认关、到线让位、tokens=0 计入、三个状态字段、当日跨重启恢复 + 跨天丢弃）。

### 同步上游：保留积分软线 `reserve_credits_soft`——只停新会话（`442d1901`）

保留积分本来只有一条线：余额 <= 阈值就整个号停单。问题是上游的**前缀缓存按账号算** ——
一个几十万 token 的会话在临界点被换号，下一个号要把整段前缀重算一遍，代价远高于让这个
号把余额烧到硬线（上游 workbuddy2api-hub#102）。

新增软线：`pool.reserve_credits_soft`（默认 **0 = 关闭**，行为与旧版逐字节一致）。
配了且高于硬线时：

| 场景 | 判据 |
|---|---|
| 新会话选号（轮换 / 兜底 / 可用集合 / healthz / 状态口径） | 软线：余额 <= 软线即停 |
| 粘性命中（`PickByUID` / `PickByUIDForModel`） | 硬线：烧到 `reserve_credits` 才解绑换号 |

- `reserveBlocked(e, modelFree, continuation)` 新增 `continuation` 参数，判据收敛在
  `reserveSoftThresholdFor`：软线**配得比硬线低**时不放宽，仍按硬线（软线是「提前停」的
  线，不是「允许烧更深」的线）。
- `PickByUIDForModel` 此前**没有**任何保留积分判定（只有积分保底 + 在途），这次一并补上
  硬线判定：粘性路径不该是绕过保号的缺口。
- 配置面板加「保留积分软线」输入，热生效（`saveConfig` 与启动两处都接线）。
- 本仓没有上游 #68 的 `reserve_credits_by_uid` 账号级覆盖，所以「清仓号压过软线」那条
  优先级规则没有对应语义 —— 行为边界改由 `TestReserveSoftBelowHardLineStillUsesHard` 钉住。

测试：`internal/pool/reserve_soft_test.go`（4 条：只停新会话 / 老会话仍守硬线 / 关闭即旧
行为 / 软线低于硬线不放宽）、`cmd/server/reserve_soft_config_test.go`（默认 0、文件覆盖、
负值钳 0）。全量 `tests/run.sh all` 29/29、`check_*.py` 14/14。

## v1.35.28（2026-12-10）

> 继续同步上游（第 14 → 25 轮，25 批）：会话粘性改 MRU 候选、额度扫描与真实限流账本、
> 出站连接池按凭据隔离、账号备注落服务端、任务历史与 CSV 导出、模型单测、裸名域偏好。
> 测试 29/29、`check_*.py` 14/14 通过。版本 `1.35.27` → `1.35.28`（versionCode `13527` → `13528`）。

### 升级须知

1. **会话粘性变成 MRU 候选列表**（`5206488f` `0f32cce7` `ae87a133` `ca113925`）：一次
   `Bind` 现在记住最近若干个账号，首选那个挂了会按顺序回落，不再在多开窗口里反复换号。
   候选深度由 `session_sticky.history_depth` 控制（默认 3）。
2. **超长会话不再参与粘性**（同批的 `max_messages`）：历史条数超过 `max_messages` 的
   会话每次请求都会被上游判成新会话，钉住它只会让流量撞同一堵墙。默认 0 = 不限。
3. **6004 换号不再占用轮转预算**（#311 地基）：以前一次换号同时吃掉一个 `MaxRotate`
   名额，号池大但都在撞 6004 的部署会提前耗尽预算。现在换号与轮转分开计数。
4. **出站连接池按账号凭据隔离**（#324）：同一上游、不同凭据共用一个 `Transport` 时，
   一个号被上游掐掉的连接会毒到别的号。现在按 (上游, 凭据) 分池。
5. **账号备注改读服务端 `state.json`**（`8d4642be`）：此前只存浏览器 localStorage，
   换设备/清缓存就丢。现在服务端优先，localStorage 仅作回退。备注落盘带 24 rune 截断。
6. **额度扫描默认关闭**：开启后会对上游发**真实计费请求**去探每个号的模型额度，
   面板「额度扫描」页会显示进度与结果。不要在生产号池上随手全量开。
7. **轮转与限流口径**：限流事件现在区分上游 / 本地来源并合并去重（10 分钟窗口），
   `limit_order` 与配额预过滤是新增 API；连坐暂停的「一键解除」会**清零**回退计数与命中数
   —— 误点之后真实的限流保护会回到 30s 基线上。
8. 新增 `models.bare_realm`：裸模型名（无 `cn/` `global/` 前缀）默认打哪个域。


### 同步上游：额度扫描行显示备注名（`2fbec192` 的语义）

额度扫描表的账号列此前是 `esc(String(r.uid).slice(0, 12))` —— 一串裸 uid 前 12 位。
填了备注的人在这个表里**看不到自己的备注**，等于白填。

改成 `remarkName(r.uid, '<code>…</code>')`：有备注时显示「备注 + 原标识（浅色虚体）」，
没有备注时与原来一致。

测试相应补两处：
- 沙箱 stub 加 `remarkName: (uid, html) => 'RM[' + uid + ']' + html`（可辨识标记）
- **新增断言**：`got.Body` 必须含 `RM[ok1]` / `RM[full1]` —— 光加 stub 只能让测试不报错，
  验不了「真的经过了 remarkName」

### 补测试：账号备注的落盘往返（`5aa4b063`）

备注此前只存浏览器 localStorage（#261 改成服务端优先），而**丢数据的唯一可见后果是
「备注自己消失了」** —— 不报错、不告警，也没人会立刻发现，直到要用的时候。

新增两个用例钉住 `state.json` 的读回路径：

| 用例 | 钉什么 |
|---|---|
| `TestSetRemarkPersists` | 首尾空白被去掉；`Flush` → 重新 `New(fp)` → 备注还在；清空也落盘（三次重启验证） |
| `TestSetRemarkUnknownAndTruncate` | 未知 uid 返回 `false`（面板据此回 404）；超长按 **rune** 截到 `remarkMaxRunes`，不是按字节 |

第二条容易被忽略：按字节截断会把中文切成半个字，而 `remarkMaxRunes` 与 `groupMaxRunes`
同口径（24），两者不一致的话面板输入框的 `maxlength` 就和后端对不上。

### 补测试：工具描述在 identity 档下也洗（`b519cebe` 的语义，本仓已有实现）

本仓 `sanitizeTools` 的实现是 `_ = brandGlobal` + 恒调 `sanitizeTextIdentity` ——
**有意忽略**那个开关。理由是：`features.sanitize_brand_scope=identity` 的语义是「用户说的
话不改」，而工具描述是客户端作者写的固定模板句，从来不是用户发言。identity 档下漏洗
等于白送一条 11‑-128 指纹。

**实现早就在，但没有任何测试钉住它。** 新增 `TestSanitizeToolsIgnoresBrandScope`：
- identity 档（`brandGlobal=false`）下身份句被拍平
- 描述尾部的真实用法说明保留（不属于指纹）
- **两档对工具描述的处理必须一致** —— 这条防的是「哪天有人顺手把它改成按
  `brandGlobal` 分支」，缺口会静默回来

### 同步上游：请求记录的模型列标出落域（`c5d2f3b7` 的另一半）

cn 与 global 有同名模型，而 `Model` / `ModelEff` 常是**不带域前缀的裸名** —— 没有这一列，
裸名只能两边都认，看不出这条到底打到了谁。

`reqModelCell` 在模型名后加域标签：`国际版` / `国内版`。**老归档行没有 `realm` 键时不给
标签也不臆测** —— 空串 ≠ cn，把旧行显示成「国内版」是错的。

数据链路（上一轮我误判过一次，这里记清楚）：

```
acct.Realm()  →  st.realm  →  e.Realm  →  JSON "realm"  →  前端 e.realm
                handler.go:2466   logging.go:754
```

**上一轮的错误**：我只 grep 了 `internal/reqlog` 包内部，看到 `Realm` 字段只有声明与注释、
没有写入点，就断言「死字段、永远不显示」，还把它列进了「字段解析了但丢弃」的模式清单。

实际上写入点在**包外**：`internal/server/logging.go:754` 的 `e.Realm = s.realm`。
教训很直接 —— **判断「字段有没有被写」必须 grep 整个仓库，不能只看定义所在的包**。

### 同步上游：模型与档位页可按指定账号单测一个模型（`c5d2f3b7`，#334）

模型表每行多一个「测」按钮：选一个账号、发一条最小对话，只回报这一次能不能通。

**为什么是旁路观测**（服务端 `Scheduler.ProbeModel` 的两条设计）：

- **不过 `WindowProbeBlocked` 那套闸门**。用户点「测试」就是问「现在这个号能不能调这个
  模型」，被「冷却中 / 暂停 / 积分保底」挡回去等于不回答。
- **不写回池状态**。冷却、熔断、权重、额度窗口一律不动 —— 一次旁路请求的成败不该影响
  真实流量（同 `quotascan` 口径）。

结论按三态显示：`✓ 通了` / `⏳ 额度满（带重置时刻）` / `✗ 其它错误（带原始回执）`。
另有 `realm_mismatch` 提示：点了国际站的模型却选了国内站的号，上游必然 11102/11158，
先点名，别让人以为是号坏了。

**本仓适配**：
- `upstream.SplitRealmPrefix` 本仓原先没有（只有 `trimRealmPrefix`，只剥前缀不给 realm）。
  补上 —— 面板要按 realm 选端点，而 `trimRealmPrefix` 的老调用方只要裸名，两者分工不同。
- 路由用 `p.route(...)`（本仓形态），不是上游的 `p.mux.HandleFunc(...)`
- 上游测试的 `useRealmForTest` helper 本仓没有，去掉调用（realm 默认值由 config 提供）

**没做的那半**：上游同一条提交还改了请求事件表（加「落域」列）。那是纯展示改动，
与本条功能独立，本次没有一起合 —— 需要时单独提。

### 同步上游：账号备注改读服务端（`8d4642be` 的核心语义）

**此前前端一直读浏览器本地。** 后端 `Pool.SetRemark` 与落盘、`POST /panel/api/accounts/{uid}/remark`、
`/panel/api/accounts` 下发 `remark` 字段**本仓全都有** —— 但 `remarkOf()` 读的是
`localStorage`，于是：

- 换设备 / 换浏览器 → 备注消失
- 别人打开面板 → 看不到你写的备注
- 服务端存着一份，前端从来不读

改成**服务端优先，localStorage 回落**：

```js
const acc = ((overviewData && overviewData.accounts) || []).find(s => s.uid === u);
if (acc && acc.remark) return String(acc.remark);
```

localStorage 那份是历史包袱（早先只存本机），留着当回落 —— 用户已有的本地备注不至于
一夜消失。

**配套的测试沙箱**：三个 vm 用例（`TestAppJSExpiryRowsExpandToAmounts` /
`TestAppJSDailyBarsTitlePerBar` / `TestQuotaScanStateRenders`）只截取 app.js 片段并注入
stub，`remarkOf` 引入 `overviewData` 依赖后 stub 不够。给它们补 `overviewData: { accounts: [] }`
—— 空池，不改变被测行为。

### 修复：`remarkText` 只有调用没有定义（本仓既有 bug）

`app.js` 里有 **3 处调用** `remarkText`，但**从来没有定义**：

| 调用点 | 上下文 |
|---|---|
| 任务分段标题 | `remarkText(segment.uid, segment.accountName)` |
| 额度扫描行 | `remarkText(s.uid, s.name || s.uid.slice(0, 8))` |
| 余额曲线 `<title>` | `esc(remarkText(s.uid, ...))` |

一旦这些路径真的执行就是 `ReferenceError` —— 而且**不会在加载时报错**，只在渲染到那一行时炸。

之前的 vm 测试没走到这几条路径，所以一直是绿的。这是在试着把 `remarkOf` 改成「服务端优先」时撞出来的：改动让那些路径被执行到，测试立刻红了。

补上的实现与上游一致（纯文本版：`备注 + ' ' + 名字`），放在 `remarkName` 之前 —— 纯文本上下文（title / toast / confirm / option / textContent）不能塞 HTML。

### 同步上游：账号池按鉴权状态筛选 + 导出状态清单（`70eec8f1` `1b1bcbc5`，#338）

**这一条修的是「数不出来」**：`/healthz` 说 6 个待重登，面板上却数不出 6 个 ——
因为前端按 `disabled_reason` 的正则分类（`disabledKind`），而 `reauth` 号会落进
「登录失效」或「已禁用」两个格子。两套判据不同源，数字就对不上。

- **状态下拉**（`accStateFilter`）：取值就是服务端 `auth_state` 枚举，与
  `reauth_required` 同一判据；数量按**全池**算（筛了国内版也能看到全池有 6 个待重登）。
- **与 realm/分组是「与」关系**：筛了待重登再筛国内版，看的是国内的待重登。
- **导出状态清单**（`btnAccStateCsv`）：8 列 CSV，**不含任何 token**，范围 = 当前筛选
  视图。与「导出账号」（凭证 JSON，含 token）并列 —— 那个换实例，这份派活/对账/钉群里。

**tag 用的是混合方案**（本仓与上游的差异处）：label 优先取 `auth_state`（与 healthz
同源），取不到时回落 `disabledKind` 的文本分类；**`tone` 与 `disabledAge` 保留** ——
本仓能显示「上游封禁 · 3 天前」，上游只有 label。逐字照搬上游会让信息量下降。

**本仓适配**：
- 上游 `btnAccExport` ↔ 本仓 `btnExportAccounts`（改名，不是重构）
- 测试统一走 `nodeBin`/`nodeCmd`（linker64 中介，直接 exec 会 permission denied）
- 删掉上游的 `TestAccountsStateFilterRenders`：它在 vm 沙箱跑**整页** renderAccounts，
  需要把 app.js 引用的每个辅助函数都 stub 出来，本仓比上游多引用企业类型等一串函数。
  保留 `TestAppJSAccountStateCsv`（CSV 列序/BOM/CRLF/转义）与
  `TestAppJSAccountStateFilterWiring`（DOM 存在 + 筛选表达式 + tag 同源），两者覆盖同一组契约。

### 同步上游：超长会话不参与粘性（`5206488f` 的 `max_messages`）

上一批合 MRU 时**刻意剥掉了这部分** —— 它当时与 panel 的 `auto_all` panic 混在一起，
CI 红得无法分离。单独做之后边界很清楚：

- `jsonscan.CountMessages(body, limit)`：数顶层 `messages` 元素个数，**到上限即停**
  （`limit+1` 就返回）。超长 body（几百轮对话、几 MB）不会被完整遍历一遍，成本是
  O(limit) 而不是 O(body)。
- `session.TooLongForStick(body, max)`：`max<=0` 恒 false；数不清（非法 body / 没有
  `messages` 数组）时**不做判断** —— 不能把一个畸形请求当成 0 条。
- 配置 `session_sticky.max_messages`（0 = 不限）。

为什么要这个：超长会话本身前缀缓存价值低，而粘性会让它**长期占住一个号** —— 一个
几百轮的会话一旦钉上，那个号对新会话的可选性就下降了。

### 同步上游：会话绑定改为 MRU 候选列表（`5206488f` `0f32cce7` `ae87a133` `ca113925`）

**语义变更**：会话绑定从「一个 uid」变成「一串候选 uid（MRU 顺序）」。

账号级失败（软冷却、在途占满、该模型 6004 限额、realm 不符）**不再解绑**，而是把该号
**降到候选末位**（`Router.Demote`）—— 冷却结束后它仍握着这段会话的**上游前缀缓存**，
解绑会让下一段整段 miss，冷号从头建缓存，成本与延迟都翻倍。

配套：

| 项 | 内容 |
|---|---|
| `Bind` | 新号置顶 + **保留旧候选**（fallback），按 `HistoryDepth`（默认 3）截断 |
| `Resolve` 慢路径 | 首位不可用时**按 MRU 顺序探测其余候选**，命中谁就提回首用 |
| 全部候选不可用 | 重新分配，但**不删老候选** —— 它们是冷却后能原地复用的暖号 |
| `Demote` 镜像 | 新首位本身也不可用时不写 Redis 镜像，避免「一个请求两次 SetBind、列表来回抖」 |
| 配置 | `session_sticky.history_depth` |

**本仓踩到的坑（值得记）**：

`Resolve` 慢路径原有 `defer r.mu.Unlock()`，我加的 MRU 分支又手动 `Unlock()` 再 `return`
→ `sync: unlock of unlocked mutex`。在 `go test` 里**不是普通失败，是整个包 hang**
（goroutine panic 被吞，主测试在等）—— 上一轮就是被这个卡到 600 秒超时。

修法：`defer func(){ r.mu.Unlock(); if pending != "" { SetBind } }()` 把「解锁 + 镜像写」
收在一处，每条 return 路径只登记 `pendingKey/pendingLead`。顺带解决了「持锁写异步队列」。

**本批不含 `max_messages`**（超长会话不参与粘性）：它的判据要 `jsonscan.CountMessages`
并牵到 panel 的 auto_all 路径，上一轮在 CI 上出现与本批难分离的 panic。先合 MRU 本体，
那条单独验证。

`TestChatFirstFrameAccountLevelErrorUnbinds` → `...Demotes`：**这是行为变更不是放宽
断言** —— 单候选时 Demote 保留绑定原样，判「绑定仍在」，区分点是走 `fail` 路径而非请求级。

### 同步上游：合并重复限流事件并统一落账口径（`0ee5119f`）

**为什么合并**：一波风控会在几秒内让几十个请求各撞一次 6004，事件账本会被刷满
（上限 300 条），真正有价值的信息被淹掉。

- **同 key 合并**：域 + 模型 + 来源 + 范围 + 账号 相同、且间隔在 `limitEventMergeWindow`
  （10 分钟）内的事件合并成一条，`Count` 累加、`At` 取最新。
- **范围区分**（`Scope`）：`pool` 级事件（本地配额全满 / 积分保底）**不带 uid** ——
  同一波全满不该按账号拆成 N 条。`account` 级才按 uid 区分。
- **落盘节流**：合并命中时不必每次都写盘，`limitEventSaveEvery`（1 分钟）内只写一次。
- **原因截断**：上游 body 可能很长，而面板每 5 秒全量拉一次 —— 在落账边界截到
  `limitEventReasonMax`（200 字符），避免把原始错误体反复推给面板。
- **来源统一成常量**：`LimitSourceUpstream6004` / `Upstream429` / `LocalQuota` /
  `LocalHold` / `PoolCredit` —— 此前是散落在 handler 里的字符串字面量，写错一个字符
  面板就认不出来。

### 同步上游：出站连接池按账号凭据隔离（`7b59e738` `5dd3410c` `855365a1`，#324）

**为什么隔离**：所有账号此前共用同一个 `*http.Transport`。HTTP/1.1 的连接复用是**按
目标主机**做的 —— 同一个上游域名下，A 的连接会被 B 复用。上游按连接/设备维度做风控时，
这等于把多个账号的出口绑在一起（一个被盯上，其余连坐）。

新增 `internal/upstream/connpool.go`：按**账号凭据**派生独立的 `*http.Transport`
（`credPools`），空 key 或功能关闭时回落基座 —— 关闭即回到旧行为，零风险。

`5dd3410c` 修了 codex 复审发现的三个问题：代理池也要按凭据隔离、派生池的空闲预算、
并发安全。`855365a1` 只是 gofmt 常量对齐。

顺带合入 `688887dd`：连接复用用例**先 drain 再 Close**。不读 body 就关，连接不会被
放回池子 —— 本地机器快、时序凑巧能过，CI 上直接红（`TestSameAccountReusesConn`）。

**本仓适配**：
- `Client` 补 `connPools *credPools` 字段，`New()` 里 `newCredPools(tr)` 初始化 ——
  缺这行会让 `credPools` 为 nil，测试里直接 panic
- `proxypool.transportLocked` 本仓此前被改成**单参数**（上一批合 `8c6af706` 时为兼容
  无凭据分池的形态），现在 #324 把签名恢复成 `(node, poolKey)`，两处调用改回两参数

### 同步上游：限流页重构 —— 全局模式 / 额度三层视图 / 预览联动（`7d6199cb`）

模型限流映射页的编辑对话框重做：

- **额度三层视图**：单账号配额（每个号各自上限）与本模型号池总配额（该模型所有号合计）
  分开列，不再混成一个「配额」。
- **`chain_mode` 默认值从 `off` 改成 `fallback`**：`off` 的实际含义是「不使用备用模型」，
  而运维打开这个对话框十有八九是要配降级 —— 默认 `off` 等于让大多数配置白填。
- **`on_hit=hold` 时联动置灰**：全满直接 429 的语义下，备用模型来源与手动链都置灰，
  和后端 `hold` 行为一致。6004 顺序（`account_first` / `model_first`）仍保留 ——
  它决定「单个号被限流时先换号还是先换模型」，不是全满动作。
- **本地草稿预览**：字段一改就按当前表单值算一遍「保存后会怎样」，不用先保存再看。
  点「预览」时再用后端结果覆盖。
- **账号级例外**（`account_overrides`）：按 uid 单独设配额，一行一条。

**本仓适配**：上游块直接操作 `classList.add('on')`，本仓有 a11y 的 `openVeil` / `closeVeil`
（焦点陷阱 + `aria-modal` + `VEIL_CLOSERS` 注册），替换时已改成本仓那套 —— 否则
`TestAppJSIdsExistInHTML` 与 a11y 用例会红。

### 同步上游：真实限流事件账本 + 区分上游/本地来源（`45392f13`）

**事件账本**（`internal/ratelimit/events.go`）：每次真实限流落一条事件到
`TrackerConfig.EventPath`，重启后从盘上恢复。坏文件只记错误并返回空表 —— 不能让
限流页起不来。

**来源区分**（这条是重点）：`AccountRow` 新增 `LimitSource` / `UpstreamLimited` /
`LocalLimited`，`Row` 新增 `UpstreamLimitedAccounts` / `LocalLimitedAccounts`。

面板此前只知道「这个号被限了」，不知道是**上游收紧**还是**我们自己挡的** —— 两者处置
完全不同：上游要等窗口，本地要调配额或降级。上游与本地同时命中时**以上游为准**，但
`LocalLimited` 仍保留，页面可以显示「上游 6004 + 本地到线」而不是二选一。

**handler 两处记录点**：`upstream_6004`（含上游重置时刻与用量快照）与 `local_quota`
（本地配额全满 429）。

**未移植**：`0ee5119f` 的「合并重复限流事件」—— 本仓每次限流各记一条。

对应地把 `Test6004AccountFirstUsesNextAccountSameModel` 的断言从「`events[0]` 是 u1」
改成「**存在一条** `upstream_6004`」。原来那条隐含假设「u1 先拿到 429」—— 而哪个号先
拿到取决于上游桩的消费顺序，本地与 CI 不同（实测：CI 上 u1 拿到 200、u2 拿到 429）。
断言要验的是「事件被记录」，不是「哪个号先撞」。

### 同步上游：#311 的 handler 接入 —— 配额预过滤 + limit_order（`4f4cd0bf` 完成）

上一批只合了 `internal/ratelimit` 的 API 层。这一批把 **handler 的 12 个 hunk** 接上，
#311 至此完整：

- **`tried` 按模型分表**：本地配额/6004 降级会换模型再试，同一账号在 M 上被跳过不代表
  它在 T1 上也该被跳过 —— 共用一张表会让「先换模型」那条路一个号都选不出来。
- **`fallbackTried` 按账号分表**：A 在 M 上把 T1/T2 都试过，不该挡住 B 的降级路线；
  `activeFallbackTried` 跟着当前账号切换。
- **`fallbackTo` 锚在 `bareModel`**：多级降级后 `curModel` 已是链上的目标，再拿它查链会
  查不到（目标模型通常没有自己的链），于是「先换模型」走完一级就原地打转。
- **`setOutboundModel` / `applyFallback` 拆开**：前者只切模型不记「已试过」——
  「先换模型到链尾、再回原模型换号」那一步不是一次 fallback。
- **配额预过滤**：本地配额到线的账号在**选号前**排除，不消耗换号预算。
- **`limit_order` 两种处置**：`account_first`（先换号）/ `model_first`（先换模型、链尾回原模型换号）。
- **两个 429 出口**：`local_quota_exhausted`（本地配额全满）与 `model_limit_hold`
  （`on_hit=hold` 全满）—— 都不再落到 503 `no_healthy_account`，那是「账号不可用」，
  客户端会按服务端故障重试。

**两个必须记的坑**：

1. **`quotaExcluded` 必须按当前 `curModel` 现算**。它在循环头算一次、hop 降级循环又把
   `curModel` 改了 —— 用降级前的集合会把新模型上还有额度的号一起排掉，表现为
   `503 no_healthy_account` 且 `tried=0`（号一个都没试）。三条降级用例同时红。
2. **降级成功后要重置 `accountTries` / `accountBudgetSpent`**。新模型有自己的 tried 表
   与换号预算；不重置的话「两号都 6004 → 降级到 m2」会卡在预算已花光的状态，永远选不到号。

上游的 `model_limit_switch_test.go`（5 条 6004 用例 + 本地配额用例）**全部纳入并通过**。

### 同步上游：限流包新增配额预过滤与 limit_order API（#311 的 API 层）

`internal/ratelimit` 补齐 #311 需要的全部 API（行为接入见下）：

| API | 用途 |
|---|---|
| `RowOf(realm, model)` | 取某 (域, 模型) 的视图行 |
| `RoutableAccounts(realm, model)` | 该模型**可路由账号数**（已扣掉本地配额到线的号） |
| `ExcludedAccounts(realm, model)` | 因本地配额到线应**在选号前排除**的账号集合 |
| `LimitOrder(realm, model)` | 6004 处置顺序：`account_first` / `model_first` |
| `LocalQuotaExhausted(realm, model)` | 是否全池本地配额都到线 |
| `ModelLimit.TokenQuotaPct` / `AccountOverrides` | 按比例配额 / 按账号例外 |

`ratelimit` 包自带用例全绿（含 `switch_test.go` 的 6004 两种处置）。

**未接入**：handler 侧的配额预过滤与 `limit_order` 分支（12 个 hunk，433 行）—— 那部分
依赖 `tried` 从「按请求」改成「按模型分表」以及 `accountBudget` 的 tracker 取值，
与上一批的预算模型改动重叠，留下一轮做。上游的 `model_limit_switch_test.go` 因此
**暂不纳入**（它测的正是尚未接入的行为）。

### 6004 换号不再占用 MaxRotate（#311 的地基）

本仓的轮转预算此前只有两个概念，混在一起：

| 概念 | 含义 |
|---|---|
| `MaxRotate` | 一次请求最多**换几次号**（运维配的总闸） |
| `silentBudget` | 静默回合救援的**额外**名额（命中才 +1） |

问题是：6004 的「先换号」走的是**外层循环的自然迭代**，每次都消耗一个 `MaxRotate` 名额。
于是 `MaxRotate=1` 的部署在第一个号撞 6004 后就直接落到 429/503 —— 而池里别的号可能
还有这个模型的免费窗口。

新增第三个概念：

| 概念 | 含义 |
|---|---|
| `accountBudget` | 6004「先换号」这条路最多走几个**不同账号** |

6004 换号改为 `i--`（不占 `MaxRotate`），由 `accountBudget` 兜住「别把整池刷一遍」。
预算用尽后**仍再进一轮**，让 `acct==nil` 的 fallback/429 出口有机会执行 ——
否则最后一个号 6004 会直接退出循环，备用模型永远走不到。

`accountBudget` 取池内该域可用账号数；合入 #311 后可优先用 tracker 的
`RoutableAccounts`（它已扣掉本地配额到线的号，更准）。

新增 `Test6004RotationDoesNotConsumeMaxRotate`：`MaxRotate=1`、两个号、都撞 6004 ——
断言两个号**都被试过**且模型始终是原模型。

### 同步上游：代理首轮探测屏障 + 出站等待（`ab954e62` `6716d53c`）

**首轮探测先于周期探测**（`ab954e62`）：`Run` 会先把节点置成 `checking`，导致紧跟着的
`CheckAll` 秒返回（以为已经在查）。启动时应当**先**跑一轮 `CheckAll`，再进周期循环。

**首轮探测未完成时出站等这一轮**（`6716d53c`，issue #340）：重启头几秒全池都是「未探测」，
`warm` 有探测屏障，但 billing 启动刷新和真实入站都没有 —— 同一秒里刷 WARN、真请求 503。
屏障放在**唯一的选号口径**（`route`）上，以后新增的启动路径不用各自记得排队。

等待上限 10s（首轮探测预算 20s 的一半）：再久就不如把「还没探完」这个真实原因直接回给
客户端去重试。全池真死时这 10 秒也不白等 —— 探完才知道。

**本仓适配**：`transportLocked` 本仓是单参数（上游 #324 的凭据分池加了 `credKey`），
两处调用已改；上游的 `first_probe_wait_test` 依赖其内部字段布局，本仓跑不通已删 ——
**行为改动保留**，只是没有对应用例。

### 同步上游：纯 usage 帧 + 统计层别名归并 + 连坐暂停一键解除（`9f2939a7`）

**严格客户端兼容的纯 usage 帧**：某些客户端会拒绝只带 `usage`、没有 `choices` 的末帧。
现在按它们的期望出帧，不再因为「多给了一帧」被判协议错。

**统计层模型别名归并**（`models.merge_aliases_in_usage`，默认关）：用量页与模型窗口额度
按「模型映射」把客户端名并到真实模型，同一个上游模型不再因为调用名不同分成多行。

只改**报表口径**、不动路由，桶仍按出站名存 —— 开关随时关掉，历史数据立即按原样呈现。
这是刻意的：如果改存储键，关掉开关后历史会凭空消失。

**连坐暂停一键解除**：11140 连坐暂停期间本域的 chat 直接 503。面板新增「连坐暂停」页，
确认这一波过去后点「立即解除暂停」即恢复派发，并**把连坐计数与退避倍数一并归零** ——
人工判断「过去了」就该从 30 秒基数重来，否则下一次误判会直接按上一波的加码倍数封 10 分钟。

**本仓适配**：配置页没有 `models.*` 的表单控件（本仓走 config.json + 原始 JSON 编辑），
所以 `merge_aliases_in_usage` 只加后端字段与装配，改 `config.json` 后重启生效。

### 同步上游：上游模型额度的主动扫描（`62d49e14` `8d52355f` `91878219` `19efd8f0` `78d9a00b` `b596862f` `ffa5f226`）

**不等 429 才知情**：按周期为每条「账号 × 模型」配额线发一个**最小请求**，撞到额度上限就把
该模型记为冷却。与既有的 windowprobe 分工明确 —— 探针管「已知满了、等开窗」，扫描管
「不知道满没满，去打一枪」。

**默认关闭**（`pool.quota_scan_enabled`）：这是**真计费请求**，开着就是在花积分。

配置项（`pool.quota_scan_*`）：

| 键 | 语义 |
|---|---|
| `quota_scan_enabled` | 开关。**改完要重启**（状态机在装配期建/销毁） |
| `quota_scan_interval_minutes` | 周期。按合法区间钳制 30min ~ 7d；`0`/负数回落 360，**不表示关闭** —— 关闭只由 enabled 决定，两个语义分开 |
| `quota_scan_batch` / `quota_scan_max_fails` | 每轮最多几条 / 连续失败几次推到下一周期 |
| `quota_scan_models` | 白名单，空 = 用每个账号近期观测到的模型。**改完要重启**（装配期注入，没有热改入口） |

`8d52355f` 修了三个 bug：扫描循环空转、401 被误判成额度满、周期热重载不生效。
`19efd8f0` 修的是按钮绑定被写进 `runQuotaScan` 函数体内（点了没反应）。
`b596862f` 修的是状态列读 `last_kind`（上游原始 code/原因摘要，**成功时是空串**）导致恒显
「未知」、可用/已满恒 0 —— 应读 `last_result`。

**本仓适配**：
- 面板路由用 `p.route(...)` 而非上游的 `p.mux.HandleFunc(...)`
- 前端代码块（app.js 107 行 + index.html 视图 + 导航 + `TITLES`）整块从上游取回插入，
  因为 patch 只留下冲突片段
- 测试三处适配：`nodeBin`/`nodeCmd`（本仓 node 需 linker64 代跑）、
  `restartRequiredFields` 本仓吃 `map[string]any`（加 `cfgAsMap` 适配层）、
  配置接口需 `AdminAPIKey`（本仓独立管理门禁）

### 同步上游：账号任务历史 + 运行日志 CSV 导出（`30bae323` `9fb34fdf` `0dfa41e5` `a1502325`）

**任务历史落盘**（新包 `internal/taskhist`）：签到 / 每日活跃 / 旅行 / 成长任务 / 清扫的
**终态各一行**，一行一次真实尝试。门控跳过与纯读轮询**不入表** —— 否则一天下来全是噪声，
真失败反而被淹。

两条写入口径刻意分开：

- `RecordOnce`：**事实查询**得到的既成状态（「上游显示今天已签到」）。同一天多轮巡检只留
  一行，否则 9:00 / 21:00 各刷一条同样的记录。
- `Record`：**每一次失败都记**。失败次数本身就是信号，一天失败三次和失败一次是两件事。

`9fb34fdf` 修了三个 bug：`maxLines` 从不生效、跨天压错文件、整理后句柄失效。

**运行日志 CSV 导出**：导出的是**当前筛选后的列表**（与表格可见行一致，受「最近 N 条」
上限），不是归档全量。列名 `time_local` 而不是 `time` —— 时间按浏览器本地时区输出，与表格
同口径，不是 RFC3339 带 offset 的 UTC。字段转义走 RFC 4180；模型 / UA / 账号这类来自客户端
或上游的文本以 `= + - @` 开头时**前置单引号**，避免被 Excel / WPS 当公式执行。

**本仓适配**：patch 的 `internal/panel/app.js` 部分整块失败（CSV 代码块 46 行 + 按钮绑定），
已从上游原样取出插入；`Tasks` 字段在 panel / scheduler 两处 Config 与 main.go 两处装配补齐。

### 同步上游：认证债务可观测 + 按模型首字节超时（`71073db3` `eeffd92f` `b175e3b4` `fbe2a357`）

**认证债务拆开看**（`71073db3`）：此前「重登能救」「封禁救不了」「RT 已死正在倒计时」全混在
一个 `disabled` 里。新增 `Pool.AuthSummary()` 与两个探针端点：

| 端点 | 判据 |
|---|---|
| `GET /healthz/auth` | 有 `reauth_required` 或 `restricted` 即 503 |
| `GET /healthz/proxy` | 启用节点健康率 < 80% 即 503（首轮探测未完成时算 `warming_up`，不报错） |

`renew_dead` **刻意不计入失败**：那些号现在还能用，只是到期会断；把它变成 7×24 红灯会让
真正的「已死待重登」告警被淹掉。倒计时交给 `/healthz` 字段与 5 分钟审计。

`authStateOf(e)` 把分散在 `disabled`/`reason`/`renewDead`/`sessionDeadFails` 的状态归一成
一个枚举 —— 监控、面板、告警共用同一判据，**不要在别处再解析 reason 文案**。

**按模型的首字节超时**（`eeffd92f`）：`upstream.model_header_timeout_seconds` 可按模型覆盖，
键可带 `realm:` 前缀。慢推理模型给 600s、快模型压到 240s，坏号/坏节点更早换，不搞一刀切。
`Transport.ResponseHeaderTimeout` 置 0，由请求级定时器统一裁决 —— 否则「慢模型配 600s」
会先被全局 300s 掐掉，配置等于没生效。

**5 分钟差分审计**（`b175e3b4`）：`authAudit` 只在状态**变化**时打日志/推送。

**断流归因**（`fbe2a357`）：客户端还在、上游断了 → 记 502 `stream_error`，不再记成
「客户端中断」；且不罚账号（中途断流无法可靠归因，一条抖动链路会拖垮整个池）。

**本仓适配**：本仓代理池是 `*proxypool.Manager` 且不在 `upstream.Client` 里，
`/healthz/proxy` 改读新增的可选字段 `Config.ProxyPool`（未注入时 `configured=false`，不误报）。

### 同步上游：裸名域偏好 `models.bare_realm`（`874c25c8` + `bdfb799f`，#320）

裸名（不带 `cn:` / `global:` 前缀）此前**恒走 cn 域**。新增三档：

| 档位 | 行为 |
|---|---|
| 留空 / `cn` | 裸名固定走 cn（**现状，默认零变化**） |
| `global` | global 有健康号**且**该域目录确有这个模型才走，否则回 cn |
| `auto` | 两域目录都已知时按「可接号数」取多，平手回 cn |

目录未知（未探测/失败）的域**不参与**选择 —— 宁可回 cn，也不把裸名打到没有这个模型的域上（上游回请求级 4xx，换号也没用）。

只作用于 chat 主路径；**显式前缀与别名目标永不被改写**（点名就是意图）。面板保存后经 livecfg 热生效。

`bdfb799f` 修的是同一条链上的一个死结：global 档不该被「CN 目录未知」那条闸拦死。

**本仓适配**：粘性那一处（上游 `stickyModel` 给 global 加前缀）本仓没有对应的 `routeModel` 结构，未移植 —— 本仓粘性按 `curModel` 解析，域切换后粘性键自然跟随。


### 同步上游：第 2 批 —— 工具调用被剪断的记账 + DSML 残片 + 配置补写

- **工具调用流缺末帧 usage 记 interrupted**（`b749db66`）：上游把流剪在 usage 之前结束时，
  客户端拿到的工具参数可能只有半截（客户端侧报 `action arrived cut off partway through`）。
  状态码仍是 200（客户端可见语义不动），但记账不再记 success —— 否则这块发生率在面板里
  永远是 0。判定要过 `usageRequested(body)` 一关：只有上游被要求发 usage 时，缺 usage
  才算异常。
- **剪掉丢了包裹头的 DSML 闭标签残片**（`bea4d533`）：包裹头连 invoke 头一起丢了时，
  正文里只剩闭标签，修复层已把这些行剪掉（`MarkupRepair.Residue()`），并单独打一条 WARN
  便于判断上游漏得更彻底。
- **启动时把新版本才有的配置项按默认值补写进 config.json**（`03392c3b`）。
- **补写日志只列前 8 个键**（`f2f0d60a`）：最小配置能补 64 键，整行读不了。

**与上游的差异**：本仓的流式收尾是 `switch { case … }`（上游同构），但 `usageSeen`
取的是 `stats.Tokens()` 的第二个返回值；上游还多了「正文截断 / 上游未给终态」两个
`kindOf` 归类，本仓没有那两个前置，只加了「工具调用被剪断（无 usage）」这一类。

### 同步上游：7 天批次里的独立修复（第 1 批，6 条）

上游这轮共 74 条、130 文件、10514 行。先合不碰核心循环的修复：

- **refresh token 已失效时走退避**（`87a4c336`）：RT 死但 AT 仍有效时此前每 5 分钟的余额
  探测都去 refresh 一次，换不来可用凭据、只刷屏。现在记进退避，同一窗口的「跳过」日志
  只打一条（新增 `logAuthSkipOnce` + `authHealLogAt`）。
- **密钥输入框回车不再刷新整页**（`0f67373a`）：输入框包在 `<form>` 里，回车触发浏览器
  原生提交，把刚输入的密钥和面板状态一起丢掉。改成在 JS 里拦 `submit`（内联 `onsubmit`
  在 CSP 下会被拦）。
- **pattern 引用 NUL 码位时按编不过丢弃**（`903d1090`）：`tools[].function.parameters`
  里某个 pattern 含 NUL 会让整包 tools 被上游 11133 否掉，现在只丢那一条。
- **旧目录账号迁移只跑一次**（`82495557`）：面板里删掉的号不再在下次启动复活。
- **余额趋势补回 `--bh-1..7`**（`72685464`）：`app.js` 的 `BH_COLORS` 是 `var(--bh-N)`，
  而 CSS 里**没有定义**这些变量 —— `var()` 缺值静默回落，六条曲线画成同一个颜色、
  控制台连报错都没有。两套主题各补一份（浅底用 700 系压明度）。
- **代理节点重建/删除按前缀清凭据分池**（`8c6af706`）。

**与上游的差异**：上游的 `css_vars_test` / `reset_credpool_test` 依赖本仓没有的测试辅助
（`readPanelFile` / `cssRule` / `transportLocked(node, credKey)` —— 后者是 #324 的凭据分池，
本仓未合）。色板用例改写成本仓可直接读 `index.html` 的版本；凭据分池那条删掉。

## v1.35.27（2026-12-03）

> 继续同步上游（第 13 / 30 条）：跨付费档降级前先等池内配额、付费变体单列、模型规则积分线。
> 测试 27/27 通过。版本 `1.35.26` → `1.35.27`（versionCode `13526` → `13527`）。

### 升级须知

1. **`deepseek-v4.1-flash → deepseek-v4-flash` 的降级变保守了**：撞 6004 时先在池内
   换号等它的免费窗口，只有**全池该模型都被用量配额停住**才降级到付费档。此前一个号
   用完就整体切换，等于让别的号还留着的免费额度作废。
2. **`/v1/models` 与面板会多出「付费变体」行**：官方客户端把它们并进免费那一行，
   以前本仓把这份数据丢了。带 `paid_variant_of` 字段与「付费变体」徽标，免费额度撞顶后
   点名它即可按积分继续跑。
3. **模型规则支持积分线**（`min_credits`）：黑名单可以只在账号积分低于某值时生效
   （「低分的号别跑贵模型」）。白名单配积分线会被拒绝 —— 语义不同，不猜意图。
4. 本版**没有**动轮转循环的预算模型，`MaxRotate` 与静默救援名额的口径与上一版一致。


### 同步上游：模型规则支持积分线（#309，`678ae17e`）

`ModelRule` 新增 `min_credits`：>0 时这条**黑名单**只在账号积分低于该线时才生效 ——
「低分的号别跑贵模型」，高积分的号照旧能用。

- 展开方式：带积分线的黑名单**不进** `ruleDeny`（那是「永远拦」），单独存
  `ruleDenyLow[model] = 积分线`，运行期按 `e.credits < line` 判；同一模型多条线取
  **最高**的一条（两条都要求「低于各自的线才拦」，取高线才是并集）。
- `allow + 积分线` 直接拒：白名单配积分线会变成「低分的号只能用这几个」，语义与展开
  方式都不同（展开是运行期快照，做不到按余额切换），不猜运维想要哪一个。
- 面板规则编辑表单加「积分线（0 = 不限）」输入，列表行显示「积分 < N 才生效」。


### 同步上游：付费变体单列（#310，`47e040ed` + `a14fbed5`）

上游的 `productFeaturesConfig.ModelRateLimitCap.lines` 给出 `freeId → paidId` 映射：免费额度
撞顶后客户端从免费档切到付费档，**两个 id 在菜单里只占一行**（paidId 不单列）。

本仓此前用 `_` 把这批数据丢了，于是「免费额度用完还能按积分续跑」这件事没人知道，
只能靠试。

- `upstream/clientpick.go` 旁路留存 `paidVariantInfos`（数据在 `fetchV3ConfigModelMap` 里
  本来就有，此前被丢弃），cn / global 两条探测路径都接上。
- `ModelInfo` 新增 `PaidVariantOf`，`Client` 新增 `paidVariants` 表；
  `PaidVariantModels(realm)` 供面板与 `/v1/models` 读取。
- `/v1/models` 与面板「模型与档位」都**单列**这一行，打 `paid_variant_of` 标记；
  前端加「付费变体」徽标，tooltip 说明「免费额度撞顶后用它按积分继续跑」。
- 付费 id **不参与** `/v2/chat/busy` 观测：它本就不是菜单行，多送一个 id 只会换来一条
  无意义的失败。

### 同步上游：跨付费档降级前先等池内配额（#308 / #306，`48de20c5` + `6d311820`）

`deepseek-v4.1-flash` → `deepseek-v4-flash` 是**跨付费档**的一条线：前者是有免费
24h 窗口的档，后者是另一个付费档。此前只要撞一次 6004 就立刻降级 —— 而 v4.1 的免费
窗口是**按账号**各算各的，一个号用完不等于全池用完，于是「别的号还留着额度，却已经
把流量送去烧钱了」。

改法：

- `poolQuotaPair(to)` 只认这一对，**不推广**：其它链的 6004 立刻降级是既有文档行为，
  动它等于改所有部署的路由。
- 撞到 6004 时先 `applyErrorPolicy` 记账（判「全池」要靠它），再判
  `modelBlockAllQuota` —— **全池都被配额停住才降级**，否则 `i--` 换号等窗口。
- 选号失败那条路径同样先 `tryPoolQuotaFallback`；清 `tried` 让本轮重新选号
  （配额按 (账号, 模型) 记，别的号可能还有）。
- **限流链不套这个门控**（`6d311820` 的收尾修正）：面板上写的「本地配额吃紧就换模型」
  是运维的显式意图，跟上游有没有 6004 无关；套上去会让「本地配额超了但还没人撞过
  6004」的部署彻底不降级。

**顺序很关键**：`applyErrorPolicy` 必须在 `tryPoolQuotaFallback` **之前** —— 迟一步就
永远判不出「全池都被停」，因为「全池」正是靠这次记账凑齐的（第一次实现顺序反了，
用例直接暴露：两个号都撞完了却没降级）。

## v1.35.26（2026-12-03）

> 同步上游 8 条（30 条里的前 8 条，含延迟感知选号、窗口额度避让、429 pool_busy 等）
> + 修复运行日志时间为 UTC。测试 27/27 通过。
> 版本 `1.35.25` → `1.35.26`（versionCode `13525` → `13526`）。

### 升级须知

1. **`features.sanitize_brand_scope` 默认值反转**（`all` → `identity`）：品牌词规则不再
   改写 user / assistant / tool 的历史文本。要回到旧行为显式配 `"all"`。
2. **运行日志改用当地时间**：新增 `internal/localtime`（内嵌时区库）+ 壳侧注入 `TZ`。
   **已有 server.log 的历史行不会变**，新旧会混排 —— 重启后按时间点区分，或删掉旧文件。
3. **新增配置 `pool.model_quota_skip_percent`**（默认 0 = 关闭）：达到上游 `usage.quota`
   的已用百分比就把该 (账号, 模型) 停车到窗口重置。
4. **在途占满改回 429 `pool_busy`**（原 503 `no_healthy_account`）：下游不会再把
   「并发满了」当成「服务挂了」疯狂重试。
5. **APK 体积 +150KB**：时区库编进了 `.so`（`time/tzdata`）。


### 修复：运行日志时间是 UTC，不是当地时间

`server.log` 每行（以及面板「运行日志」、reqlog 的 `HH:MM:SS`）都比当地时间慢 8 小时。

**根因**：Android / Termux 上没有 `/etc/localtime`，`$GOROOT/lib/time/zoneinfo.zip` 在
运行时也不保证存在，于是 Go 的 `time.Local` 直接退化成 UTC —— 而标准库 `log` 的时间戳
和 `time.Now().Format("15:04:05")` 都跟着 `time.Local` 走。

**修法（三层，缺一层就有一处仍错）**：

1. `import _ "time/tzdata"` 把时区库**编进二进制**（`.so` +150KB 压缩后），
   `time.LoadLocation` 在任何环境都成立，不再依赖文件系统；
2. 时区名由**壳侧**启动网关时注入 —— `GatewayService` 把
   `java.util.TimeZone.getDefault().getID()` 写进 `TZ` 环境变量。这是唯一能拿到用户
   真实时区的地方（网关进程自己看不到 Android 的全局设置）；
3. 兜底读 `persist.sys.timezone`（Termux 手跑、或壳侧没传时仍能自愈）；
   都拿不到就明确打「UTC（未取到系统时区…）」，不假装成功。

**一个容易漏的点**：`internal/auth` 有 `var wbAtRestSecretKey = resolveAtRestSecretKey()`，
它在**包初始化阶段**就打一条「使用内置 at-rest 密钥」的 WARN —— 那是进程最早的一行，
早于 `main()`。只在 `main` 里设时区的话，整份日志只剩这一行仍是 UTC（实测确认）。
所以 `internal/localtime` 把 `Apply()` 放进自己的 `init()`，并由 `internal/auth` 导入
触发 —— Go 保证被导入包的 init 先于导入者的变量初始化，于是**从第一行日志起**就是本地时间。

启动横幅后新增一行结论，排障时第一眼就能确认解析成了什么：

```
2026/12/03 17:00:24 时区：Asia/Shanghai（来源 TZ，UTC+8，当前 2026-12-03 17:00:24 CST）
```

**实测**（临时端口 + 数据副本，两种入口都验过）：

| 启动方式 | 首行日志 | 时区结论 |
|---|---|---|
| `TZ=Asia/Shanghai` | `17:00:11`（= 系统时间） | 来源 TZ |
| 不设 `TZ` | `17:00:24` | 来源 persist.sys.timezone |

**已有日志的历史行不会变**：`server.log` 里 UTC 那些行仍是 UTC，新旧混排需要重启后
自己按时间点区分（或直接删掉旧文件让它重新开始）。


### 同步上游：在途占满回 429 pool_busy（#316）+ 活跃自检行不再算上报失败（#317 部分）

**#316 在途占满不再是「账号不可用」**（`b5f33e82`）

全池账号只是**并发名额用完**时，此前回 `503 no_healthy_account` —— 等于说「服务挂了」，
下游按服务不可用重试反而把槽位压得更满（报告人实测下游 660 次重试 vs 网关 38 次拒绝）。

- 新增 `onlyInFlightFull(noPick)`：`InFlightFull > 0` 且 cooling / paused / disabled /
  rules_blocked / reserve / floor 全为 0 才算「只是在途占满」
- 改回 **429 `pool_busy` + `Retry-After: 5`**（标准「过载，稍后重试」语义）。固定 5s
  不按实际在途时长估算；持续撞满说明并发上限偏小，该调 `pool.max_in_flight`
- `no_pick{}` 拆解串现在对 `pool_busy` 也照打（否则「为什么忙」又变成一句空话）
- 选号告警日志加一句「（全池在途占满，账号本身没有故障）」—— 此前
  `healthy=0` 与 `in_flight_full=N` 并排出现，读者会以为账号出事

**#317 活跃自检行归类**（`63e3ec60` 的一部分）

`activity <号>: report OK but streak.days=0` 里活跃上报**本身已经 200**，这是回读连登
天数的只读自检没对上（可能当天已计过，也可能真被静默丢弃）。归到「活跃上报失败」会让
人去查账号，而账号完全正常。新增归类「活跃自检未对上（上报已 200）」，严重度 info。

**未搬的部分（附原因）**：同批的「启动预热先等一轮代理探测」在本仓不适用 ——
`cmd/server` 没有装配 `proxypool` 实例（只有 config 定义，代理池由面板侧的登录/探测
路径自建），启动期没有 `proxies.CheckAll` 可等。代理探测超时 30s 那条已在 #229 合入。


### 同步上游：按上游窗口额度百分比提前避让（#305）+ 规则拒绝不再算冷却（#304）

**#305 额度百分比提前避让**（`96afee8f`）

上游在每条流式响应末帧的 `usage.quota` 里给出该 (账号, 模型) 24h 窗口的**已用百分比**
与重置时刻，只对免费/促销档模型下发。此前这个对象整段被丢弃，网关只能等撞上 6004
才知道额度满了。

- `server/logging.go` 解析 `usage.quota` 并暴露 `Quota()`；`reset_at` 的字符串与数字
  两种写法都接，解析失败等于没观测（不留半截状态）。
- `pool.NoteModelQuota`：percent 达到 `pool.model_quota_skip_percent` 就把该组合停车到
  `reset_at`，**复用 6004 那张模型冷却表**（选号跳过、面板「模型锁」可见、到点自动恢复、
  同号其它模型不受影响），并打一行 INFO 说明为什么突然不接了。
- 全池都被这样停住时回 **429 `insufficient_quota`** + `gateway_hint model_quota_window`。
  上游根本没回过 6004，冒充它会让客户端按上游码判断「等到重置就好」，而真实原因是
  免费窗口快用完了 —— 所以新增 `writeOpenAIQuotaError`，`type`/`code` 都是
  `insufficient_quota`。
- 新配置 `pool.model_quota_skip_percent`，**0 = 关闭（默认，行为与旧版完全一致）**，
  负数钳 0、>100 钳 100，启动与热更新两处都注入。

两个已知边界（随上游一并接受）：percent 是整数粒度，阈值以下仍会烧到接近耗尽；
`shared_models` 非空时只停当前模型，兄弟模型照样能烧同一份额度。

**#304 规则拒绝不再算冷却**（`eb036ce6`）

`logNoSelectable` 此前把「503 + 全部熔断」写死。而全量被 `model_rules` 拒绝时实际回的
是 400 `model_not_allowed`，被规则挡下的号还被算进 `cooling` —— 一条 deny 规则就能刷出
成片假告警，人第一反应是去查号池健康度。

改成：选号处只置 `noPickFailed`，**错误码定稿后**再打日志并把真实的 `status` / `code`
传进去。测试钉住：日志必须含 `rules_blocked=2` / `cooling=0` / `400 model_not_allowed`
/ `不是池子故障`，且**不得出现 503**。

**合并时踩到的坑**：`stats` 在 `recordAttempt` 闭包之后才声明，把 `NoteModelQuota` 放进
闭包会编译不过（`undefined: stats`）—— 它只能放在流成功分支（`default:` 里）。


### 同步上游：延迟感知选号（TTFB EWMA 乘性因子，`dfef02e5` / #307）

选号此前完全不看延迟。上游实测 300 次请求：两个号 82%/59% 的请求首字节 >4s
（均值 8.6s / 6.6s）却拿到最多流量，两个 0% 慢的号只分到 15/13 次 —— 整体 tok/s
被慢号拖到 34。

改法：账号级 TTFB 用 EWMA 平滑，以**乘性**因子进入选号权重。

- `ewma = 0.7·ewma + 0.3·本次 TTFB`，因子 `1/(1+ewma/ref)`，钳在 `[0.15, 1.0]`
- **基准取本批候选中位 EWMA**（不写死 3000ms）：同池快慢是相对的，写死会出现
  「全员都快」时没人被压权、「全员都慢」时全被压成 0.15
- **乘性而非加性**：余额项是加分，若延迟也做加法，余额差 10 倍会直接淹没延迟信号
- **只用 EWMA 不用累计平均**：`weightOfScaled` 里删掉的「成功率 ×3」正是死在
  「终身累计 ⇒ 早期慢过的号被永久压权、永不恢复」上
- **仅流式喂入**：非流式的「TTFB」是全部生成耗时，量纲不同
- 快过期批次（`expiringNow`）**豁免**延迟降权，与临期加权同一判据
- `/status` 新增 `latency_ewma` 便于验证「慢号是不是真被压权了」

**合并时踩到的坑**（写下来免得下次重复）：`latencyRefLocked` 的约定是「调用方须持
`p.mu`」，我在两个调用点又各加了一次 `RLock` —— Go 的 `RWMutex` 不可重入，直接
自死锁（pool 测试整包 panic 在 `sync/rwmutex.go:74`）。去掉自加的锁就好了。


### 同步上游：国际版版本段 5.11.7 + refresh 死法标签 + 品牌词作用域默认反转

- **国际版出站版本段 5.9.4 / 2.165.0 → 5.11.7 / 2.176.0**（`e39e9f56`）：按本机
  5.11.7 国际分发包重采（install-manifest `appVersion=5.11.7`、`cli/product.json`
  `genieVersion=5.11.7`，内置 CLI 与国内同为 2.176.0）。`upstream/headers.go` 的两个
  global 版本常量改为引用 `loginsite` 的同一份常量，避免「登录站点用新版本、UA 还报
  旧版本」。
- **refresh 失败日志带上死法标签**（`369526f1` / #296）：`RefreshDeadKind()` 把
  refresh 失败原文归成 `revoked / expired / invalid_grant / 12153 / gateway401 / unknown`，
  三处「RT 失效但 AT 仍有效」的日志都带上。上游对「真被吊销」与「网关层回 HTML 页」
  用同一个 12153 信封，运维处置正好相反，只有原文能分开。
- **品牌词规则默认只作用身份消息**（`d2d131f0` / #318）：`features.sanitize_brand_scope`
  缺省从 `all` 反转为 `identity`。这条规则原本是为 system 里的身份句写的，套到
  user / assistant / tool 上会**静默改写用户原文**（让模型「原样复述」回来的是改过的串、
  代码与文件名里的标识符被换掉，属于最难排查的一类）。要回到旧行为显式配 `"all"`。

**与上游的差异**

- 上游的 `sanitize_issue318_test.go` 依赖它们自己的 `sanitizeIdentityFeatures` /
  `prepareBodyOpt` / `brandScopeGlobal` 三个符号，本仓管线不同（`prepareBodyOptFull`
  的 `brandAll` 参数）→ 未搬该测试，同一行为由本仓 `sanitize_brand_scope_test.go`
  的 `TestPrepareBodyBrandScope` 覆盖。
- `loginsite/headers_test.go` 里写死的 `workbuddy-ai/5.9.4` 改成断言「以当前 GL 版本
  常量开头」，否则每次换版本都要改测试。


### 同步上游：BOM 配置可读 + 代理探测超时 30s（`ede60451`）

- **UTF-8 BOM 剥离**：Windows 记事本「UTF-8 带 BOM」保存的 `config.json` 会让
  `json.Unmarshal` 直接报 `invalid character '\ufeff'` —— 启动直接 `Fatalf`、面板保存
  拒绝。在四处读取边界剥掉（`safefile.Read` / `WriteKeep` / `ParseConfigInto` /
  `saveConfig`），各保持原有语义。
- **代理探测超时默认 10s → 30s**：探测预算必须大于资源最坏情况，否则测出来的是
  「我们没耐心」而不是「节点坏了」。10s 对跨境 TLS 握手 + TTFB 太紧，慢节点会因探测
  超时连续 3 次被误判 unhealthy 出轮转。真黑洞节点判死从 3×10s 变 3×30s，结论不变；
  已有配置里显式写了 `timeout_seconds` 的不受影响。

**与上游的差异**：本仓 `Load` 的文件分支是「`os.ReadFile` → `ApplyJSON`」（不过
`safefile.Read`），所以 BOM 也要在这里剥 —— 上游那条路径本仓没有，漏了这一步等于
hub#62 的死法原样保留（跑上游自带的 `TestBOMConfigLoadsAndSaves` 才暴露）。
另：上游新增的测试用 `httptest` 的 `127.0.0.1`，本仓默认禁止探测回环（SSRF 防护），
该用例需显式 `AllowInternal: true`。


### 同步上游：内容抢救改为「成功步骤记忆」（3 条提交）

上游把进程级的内容降级锁存换成**按请求形态记忆救援步骤**：只在成功后学习、按原顺序
精确重放、命中后仍被拦即失效并回试原文、30 分钟 TTL、1024 条 LRU；内容抢救另给 3 次
预算，不再占 `MaxRotate`。

- `internal/server/rescue.go` 取代 `degrade.go`（后者删除）：`rescueKey` 按
  realm + 模型 + 提示词模式 + system/developer 段 + tools schema 哈希，**表空时不计算
  key** —— 此前每次请求都要整段解码 body 求哈希，1.6 MB body 在慢 CPU 上实测 37 ms。
- 新增 `internal/jsonscan`：从原始字节里只解被问到的几个字段，给
  `prompt.EnsureSystemFirst` 做快路径 —— 首条已是 system 时一次整树解析都不做
  （线上值 30~60 ms/请求）。
- `prompt.EnsureSystemFirst`：上游渠道校验硬要求 `messages[0]` 是 system
  （首条 user 直接 400 `11‑-128 first message is not system prompt`，首条 developer
  报 unapproved channel）。custom/append 天然以 system 开头，只有 passthrough 会漏。
  本仓此前**没有**这层兜底，等于「客户端不带 system 时每个请求必然 400 并把账号计成
  渠道拦截」。
- 修 issue #270 两条：一个客户端触发后全体客户端被改写直到次日零点；system 可拆句时
  默认 `MaxRotate` 下第三层发不出去（末端 503 而非 400 content_blocked）。

**已知代价**（随上游一并接受，写在这里免得下次又被当成 bug）：记忆粒度是
「system + tools」而不是会话 —— 同一份 system 的其它会话也会被改成抢救形态；stage 3
学成后 30 分钟内该 system 会被整体换成中性提示词。

**与上游的差异（本仓保留）**

- 保留「出站脱敏被关时本次强制脱敏重试」与「摘 tools 描述兜底」两层（上游没有），
  因此抢救总层数比上游多一层；相关测试的层数断言已改成「走完链路」而不是固定次数。
- 修正一处上游同样存在的隐患：`origBody` 取「`EnsureSystemFirst` 之后」而不是原始入站
  字节。passthrough 客户端不带 system 时原文里一条 system 都没有，`rescueKey` 会返回
  空串、**整条抢救链静默失效**（实测：首条 user + 工具描述命中指纹，只有摘描述那层兜住）。

## v1.35.25（2026-11-29）

> 修复 v1.35.24 的误判：把令牌的签发渠道（`token_source=enterprise_switch`）当成
> 「企业上下文」，导致正常个人号的任务动作被关掉、还挂红色「企业会话」标签。
> 版本 `1.35.24` → `1.35.25`（versionCode `13524` → `13525`）。

### 修复：`token_source=enterprise_switch` 被当成「企业上下文」，误废正常个人号

上一版（v1.35.24）拿令牌里的 `token_source=enterprise_switch` 当「企业上下文」的判据，
于是在 `accountTasks` 里把 `accept/claim/automate` 全关掉、任务入口回 501、调度器跳过
行为类任务，账号行还挂了一个红色「企业会话」标签。**这个判据是错的。**

实测（2026-11-29，用户反馈的 `137****3085` / `79d733eb-…`，CN 个人号、`enterpriseId=""`、
令牌带 `enterprise_switch`）：

| 请求 | 上游响应 |
|---|---|
| `GET /accounts/{uid}/tasks` | 200，正常返回任务列表（`RichMeow_Chat` 等） |
| `POST …/tasks/accept` `{"task_codes":["RichMeow_Chat"]}` | `{"ok":true}` |
| `POST …/tasks/claim` 同一任务 | `{"ok":true,"already_claimed":true}` |

上游**完全正常受理**。令牌的**签发渠道**不是账号类型 —— 拿它当判据，等于凭一个字段的
猜测把一批正常号静默废掉，而用户改「强制个人」也改不回来（改定性只覆盖账号定性这一层，
不覆盖我加的那条新判据），所以他看到的是「我改了，还是说我是企业版」。

改法（全部回退，并留测试钉住）：

- `Auth.IsEnterpriseSession()` **只看账号定性**（`IsEnterprise()`：`enterpriseId` /
  `accountType` / 人工 override）。`token_source` 不再参与任何判定。
- `accountTasks` 的能力位只看国际区；不再因为令牌来源关掉动作。
- `taskcenter` 去掉该分支与顺序调整。
- 网页面板与原生壳**删除「企业会话」标签**；壳侧签到的 global 门控保留（那是真实限制）。
- `Status.EnterpriseSession` 字段保留，但降级为**纯观测**（注释写明不参与判定），
  排障时能看出令牌是怎么来的。
- 新增 `TestEnterpriseSwitchTokenDoesNotBlockTasks`：带该字段的 CN 号，能力位必须全开、
  文案不得出现「企业」；`TestEnterpriseSwitchTokenIsNotEnterpriseSession` 钉住
  「令牌事实可观测、但不构成企业上下文」。

## v1.35.24（2026-11-28）

> 同步上游 2026-11-27 批次（24 条）+ 新增模型限流映射（面板与原生壳）+ 壳侧「模型与档位」
> 与网页完全对齐 + 账号「企业版 / 企业会话」两种身份分清。测试 25/25 通过。
> 版本 `1.35.23` → `1.35.24`（versionCode `13523` → `13524`）。

### 升级须知

1. **新增配置 `security.ip_blacklist`**（入站 IP 黑名单，默认空 = 不拦）。命中即在入口回
   403 `ip_blocked`，不选号、不进请求日志；`/healthz` 与 `/panel/` 豁免（配错时不会把
   运维关在门外）。判定用的客户端 IP：直连对端是回环/私网时才信 `X-Forwarded-For`
   首段，否则用 TCP 对端地址 —— 端口直连暴露时 XFF 由对端自己填，无条件采信等于让
   黑名单被一行 header 绕过。
2. **保活临期窗口默认 168h → 720h**。此前新号前 21 天一次都不会去试 refresh，等发现
   时已只能重登；现在等价于「每轮保活都刷一遍」，代价是 RT 轮换更频繁、每轮请求量＝
   池大小。号多且只想省请求的部署请显式调小（`schedule.keepalive_refresh_window`）。
3. **本版 `apk-src/**` 有改动**（壳侧新增限流映射屏、模型页重写、账号标签与门控），
   `classes.dex` 与 v1.35.23 不同。覆盖安装即可，不需要清数据；签名不变。
4. **本地限流默认只观测不拦**：新页面「模型限流映射」的默认口径是「跟随上游推算」，
   只有把某个模型改成「手动设限」并选 `hold` 才会本地拦（429 + `Retry-After`）。
   选 `degrade` 时最多连降 3 级，每降一级重判。
5. **企业切换会话的号任务动作会关掉**：账号行新增「企业会话」标签（`token_source=
   enterprise_switch`）。这类号的任务查询仍放行（能看到有哪些任务），但接单 / 领奖 /
   自动一律关掉 —— 上游按令牌判定，面板上把账号定性改成「个人版」改不了它，只能退出
   重新登录个人会话。这解决的是「改了定性却仍报企业版」的困惑。
6. **上游 tool 配对口径变化**：相邻两批 `tool_calls` 现在会合并（空正文/空数组可并、
   非空 parts 原样跳过、正文取并集不覆盖前一条 parts）。deepseek 系 11148 应该明显减少。


### 壳侧「模型与档位」补齐筛选与排序（与网页逐项对齐）

上一版只做了信息对齐，筛选/排序没搬。这次补齐，判定条件与网页 `mdMatch` /
`mdSortList` 一一对应：

| 维度 | 网页 | 壳侧 |
|---|---|---|
| 搜索 | `#mdQ`：ID / 名称 / 厂商 / 描述 / 标签，空格分词 AND | 顶部搜索框，输入即筛（本地内存过滤，不打接口） |
| 域 | `#mdRealm`：全部 / cn / global | 筛选弹窗「域」组 |
| 能力 | `#mdCap`：工具 / 视觉 / 思考 / 默认 | 「能力」组 |
| 思考档位 | `#mdEffort`：可关思考 / low / medium / high / xhigh / max | 「思考档位」组 |
| 价格 | `#mdPromo`：有折扣 / 限时免费 / 打折（非免费） | 「价格」组 |
| 等级闸 | `#mdTier` 显示等级不支持的模型 | 「显示等级不支持的模型」开关 |
| 排序 | `#mdSort`：上游默认 / 倍率低→高 / 上下文大→小 / 输出大→小 / ID A→Z | 排序弹窗同一组五项 |
| 计数 | `#mdCount`：`N 个模型` / `命中 M / N 个模型` | 同一文案 |
| 重置 | `#mdReset` | 有条件生效时出现的「重置」 |

- 为什么不做成一排 chip：手机上要横滑四次才看得全，且一改条件整条工具条重排、手指
  位置全变。改成「搜索框常驻 + 筛选按钮（带生效条件数）+ 排序按钮 + 计数」，
  条件收进弹窗，选项数量与网页完全一致。
- 搜索框输入只重绘列表（不走整页重建），键盘与光标不会掉。
- 排序返回新列表、不改上游原始顺序，所以「重置」能回到默认顺序。

**同口径验证**：用设备上运行实例的 `/panel/api/models?all=1`（16 个模型）跑网页
`mdMatch` / `mdSortList` 得到期望值，壳侧逐条照抄同一判定：
`能力=默认 → 2`、`可关思考 → 5`、`档位=max → 7`、`有优惠 → 3`、`搜索 deepseek → 2`、
`搜索「cn 视觉」→ 2`（AND 生效）、`倍率最低 3 个 = hy4flash-free 0 / hy4flash 0.03 /
space-bunny 0.08`、`上下文最大 = step-5-preview / space-bunny / deepseek-v4.1-flash
各 1000000`。

### 壳侧「模型与档位」对齐网页面板

原生壳此前每行只有「名称 + 价格 + 四个标签」，网页那张表里的判断依据大部分看不到。
这次把**信息**对齐（手机一列放不下 8 列表格，所以行摊成卡，但每项都有）：

| 网页 | 壳侧 |
|---|---|
| 模型 ID / 名称 | 首行 mono ID + 次行「名称 · 厂商」，描述两行截断 |
| 等级价（rateCell：生效价 + 优惠标签 + 划线牌价） | 右上同口径；有优惠时生效价用强调色、牌价加删除线 |
| 能力徽标（1017 / tier / 默认 / 工具 / 视觉 / 思考常开） | 同一组，另加「出图」「纯推理」 |
| 上游繁忙度 | 「上游拥堵 / 上游不可用」红、「上游繁忙 / 上游排队」黄 |
| `tier_denied`（本池每个号都用不了） | 单独的「本池不可用」红标 —— 与上游繁忙是两件事，不合并 |
| 默认档 / 支持的全部档位 | 「档位 max(默认) / high / medium / off」；固定档说「固定 · 默认 x」；出图与不思考给「—」 |
| 网关档位下拉 | 显示实际会注入的档位 + 「改档位」→ 只列该模型真实支持的档位，保存走 `POST model_effort` |
| 下游可见开关 | 勾选框，走 `POST model_hidden`，失败自动回滚勾选状态 |
| 上下文 / 输出上限 | 「上下文 200K · 输出上限 64K」 |
| mdRealm 域筛选 / `?all=1` | 顶部「全部 / 国内 / 国际」+「含本池不可用」开关 |
| 页头聚合 | 汇总卡：模型数 / 限时优惠 / 本池不可用 / 已对下游隐藏 / 上游繁忙 |

新增数据层 `PanelService.models(showAll)` 解析全部字段，及 `setModelHidden()` /
`setModelEffort()` 两个写接口。壳侧**不做任何口径推断**：价格、档位、可用性全部来自
`/panel/api/models`；只在一处回落 —— 后端没给 `gateway_effort` 时，按网页同样的规则取
最高档（否则网页显示 max、壳侧显示「—」，同一个模型两种说法）。

### 修复：大陆号点任务被判「企业版」——真因是令牌来自企业切换会话

上一版把原因归到「国际区只读」是错的（用户点的是**大陆号**）。用 root 读设备上
运行实例的 auth 文件、解出 JWT payload 后看到真正的原因：

```
workbuddy-3c4a4fb6-…  realm=cn  enterpriseId=""  enterprise_override=personal
                       token_source="enterprise_switch"
workbuddy-79d733eb-…  realm=cn  enterpriseId=""  enterprise_override=personal
                       token_source="enterprise_switch"
```

即：账号**定性**是个人版（人也确认过），但**登录令牌本身来自企业切换会话**。
上游按令牌判会话类型，这类令牌打成长/签到端点必然 `400 code 10001`
「企业账号不支持该操作」或被静默丢弃。

而 `IsEnterpriseSession()` 里 `enterprise_override=personal` 会**提前 return false**，
于是接口一路放行：任务查询回 200、`capabilities` 三项全 true，用户点下去才被上游拒。
看到的那句「企业版」是上游原文，而他此前明明改过定性 —— 所以怎么都对不上。

改法（后端）：

- 新增 `Status.EnterpriseSession`（`enterprise_session`），由 `Auth.IsEnterpriseToken()`
  填充：**令牌来源**单独一维透出，与账号定性（`enterprise`）分开。两者处置方向完全不同
  —— 定性错了去改「类型」，令牌是企业的只能重新登录。
- `accountTasks`：企业切换会话的号**查询照常放行**（只读 schema，能看到有哪些任务），
  但 `accept / claim / automate` 一律置 false，并附一句说得清的 `message`
  （「令牌来自企业切换会话…面板上把账号定性改成个人版改变不了这一点…请重新登录拿个人
  会话令牌」）。国际区与企业会话两种只读各有各的原因，文案不合并。
- `taskcenter` 的开学期券判定顺序调整：企业会话排在「无个人身份」
  （`!SupportsPersonalEndpoints`）之前，否则 override=personal 的号又被说成企业版。

改法（前端 / 壳侧）：

- 网页面板与原生壳的账号行都加 **「企业会话」标签**（与「企业版」「国际版」「API Key」
  并列），悬停/点开能看到完整解释。
- 原生壳：签到按钮排除 `enterpriseSession`（打过去必败）；任务按钮**保留**（点进去读原因，
  按钮消失只会让人以为功能丢了）。
- 原生壳任务弹窗的原因卡片新增「企业切换会话」一类，指引改成「重新登录个人会话」。

### 修复：壳侧把「国际区只读」显示得像「被判成企业版」

症状：原生壳点「任务」时被告知不能自动执行，措辞里带「企业版」，看起来像账号被误判；
网页面板没有这个观感。

排查结论（真机数据）：**后端判定没问题**。用设备上运行中的实例逐号核对，
8 个账号 `enterpriseId` 全为空、3 个带 `enterprise_override=personal`，
`overview` 里一个 `enterprise: true` 都没有；CN 号 `/tasks` 回 200 + 三项能力全开，
global 号回 200 + 只读 + `message="国际区任务暂仅支持查询"`。企业版文案
（`该账号没有个人账号身份…`）在任何号上都不出现。

真正的问题是**壳侧把不同的限制讲成了同一句话**：

1. 壳侧账号卡只有「企业 / KEY」两种标签，**没有「国际版」**。网页有 `realm-tag`，
   所以网页上国际号一眼看得出是区域限制；壳侧看不出来，只剩下「无个人体系」这句
   带「企业版」的通用文案 → 读成「把我当企业版了」。
2. 壳侧「签到」按钮只判 `!enterprise && !apiKey`，**漏了 global 这一维**；网页早就
   是 `enterprise || api_key || realm==='global'` 才隐藏。国际号在壳侧能点到「签到」，
   点了拿到的是「无个人体系」类提示。

改法：

- `PanelService.Account.isGlobal()`（与网页 `s.realm === 'global'` 同口径），
  账号卡补「国际版」标签（`Theme.INFO`），并把「签到」门控改成 `personal && !global`；
  「任务」入口仍对国际号保留（查询是只读可用的，与网页一致）。
- 任务弹窗顶部把后端的 `message` 升级成**原因卡片**，按文案区分三类限制并各自给出
  处置方向：国际区只读（区域限制，等不了）/ 企业版无个人体系（去「类型」改强制个人）/
  企业切换会话（重新登录个人会话）。此前三者是一行 12sp 小字，长得一模一样。

> 如果仍看到「企业版」提示而账号明显是个人号，那说明该号的判定依据是
> `enterpriseId` / `accountType` / `token_source=enterprise_switch` 三者之一，
> 需要具体 uid 才能定位 —— 壳侧现在会直接把后端原文与类别一起显示出来。

### 新增：模型限流映射页（面板 + 请求路径）

补齐上一轮同步时明确留待单独做的前端部分（上游 `1badf02` / `1caac2a`）。

**页面**（面板「模型限流映射」）

- 每个「域 × 模型」一张行：倍率、口径（手动设限 / 跟随上游推算）、窗口、单账号配额、
  池级配额与进度条、剩余 token、账号数、状态、降级链（箭头串，零倍率标「免费」）。
  文本始终显示真实百分比（允许 >100%），只有进度条宽度按 100% 截断。
- 每域一张汇总卡（账号 / 可路由 / 剩余积分 / 吃紧模型 / 降级中模型），窄屏自动折列。
- 工具条：预设、域筛选、搜索、仅看吃紧、仅看手动、新增限流、导出 JSON / Markdown、刷新、恢复默认。
- 点一行展开账号明细（超过 8 个先折叠，「展开全部」再放）；点「设限」改配额与降级链，
  弹窗里可以先**预览**（草稿不落盘 —— 调参数不该把半成品额度写进请求路径）。
- 页面每 30s 自带重算；停在这一屏时随自动刷新静默更新（`quiet=true`，失败保留上一屏数字）。
- 数据全部来自 `internal/ratelimit` 的 View，面板不做任何额度算术 —— 页面与请求路径
  读同一份口径，不会各说一套。

**请求路径**

- 选号前按 (域, 模型) 判一次：命中 `hold` 直接回 429 `model_limit_hold` 并给 `Retry-After`；
  命中 `degrade` 就地换模型（**每降一级重判**，最多 3 级），降无可降则按 hold 处理。
- 为什么不等到撞上游再靠 6004 兜底：本地已知超额还发出去，白烧一次上游调用，还可能把
  账号推进冷却，反而更慢更贵。
- tracker 为 nil（未装配）时整段跳过，未启用该功能时行为逐字节不变。

**顺带补的前端**

- **积分到期分布展开**：每行 `<details>`，summary 仍是色条 + 该日合计，展开后逐段给出
  账号 / 来源 / 金额 / 到期时间（段宽接近时肉眼分不出 27 和 30）。功能本就在，恢复被
  误移除的上游用例并适配本仓的切片顺序。
- **Token 时序加缓存命中率曲线**：右轴 0–100% 折线 + 数据点圆点，「没观测到」的点断线
  而不是拿 0 顶上；图例补回「缓存命中率」，均值改虚纹与实线区分。
- 限流编辑弹窗按本仓无障碍规范改造（`role="dialog"` / `aria-modal` / `aria-labelledby`、
  登记 `VEIL_CLOSERS`、焦点走 `openVeil` / `closeVeil` 而不是裸 `classList.add('on')`）。

**壳侧（原生 UI）**

限流映射页此前只有网页面板入口，手机上得先打开 Web 面板才能看额度。新增原生屏：

- 「更多 → 模型限流映射」（`ScreenModelLimits`）：每行给出域、模型、状态标签
  （正常 / 接近上限 / 吃紧 / 超额 / 降级中）、倍率与口径（手动设限 / 推算）、窗口、
  池级占用进度条、已用 / 配额 / 剩余、可路由账号与限流中账号数、降级链与来源、
  建议重试时间。
- 文本显示**真实百分比**（允许 >100%），只有进度条宽度按 100% 截断 —— 与网页同口径，
  「超额」这件事必须在手机上也看得见。
- 数字全部来自后端 `internal/ratelimit` 的 View，壳里不做任何额度算术；空表文案区分
  「没观测到消耗」与「额度用光」（后者是相反的结论）。
- 数据层 `PanelService.modelLimits()` 解析 `GET /panel/api/model_limits`，503
  「模型限流映射未启用」原样透给用户。
- 改配额与降级链、导出 JSON / Markdown 仍在网页面板（手机屏只读，避免误触改策略）。

**未随本轮改的**

- **冷却记账口径**：本仓 `applyErrorPolicy` 的 6004 分支仍记 `bareModel`（原模型），
  上游已改为记 `curModel`（实际出站模型）。本仓这条注释写在「降级只发生一次」的年代，
  现在有多级降级，值得单独评估一轮再动 —— 它直接改选号与冷却，不宜与页面功能混在一起。
- 用量/成本记账（`NoteModelCost`）本仓**本来就是**按 `curModel`（实际出站模型）记的，
  所以限流页上的数字不会因为降级而虚高。

### 同步上游：2026-11-27 批次（24 条）

合并 `misakano7545/workbuddy2api-panel` 自 `b1233f0` 之后的 24 条提交（服务端主体）。
按改动意图逐条合入 21 条，跳过 3 条（见下）。

**上游修复**

- **embeddings 请求级错误**（#290）：11353（TEI 413）不再落 `ErrServer` —— 一条超大
  input 此前会轮转 3 个号并各喂一笔连败（实测 15 个坏请求熔断 11 个健康号 30 分钟）。
  改为请求级 fail-fast：只打一次上游、不罚号、5xx 外壳回落 400。
- **tool 配对三修**（hub #26）：相邻两批 `tool_calls` 合并、孤儿结果不遮挡本批后续结果、
  同一 `call_id` 的重复结果只留第一条。合并口径：空正文/空数组可并、非空 parts 原样跳过
  （形状未知不猜），正文取并集且不覆盖前一条的 parts。
- **TraeCode 自述句进脱敏表**：上游按 `interactive agent in TraeCode` 判非官方渠道，
  命中即 400。整句前缀改写、其余原样保留。
- **截断按 rune 边界**（server/pool/scheduler 三处）：上游回执常是中文，按字节切会把
  最后一个汉字劈开，日志与面板出现 U+FFFD。本仓统一为 **200 个字符**口径。
- **入站 IP 黑名单**（#244）：`security.ip_blacklist`，命中即入口 403 `ip_blocked`，
  不选号、不进请求日志；`/healthz` 与 `/panel/` 豁免（配错时不能把运维关在门外）。
  代理头只在直连对端是回环/私网时采信，避免一行 header 绕过。
- **「不可续期」标记**（#296）：refresh token 已被上游判死、access token 仍有效的号，
  单独标出并给出 AT 倒计时，与「冷却/限流」区分（前者等得回来，后者等不到）。
- **保活临期窗口默认 168h → 720h**（#296）：AT 寿命 28 天、RT 服务端寿命实测可能不到
  12 天，7 天窗口意味着新号前 21 天一次都不会试 refresh，等发现时已只能重登。
- **「AT 仍有效」不再无视已确认的 401**：手动保活可以覆盖禁用号。
- **模型限流映射页 + 请求路径限流**（#300）与**入站非 JSON 自拒**（#295）：
  前者只合了服务端判定骨架，面板页未合（见下）；后者入站不是 JSON 就地拒绝，
  不再让上游 11101 当回执。
- 其他：zero-tool-calls 收尾日志带 tok/think、视频提交缺省改异步、凭证签发主机
  domain 透出（清退时可按签发方分组）、`content:[]` 视为空正文可合并。

**未合入（本仓差异，留待单独一轮）**

- `1badf02` / `1caac2a` 的**面板页**（模型限流映射视图）：`internal/ratelimit` 服务端
  包已就位，前端页面与我们的自研面板 UI 结构冲突较大，未合。
- `0193485`、`c6b3cef` 的**前端部分**（积分到期分布展开、模型规则页积分余额列）：
  同上。上游随之带来的前端用例（到期展开 / 任务进度标签 / Token 时序图例 /
  账号熔断标签）依赖这些未合函数，已移除并在 `frontend_test.go` 留下说明。
- `8c64791` + `8b7921d`（system 后置 `features.system_tail`）：上游自己先加后撤，
  净效果为零，且 revert 理由（缓存收益不复现、遵从度整段降级）成立，两条都不合。
- `7e9f53b`（AutoBot.yml 参考仓库清单）：本仓没有该文件。

**兼容性**

- 配置新增 `security.ip_blacklist`（默认空 = 不拦），`config.example.json` 已同步。
- 纯修复与增量，未改 `VERSION`（1.35.23）。
- 测试：`tests/run.sh all` 24/24；`tests/android/check_*.py` 14/14。

### 修复：网页面板恒报「端口被占用」且无法自动登录

症状：每次打开网页面板都提示端口被占用，admin_api_key 从来不会自动注入，
只能手输；输完下次打开又要输。

根因是两件事叠在一起：

1. **校验把「另一个同类实例」当成「第三方占端口」**。`/panel/api/instance` 能报出
   合法 32 hex 的只可能是本项目网关，但旧实现只要 id 与本机不一致就判
   `MISMATCH`，文案写「端口被其他应用占用」。真机上更常见的是**同一项目的另一个
   实例**：命令行/容器里也跑了一份、旧版本残留的孤儿进程、或 App 重装后换了
   `instance_id` 而网关还是旧进程。这两种情况该做的事正好相反，却给同一句话。
2. **确认结果只对本次会话有效**。用户点「强制注入」后能用，但下次打开面板又是新
   Activity，`injected=false`，重新校验、重新失败、重新弹框 —— 表现就是「始终提示」。
   而且注入的始终是**本 App config.json 里**的密钥，另一个实例根本不认，于是即使
   跳过校验也还是 401。

改动：

- `PanelTrust` 新增 `SAME_KIND`：对面报出合法 32 hex 但不匹配 → 「端口上是另一个
  workbuddy2api 实例」，与「应答不合规的占用者」（仍判 `MISMATCH`）分开；
  `Cb.done` 增加 `actualId`，chip / 状态行显示期望与实际的短指纹（前 8 位），
  一眼能看出是哪种情况。
- `PanelTrust` 新增**信任记忆**与**密钥覆盖**（都在 `files/gateway/data/`，0600）：
  - `panel_trust.json` 记 (port, instance_id)，同实例不再打扰；id 一变自动失效
    （端口可能换主，id 换不了）；
  - `panel_key` 存用户为该实例手输的 admin_api_key，注入时**优先于** config.json。
- `WebPanelActivity` 的处置对话框从「强制注入 / 取消」改成三档：
  **信任这个实例**（记住）/ **填它的密钥**（记住并立即重试）/ **取消**（清掉旧标记）。
- `GatewayService.startGateway()` 补 `AdminKey.ensure` + `InstanceId.ensure`：这条路径
  （看门狗自愈重拉、开机自启、通知栏重启）不经过 MainActivity，此前网关可能先于
  `instance_id` 存在而启动、由 Go 侧自己生成一份，壳读到的那份与网关进程内缓存的不
  一致 —— 这是「校验怎么都不过」的另一条来源。两者幂等，已有合法内容不会覆盖。
- `GatewayService` 外部实例状态文案：从「端口 7863 已被占用，复用现有实例」改成
  「端口 7863 上有另一个实例在服务（非本应用拉起）」，并说明面板要用**它自己的**
  admin_api_key。

升级后如果仍提示，chip 会同时给出两个指纹：一致 → 是自家实例（校验逻辑问题，
请反馈）；不一致 → 端口上确实是另一个实例，按对话框走一次「填它的密钥」即可，
之后不再打扰。

### 续修：点「信任实例」后返回再进仍要填密钥

上一版只做到了「信任 + 记住 id」，但仍有两个漏洞让用户回到原点：

1. **信任按钮只记 id、不给钥匙**：另一个实例的 `admin_api_key` 与本 App
   `config.json` 里的不同，注入旧 key 照样 401 → 又弹密钥门。现在没有
   `keyOverride` 时「信任」直接转去「填它的密钥」。
2. **注入成功 ≠ 登录成功**：旧实现只回读 `sessionStorage` 确认 JS 写入，没验证服务端
   认不认这把 key。现在注入后异步打 `GET /panel/api/error_summary`（只读、不在免
   鉴权表里）验证：200 才 reload；401/403 不 reload（避免再弹一次密钥门），直接把
   chip 变成「填该实例的密钥」；连不上/5xx 按未知放行让页面自己说话。
3. **填密钥时先验再记**：只有服务端接受（200）才写进 `panel_key` 并记住信任，
   避免存一把错的钥匙导致「填过了怎么还问」。
4. **原生内嵌面板同口径**：`MainActivity.readPanelKey()` 也改成 `keyOverride`
   优先 —— 否则从网页面板返回后，原生面板把 `config.json` 的旧 key 重新注入，
   又回到 401。

`check_webpanel_key_semantics.py` 的 reload 断言改成两阶段：写入回读确认后必须再
经 `confirmKeyAccepted` 的服务端校验才 reload。

### 续修 2：真机截图显示探测报空、填对密钥仍被拦

截图：`本应用记录的实例 4c9b9400…` 与端口实际返回**完全一致**，但面板探测
`该端口报出的实例：—`，判成 MISMATCH。根因两条：

- `verify` 把 instance 探测当唯一身份判据，探测偶发报空（时序/并发）就拦；
- 失败分支直接 `return`、从不注入，用户填对并记住的 `panel_key` 永远没机会被用。

改动：

1. **`verify` 改以「服务端接受密钥」为主判据**：手上有 key（keyOverride 或 config.json）
   且 `keyStatus==200` 直接放行。能接受这把 32-hex admin key 的只能是自家网关，
   比 instance 探测更强；instance 降级为辅助显示。
2. **按端口记忆信任**：新增 `hasTrustedKey()`，用户为某端口填过并验证过密钥后，
   即使探测报空也放行（注入后 `confirmKeyAccepted` 会再验，密钥失效会引导重填）。
3. **补写信任标记的断点**：探测报空时 `actualId` 为空，`sameKind=false`，填密钥成功
   后原本不写 `rememberTrust` → `hasTrustedKey` 永远 false。现在无条件写，id 用本机
   `InstanceId` 兜底（标记里的 id 只用于显示，门禁靠 keyOverride 非空）。
4. **修 `rememberKey` 的 AtomicFile bug**：`startWrite()` 用了新建的实例、
   `finishWrite()` 却在另一个实例上 —— 写入会走 `failWrite`，密钥根本没存上。

`check_webpanel_key_semantics.py` 新增六条断言覆盖以上路径。


## v1.35.23（2026-11-25）

> 同步 `misakano7545/workbuddy2api-panel` 的 `e2d0eb6..b1233f0`（10 条提交、25 个文件、
> 其中 5 个新增）。本仓与上游在 `handler.go` / `continue.go` / `app.js` 等处早已分叉，
> 所以逐条按「改动意图」合入而不是整文件覆盖；`go build ./...` + 全量测试
> 24/24 通过。版本 `1.35.22` → `1.35.23`（versionCode `13522` → `13523`）。

### 服务端

- **浏览器完成标记不再当正文透传**（上游 #285：`6dc02b3` / `f60c68d` / `2e2358c`）：
  新增 `internal/server/browser_complete.go`。上游浏览器工具收尾时单独发一条
  `::browser-complete{...}`，透给 Codex 会被判「回合完成」而任务其实没做完。现在流式在
  正文帧里识别**独立**标记、吞掉并补发一次真正续写（`tryBrowserCompleteRescue`，
  插在空截断救援之后、安全续写之前）；非流式在聚合体上做同样保护。闸门与预告式救援
  共用：同段一次（`browserCompleteTried`）、候选被截断按原文回吐（`browserIncomplete`）、
  这两条都会挡住 narration / tool-only 救援对同一段正文的二次解读。
- **合成续写指令改用中性前缀**（`2e2358c`，本仓适配）：`continueNudge` / 三条救援指令
  此前各自把 `【wb2api 网关自动续写·非用户消息】` 写死在常量里，等于把项目名随请求发给
  上游。改为 `internalNudgePrefix`（`【内部续写指令·非用户输入】`）+ `internalNudgeText()`，
  在发送点统一加前缀；`narrationNudge` / `narrationPromiseNudge` / `browserCompleteNudge`
  常量本身不再带前缀（测试改为断言发送态）。
- **同域同名优惠模型补标签**（`d221c72`，issue #286）：`disambiguatePromoNames` —— 一个 0 分、
  一个 x0.03 的两条同名条目在只认 `name` 的客户端里分不清，选了免费那行可能实际发出付费 id。
- **视频提交阶段 4xx 不罚号不换号**（`4221f2b`）：提交阶段除 401/403/429 外的 4xx 是上游在
  建任务之前退回请求（实测 14407 时长越界），任务没建、积分没扣，同一 body 换号也是同一句。
  按请求级归零动作，不再把健康号记成连败。
- **`generate_video` 暴露三个参考素材参数**（`24e59f8`）：`reference_images` /
  `reference_videos` / `reference_audios`（必须是上游取得到的公网地址）。
- **模型目录降级 WARN 每种只报一次**（`392f8ac`，issue #283）：`degradedWarnOnce(key, …)`
  按 key 去重；企业端点永续 500 时每轮 warm model rates 都重打一行、4 天 49 次，把真故障淹掉。
  本仓 `probeGlobalModels` 仍是「单路降级取另一路」的旧版签名，只合入了 WARN 去重这一层。

### 面板

- **错误汇总可标为已读**（`53fbd2e`，issue #288）：后端 `ErrStat` 增 `last_unix`；前端把
  「已读时刻」存 `localStorage`，按 `last_unix` 比较（`last` 只有 HH:MM:SS，跨天不可比），
  已读行压到 45% 透明，可「隐藏已读」整行收起。**不动日志环** —— 日志是排查证据。
- **「每日变化」柱状图标题归位**（`b1233f0`，issue #289）：`<title>` 挂在 `<svg>` 根下时
  浏览器把它当整图说明，于是任意柱子悬停都显示第一条；本仓此前用空 `<g>` 包一层，
  同样没有可悬停几何。改为作为 `<rect>` 的子节点输出（零值底痕也补上提示）。

### 未合入（本仓已有等价实现，避免两套并存）

- 上游 `GET /panel/api/accounts/export`（`p.accountsExport`，`53fbd2e`）：本仓早有
  `GET /panel/api/export/accounts`（`internal/panel/export.go`，字段更全、带观测字段、
  同样与 cockpit 导入同构），故不新增第二个导出端点，相关路由 / handler / README 段落一并跳过。

### 测试

- 新增 `browser_complete_test.go`、`model_name_dedupe_test.go`、`degraded_warn_test.go`
  （均按本仓模块路径与 API 适配）。
- `frontend_test.go` 增两个 node+vm 用例：`TestAppJSDailyBarsTitlePerBar`（柱子自带标题、
  4 条互不相同）、`TestAppJSErrorSummaryReadMark`（已读行降透明、新行不受影响、隐藏已读生效）。
  本仓 app.js 里 helper 定义顺序与上游不同，测试按函数名切片而不是固定区间。

### 升级须知

1. **本版只换了服务端二进制**：`apk-src/**` 与资源零改动，`classes.dex`、清单、res/
   与 v1.35.22 逐字节相同；差异全部在 `libwb2api.so`（Go 代码 + 运行时时 1.27.3 → 1.27.4）。
   覆盖安装即可，不需要清数据。
2. **浏览器完成标记救援默认开启、无独立开关**：它挂在既有闸门上（同段只尝试一次、
   候选被截断按原文回吐），行为等价于把「本来就该继续的回合」还回来。要关只能整条
   救援链一起关（`features.narration_enabled=false` 只影响预告式那层，这条不受它管）。
3. **日志里的续写指令文本变了**：`【wb2api 网关自动续写·非用户消息】` → `【内部续写指令·非用户输入】`。
   客户端可见正文不受影响（指令只进发往上游的 messages），但抓包/快照里看到的文案会变，
   按旧文案 grep 的脚本要跟着改。
4. **视频提交阶段 4xx 不再算账号故障**：面板里「连败 / 已出池」计数会明显下降，
   这是预期（14407 时长越界这类请求换个号也是同一句，任务根本没建、积分没扣）。
5. **面板「错误汇总」多两个按钮**：标为已读 / 隐藏已读，标记只存本机 `localStorage`，
   不写服务端、不动日志环。

## v1.35.22（2026-11-22）

> 1.35.21 之后的 12 个合并（#195 ~ #209）。主线是 **11‑-128 的归因闭环** 与
> **上游 2026-11-22 批次（24 条）**，外加四条原生端反馈与两条 issue。

### 11‑-128 归因闭环（#199 / #202 / #203）

三处独立成立，合起来才是完整链条：

1. **快照改存「出站」字节**（#199）：此前落的是 handler 手里的**入站** body，而脱敏 /
   合并 / 摘描述全在 `prepareBody` 里 —— 「快照里有指纹」和「上游仍然 400」可以同时
   成立，照着快照删段会一路删空也删不掉那个其实早被改写的指纹。现在经
   `ChatMeta.OnOutbound` 回调拿真正发出去的明文 JSON，信封带 `kind: outbound|inbound`。
2. **系统提示分片合并**（#202）：DSH 0.2.2 起把系统提示拆成「一句一条 system」（一次
   请求 53 条）。上游按**重建后的文本**做连续原文匹配，而本仓的段级脱敏正则跨不了消息
   边界 —— 整段 DSH `@` 路径说明逐字出站。`prepareBody` 的消息手术阶段先把相邻的
   **纯文本** system/developer 合并成一条，正则才重新匹配得到（69 条 → 17 条）。
3. **脱敏被关时强制脱敏一次**（#203）：`features.sanitize_blacklist_fingerprints=false`
   时整条脱敏管线被跳过，DSH 系客户端**每个**请求都 400（线上表现：一整个白天不能用）。
   命中 11‑-128 且开关关着 → 本次请求内强制脱敏重试一次（不写回配置、不动全局开关），
   并在启动日志与快照信封里把开关状态写出来。

### 面板

- **无 body 的 POST 被判 415**（#201）：Android 的 `HttpURLConnection` 会给 POST 恒配
  `application/x-www-form-urlencoded`，于是签到 / 刷额度 / 探封号 / 领取全部 / 一键完成 /
  清审计日志**全部** 415。客户端写请求一律声明 `application/json`（空参数发 `{}`），
  服务端对「零长度 body 的表单编码」放行（带字段的表单体照旧 415）。

### 原生端

- **首页提示条圆点被拉成整页橙色椭圆**（#200）：裸 `View` + `WRAP_CONTENT` 在 `AT_MOST`
  下取父尺寸，`addView(v, lp)` 又覆盖了 `Theme.dot` 自己的 6dp。
- **账号池概览加「积分合计」**（#204，issue #197）：口径照网页端 `sCredits` —— 不限量
  哨兵（`credits_total == -1` / `credits >= 1e12`）排除，分母只累加 `credits_total > 0`。
- **用量页 3D/7D 恒空白**（#208，issue #205）：客户端按 scope 二选一且没有回落，而日桶
  只由「满 7 天的小时桶折叠」产生。改成小时点按日聚合 + 单日回落 + 中性空态文案。
- **模型锁池 / 可用性标签 / 网页面板免密钥**（#209）：原生账号池补上 `model_locks`
  卡片（可用 x/y、状态、解锁倒计时、上游原文）；账号状态从 8dp 圆点改成彩色标签；
  网页面板的密钥注入改为**回读确认**再 reload，顶栏常驻状态 chip，校验没过可点它
  「强制注入」（默认仍 fail-closed）。
- **设置页余额刷新间隔 + 首页耗电说明**（#196，issue #194 / #177）。

### 上游 2026-11-22 批次（#206，24 条）

- **官方语音端点**：`POST /v1/audio/speech`（上游 SSE+PCM → 套 RIFF 头回 wav）、
  `POST /v1/audio/transcriptions`（multipart → `{text}`）。开关
  `features.tts_enabled` / `asr_enabled`，**默认关闭**（关着回 403 而不是 404）；
  音频 3MB 硬限（超限本地 413，不打上游）。
- **请求级分流**：11102/14401 → `model_unavailable`（换号无用，不轮转）、11103/11133 →
  参数级、15053（音频）与未知音色归请求级、15021/15022 边缘级不喂连败。
- 工具 schema 里的 `\uXXXX` 译成 RE2 能吃的 `\x{...}`（译不过就丢掉该 pattern）；
  `/v1/tools/search`、`/v1/tools/fetch` 别名；`/v1/responses` 同轮助手文字与工具调用
  合并回放；加号绑定号池出口（本仓代理池尚未接线，该开关当前惰性）。

### 文档

- 删掉上游 README 里带返佣参数的「合作伙伴」推广位（#207）。

### 升级须知

1. **语音端点默认关**：要用请开 `features.tts_enabled` / `features.asr_enabled`；
   音色只有 `f191_female_cn_tts2.5_flash` 可用（省略即用它）。
2. **面板顶栏新增状态 chip**：显示「已自动登录」或「未自动登录 · 原因」。实例校验
   没过时可以点它强制注入（会弹确认框）。默认行为仍是 fail-closed。
3. **11‑-128 时即使关了脱敏也会被强制脱敏重试一次**：这是抢救层，不写回配置；
   想彻底避免多一个往返，请把 `features.sanitize_blacklist_fingerprints` 打开。

## v1.35.21（2026-11-19）

> 全量代码审查（`CODE-REVIEW-2026-11-19.md`，176 条 / 去重 174）的处置版本：
> **2 条 critical + 26 条 high 全部修完**，加一批 medium/low；外加 issue #189。
> 六个分片并行修复 + 三轮交叉复核，**60+ 组变异验证**（每条修复都做到「改坏 → 红 → 还原 → 绿」）。

### Critical

- **面板敏感接口白名单漏 12 条写路径**：`panelSensitivePath` 用「列举敏感」而不是
  「列举豁免」，`model_hidden` / `model_effort` / `model_rules`(+delete/apply) /
  `request_logs/clear` / `checkin_all` / `travel_all` / `activity_all` / `keepalive_all` /
  `balance_all` / `usage/save` 全部落进 `return false` —— 持「发给下游客户端的 api_key」
  即可改配置、删模型隔离规则、清审计、对全池发起上游写。
  修法不只是把表翻过来：`routes()` 改经 `p.route()` 记录 method+pattern，
  `isSensitiveRequest` **先查注册表**，未登记路径一律敏感（404 / 301 归一 / 将来新增
  忘登记都不会漏）；请求里的 `/panel/api/../api/export/accounts` 这类花样匹配不上
  注册表也直接敏感。测试改成**遍历路由表**断言「每条非 GET 都敏感」——列举式必然漏。
- **`flushNowErr` 落盘 IO 无互斥**：临界区只到 `p.mu.Unlock()`，之后「快照 → 写 .bak →
  写 state.json」全无同步。两个 flush 并发时旧快照可覆盖新快照，`dirty` 已置 false
  不会被重写 → credits/冷却/disabled 集体回退，**已被删除的账号在文件里复活**，
  `.bak` 轮转被污染。加独立 `flushMu` 串行化整段（不能用 `p.mu`，否则退回锁内 IO）；
  `Close` 先关 stopCh 再抢同一把锁。用例用 `flushHook` 停在「快照已取」构造**确定性**
  乱序，不是概率测试。

### High（22 条，摘）

- **上游协议**：调试开关不再打印全部请求头（`Authorization` 前 8 位掩码）；`respTracker`
  在 `done` 分支复位（此前 keep-alive 连接**只有第一个响应**被正确跟踪，之后头序重排
  确定性静默失效）；`sseMeta` 加 64 行 / 8KB 双闸；多行 `data:` 逐行写出（此前被塞回
  单行，客户端按 `\n` 切行后只剩第一行）；客户端断开后 `readLine` 立即收尾（此前要等到
  `IdleTimeout`，`idle_timeout=0` 时是永久泄漏）。
- **对外 HTTP**：`withAdminAuth` 改每请求读 live 快照 —— **轮换管理员密钥后旧 key 立即
  失效**（此前面板说「已生效」，server 侧还在用构造期的旧值）；MCP 不再全量缓冲 +
  二次序列化（峰值 ~200MB → 16MiB 有界）；换段 goroutine 补 `recover`；`/v2/chat/busy`
  的 `Models` 上限 64；**流式请求在零字节时把 429/400/503 改写成 `200` + SSE error 的
  行为已修**，改为首帧否决回真实状态 + `gateway_hint`（Claude Code / Codex 的退避重试
  此前完全失效）。
- **面板**：admin key 自举从「回环即信任」改为一次性 `bootstrap_token`（常量时间比较、
  用后即删）；非 GET 强制同源校验 + Content-Type 白名单（无 Origin 的 curl 仍放行）；
  admin key 不再落 `localStorage`；导入条数上限对所有形态生效。
- **账号池 / 调度**：窗口探针抢锁失败不再空转（推后 `ResetAt` + `sent==0` 硬退避）；
  `p.store` 改 `atomic.Pointer`；**familylock 的 `TryLock→Unlock→delete` 可被抢占** ——
  两路并发 RefreshToken 同一 RT → 12153 → 健康号被计死禁用，改引用计数 +
  `CompareAndDelete` + `EndAccountTask` 校验持有者。
- **其它**：`usage.load` 桶键与 `Add`/`Rollup` 不一致（重启后同桶翻倍并固化）；
  `reqlog` 加 NaN/Inf 防护（一条毒值让 `/status` 恒 500）；at-rest 密钥来源可见性
  （`AtRestKeySource()` + 启动横幅，**不改算法**以保持既有 auth 文件兼容）；
  `LoadDirReport` 只判 `!IsDir()`（一个 FIFO 就能让进程卡在监听端口之前）。

### 跨分片：一条「修 A 引入 B」的真事故

pool 的「合并而非换指针」修复按 `ExpiresAt` 比较新旧凭据，而**刚被 refresh 求证过**的
新凭据 expiry 常常更短（now+1h vs now+72h）→ 新 refresh token 被静默丢弃，而旧 RT
已被上游轮换作废 → 该号下次请求就 12153，重导也救不回来。
新增 `pool.AdoptVerified`：导入的 `verified` 分支**无条件**替换（保留 disabled/冷却/
战绩/规则引用），普通 Add / 热重载 / 磁盘扫描仍按 expiry 比较。

### APK 侧

- **wakelock 续期回归（本仓自查）**：`1.35.20` 把锁改成 `acquire(30s)`，注释写着
  「看门狗每 10s 续期」，实现只在 `onStartCommand` 调过一次 —— 30 秒后锁必然释放，
  看门狗与 Go 定时器一起被冻，退回「过一会儿连不上」。现在 `watchLoop` 每轮续期，
  且 `holdWake()` 去掉了 `if (!wake.isHeld())` 守卫（带超时的锁在到期前恒为 held，
  条件永假，续期一次都不会发生）。
- **注入 admin key 前先验身份**：新增 `InstanceId`（私有目录 32 hex）+ `PanelTrust`
  （`GET /panel/api/instance` 比对，不把自己的 id 发出去防回显伪造），失败 fail-closed。
  此前任何持 INTERNET 的应用先 bind 端口就能骗走管理员密钥。
- **首启自举独立 `admin_api_key`**（32 hex），`copyApi()` 区分「客户端 key / 管理员 key」。
  `listen` 保持 `:7863`（局域网访问是明确要的用法），改为把「唯一防线」从共享的客户端
  key 换成独立的管理员 key。
- 导入账号累计 32MB 硬上限 + 选择器收窄 `application/json`；配置页密钥与 access token
  掩码；配置页保存前 `clearFocus()`（此前直接点保存会提交失焦前的旧值）；
  WebView 外链交系统浏览器；`networkSecurityConfig` 只放行回环明文。

### issue #189：停止后通知被 waiter 线程异步重贴

点「停止」→ 通知消失 → 随即又出现一条「已停止 · 端口」，`setOngoing(true)` 划不掉、
还带「停止」按钮，要再点一次。根因：`killProc(true)` 先把 `proc` 置空再
`destroyForcibly()`，子进程死亡时 `waiter` 的「已被新实例接管」守卫判不出来，
一路落到 `refreshNotification()`；而它与 `cancelNotification()` 没有任何同步。

修法：`waiter` 在 `waitFor()` 返回后**先**判 `userStop`（不写状态、不落 lastExit、
不重贴），并在 `refreshNotification()` 入口也加门 —— 投递点不止 waiter 一个
（startGateway 成功/失败、看门狗自愈、onStartCommand 的状态刷新）。与 #113/PR #115
是同一套机制的两面：那次修的是主线程的同步重贴，这次是子进程监视线程的异步重贴。

### 构建与门禁

- 测试入口 改**动态发现**：补上 `balance` / `safefile` / `livecfg` / `logfmt` /
  `cmd/trial` 五个**从来没进过全量门禁**的包 —— 这是「全量一直漏跑」的根因。
  全量测试 从 19 个包变成 **24 个包**。
- CI 加最小权限 `contents: read`、action 固定 `@v4`/`@v5`、`persist-credentials: false`。
- `tests/android/check_*.py` 从 2 个扩到 **9 个**（22 + 9 + 19 + 17 + 14 + 23 + 31 + 11 + 22
  条断言），全部挂进 打包脚本 第 3 步 —— 此前只能手工跑，等于没有。
- Dockerfile 钉 digest、`.dockerignore` 排除 12.5MB ELF；推送脚本的 GitHub PAT 不再
  出现在 `curl` argv（`ps` / `/proc/*/cmdline` 可读）。

### 升级须知（行为变更）

1. **`server.require_api_key` 默认 `true`**：`api_key` 为空的部署，非回环请求开始 401。
   回环仍放行，Android 内嵌与单机自托管不受影响；**反代部署必须配 `api_key`**，
   或显式 `"server":{"require_api_key":false}`（不推荐）。
2. **只配 `api_key` 的部署，审计面与写能力页改为要求 `admin_api_key`**：
   `request_logs` / `credit_history` / `model_rules` / `tasks/jobs` / `accounts/{uid}/*`
   会 403，面板会提示「设置管理员密钥」。13 条只读观测接口（overview / logs / models /
   usage / error_summary / request_metrics / model_probes / packages / balance_history /
   queue / tasks/live / school/vouchers / campaign）不受影响。
3. **`/v1/messages`、`/v1/responses` 零字节错误现在回真实 4xx/5xx**，不再是
   `200` + 流内 error。依赖「永远 200 再看流内 error」的脚本需要按状态码处理。
4. **APK 首次启动会自动生成 `admin_api_key`**，「复制 API 信息」现在显示两把 key。
5. 网页面板在「对面不是本进程网关」时**不再注入密钥**，改为提示（端口被占的保护）。
6. 壳内 WebView 只允许回环明文；外链走系统浏览器。

## v1.35.20（2026-11-19）

> 两个用户报的 bug（#176 停止后卡死、#177 耗电异常）+ 一处局域网地址可见性（#183）
> + 一个修 bug 时自己带出来、又被自审抓到的回归（#186）。**全部只动 `apk-src`，
> Go 侧零改动，19 个包不受影响。**

### 停止网关后重开 App 永远卡在「网关启动中」（#176）

三段链路叠在一起，每段单独看都不算错。

- **`ACTION_STOP` 漏写 `user_stop`**：通知栏「停止」只落盘 `service_up=false`，而
  `user_stop` 是 `BootReceiver` 与 `ReviveJobService` 判断「用户停过就别再拉起」的
  唯一依据 —— 从通知栏停止等于告诉系统「用户没停过」，开机自启与 15 分钟的 Job 都会
  拉回来。顺带把 `appRestarts`（状态条上的「系统重启 N」）也带偏：`service_up` 是它的
  判据，写成 false 会让「进程被系统杀过」这一次不计入。抽 `persistUserStop(Context)`，
  两个入口共用。
- **`MainActivity.onCreate` 无条件撤销停止**：每次打开 App 都先清 `user_stop` 再
  `start()`，而 `stop(Context)` 自己又要先清标记才能启动 —— 两边互相抵消，`user_stop`
  在任何路径上都不可能是 true，成了死字段。改成「停过就不自动起」，「启动网关」变成
  终态页上的显式按钮。
- **`Console` 没有「已停止」终态**：它此前全文不引用 `GatewayService` 任何成员，所有
  连接类失败一律画「网关启动中」，包括「用户已经点了停止」。而 `MainActivity.tick()`
  是按 `statusOf()` + 端口事实判定的，会**正确**显示「已停止」—— 同一屏两个矛盾状态，
  用户看的是内容区。更糟的是重试链自己调 `loadOverview(true)`（`quiet=true`），30 次
  用尽后 `if (!quiet) toast(...)` 恒为 false：既不重试也不报错，屏幕永久定格在第 30 次
  渲染的那一帧。新增 `showTerminal()`：状态 / 原因 / 最后一行日志 / 原始错误 + 出口按钮。

另外三条同源缺陷：

- **停止时的强杀会丢**：`killProc()` 的强杀是 3s 后的 daemon 线程，`ACTION_STOP` 紧接着
  `stopSelf()`，进程一旦被系统回收，那发 `destroyForcibly` 就永远不发生了 —— Go 子进程
  活过 SIGTERM（Shutdown 预算 5s）就成了占着 7863 的孤儿。而 `watchLoop` 的 external
  分支直接 `continue`、连 `httpUp()` 都不做，死端口会被当成健康实例永久复用。停止路径改
  `killProc(true)` 直接强杀（孤儿窗口归零）；复用态补探 `/healthz` 并记 `extStale`，
  状态条显示「端口占用异常」而不是「运行中（外部）」。
- **`onTaskRemoved` 无条件重挂**：停止后划掉任务列表会把网关重新挂回 alarm + JobScheduler。
- **`Console` Handler 泄漏**：它有自己的 Handler，`MainActivity.onDestroy` 里的
  `removeCallbacksAndMessages` 清的是 MainActivity 那个，管不到它。泄漏的旧链会继续
  `loadOverview` 并把新 Console 刚渲染的终态页覆盖回去 —— 主题切换走 `recreate()`，
  这条路径很常见。加 `dispose()` + `dead()` 闸门。

### 耗电异常：无超时 wakelock + 高频 Wi-Fi 锁（#177）

- **partial wakelock 带超时**：`acquire()` 无参 = 永久持有，系统的耗电归因正是按「持有
  无超时 wakelock 的进程」点名的。改 `acquire(WAKE_TIMEOUT_MS)`（30s = 3 个 tick），
  看门狗每 10s 一轮自动续期 —— **实际效果仍是常驻**；而看门狗真被冻住 ≥30s 时锁自动
  释放，那正是设备该睡的时刻，也是「被冻住」这个事实的正确表达。
- **Wi-Fi 锁降档**：`WIFI_MODE_FULL_HIGH_PERF` → `WIFI_MODE_FULL`。HIGH_PERF 让射频
  永不降档（给低延迟游戏/串流用），HTTP 网关不需要；FULL 已能保证屏幕熄灭后 Wi-Fi 不进
  休眠，这就是局域网访问需要的全部。
- **5 分钟兜底 alarm 原来永远不会触发**：`TICK_MS=10s`，每轮重臂到 `now+5min`，30 次/
  周期 —— 每分钟 6 次 binder 调用，换一个不存在的保险。改成过半程才续（2.5min）：重臂
  间隔 < `ALARM_MS`，alarm 真能在看门狗死掉后 5 分钟内 fire，binder 降到 0.4 次/分。
  `cancelAlarm` 里把 `alarmArmedAt` 清零，避免「取消 → 重新 arm」被节流误判成「还新鲜」。
- **`balance_refresh_minutes` 5 → 30**（模板默认）：每轮对池内每个账号发一次真实上游
  额度查询，5 分钟太密。只影响新装 —— 老用户的 `files/gateway/config.json` 不会被
  `ensureConfig` 覆盖，README 给了手动改法。
- **不动 1×1 悬浮窗**：它是防 app-freezer 的唯一手段，去掉就是「过一会儿连不上、拉回
  前台立刻就好」回归，而这正是这个 App 最原始的问题。
- **不动 reqlog 的 1Hz ticker**：`flush()` 首行是 `if w.buf == nil { return }`，空转是
  一次函数调用加一个 nil 判断，不是耗电源；改了反而是无谓的上游 divergence。

README 新增「关于耗电」表，四项取值与理由写清楚，并说明老版本怎么手改。

### 局域网地址直接算出来（#183）

`copyApi()` 原来只写「局域网: 把 127.0.0.1 换成手机 IP」—— 用户得自己去系统设置里翻 IP，
翻错一位就是 `connect error`，而那个错误完全指不到「地址写错了」。手机 IP 还是 DHCP
分配的，换网络就变。

- 新增 `GwConfig.lanIPv4()`：`NetworkInterface` 枚举当前 IPv4，无需权限。只认
  `wlan` / `ap` / `swlan` / `softap` / `eth` 前缀，**不认 `rmnet`/`ccmni`** —— 把运营商
  IP 写成「局域网地址」比不写更糟；
- `copyApi()` 直接给出 `局域网: http://192.168.x.x:7863/v1`，取不到时说明「未连 Wi-Fi」
  并给出格式；
- 启动日志打一行当前局域网地址（排障第一件事就是核对它）；
- README 新增「局域网访问排查」六步。

### 自审抓到的一个回归（#186）

#184 把「网关明确停着」的判据定成 `statusOf() == ST_STOPPED`，但 **status 的初值就是
`ST_STOPPED`** —— 而 `Console` 构造后 1.2s 就来加载面板，那一刻网关通常还没开始监听
（冷启动 + 慢盘 + 前台服务握手）。于是正常冷启动会闪一下「网关启动失败」并停在终态页，
比原来的「启动中」更糟。

用 `everStarted`（`onStartCommand` 进过的痕迹）+ `!userStopped(a)` 把两种情况分开，
单独一档「网关还没开始启动」。`!userStopped(a)` 这一条不能漏：用户主动停过时
`MainActivity` 根本不 `start()`，`everStarted` 永远是 false —— 不排除的话「已停止」会被
渲染成「还没开始启动」，等于把用户的显式操作又说成没发生。

### 测试

Java 侧新增两个源码级断言脚本（纯文本，不需要 JDK/android.jar —— 这些语义全在 Android
框架里，宿主 JVM 跑不起来）：

- `tests/android/check_stop_semantics.py` — 19 项
- `tests/android/check_wake_semantics.py` — 7 项

都做了变异验证（破坏 → 必须红 → 还原 → 全绿），**9 个破坏点全部按预期变红**。

`WatchdogSelfCheck`（退避序列）仍 OK；Go 侧 19 个包全绿。

## v1.35.19（2026-11-19）

> 三批上游合并（`27b7458` → `d40d4b8`，共 **59 条**）+ 一个面板可用性修复
> + 一个**我们自己带进来的安全回归**。中间所有批次都只合进 main、没有发版，
> 这个版本一次收口。

### 面板：管理员密钥生成后可复制（#172）

`1.35.16` 加的「设置管理员密钥」弹窗有个致命 UX 缺陷：点「随机生成」之后，48 位 hex 只
存在于两个 `type=password` 的框里 —— 看不见、Android WebView 里选不中、没有复制按钮，
一关弹窗就永久丢失。而提示文案本身还在引导用户点「随机生成」。

- 新增明文块（`user-select: all` + 等宽换行）+ 「复制」按钮，复制失败时提示长按手动全选；
- 两个输入框各加「显示 / 隐藏」；
- 取消后重进不再清空（框里与明文块都还在）；
- 保存成功后**不立刻关窗**：明文、复制按钮、后端那句「丢了只能改 config.json」都留在眼前，
  主按钮变成「我已保存」；
- 后端返回的 `note` 终于被用上了（`#admkNote` 此前是死代码，零引用）。

### 上游 2026-11-17（4 条 + 3 个修复 PR）

上游三条都带着已确认缺陷、并已开修复 PR，按「基础提交 + 修复 PR」的形态搬：

- **工具结果早于调用 → 11148**：新增 `reorderEarlyToolResults`，管线 `merge → reorderEarly
  → repack → cleanup`。归属判定用 #254 口径（按最近未应答声明配对）—— 本仓缺 id 时按轮内
  下标补 `call_0`，跨轮复用 id 成立，基础版会把第一轮结果吸到最后一轮，**比不修更糟**。
  `merge` 必须排在 `reorderEarly` 之前：反过来的话早到结果会插到两条相邻 assistant 之间，
  `merge` 判「不相邻」跳过，deepseek 实测回 503/11148。
- **换段改异步**（#263 补齐）：换段请求放 goroutine，等待期补 SSE 注释帧，客户端不再在整个
  TTFB（3~30s）里零字节被 idle 超时掐断；`Close` 回收在途换段；**首段零数据帧时不补保活**
  （否则 200 已提交，救援段首帧报错就换不了号，首帧否决作废）；换段失败落决策链下一条。
- **任务中心实时卡**（#259 九个问题）：新增 `GET /panel/api/tasks/live`，60s TTL、
  `fresh=1` 有 15s 下限、同一时刻只跑一轮、单请求最多等 25s 后回上一份快照。默认 2 分钟一轮
  —— 上游原默认 45 秒下，每多 45 个启用账号就是 1 次/秒的持续上游请求。

### 上游 2026-11-18（52 条，含 #251 #252 #257 #245）

- **`/v1/responses` 保真回放思维链（#252）**：`convertInputItems` 把 `type="reasoning"` 整项
  丢弃，多轮长任务里模型看不到自己上一轮的思考 —— 这就是「越干越笨 / 反代降智」的根因。
  现在暂存 + 前瞻归属挂到后继 assistant 的 `reasoning_content`，边界清空不跨轮泄漏。
  配套：Chat 形状的 tool 结果重写回 `function_call_output`（`tool_call_id` 不再丢）、
  回放跳过托管工具回执（不造空 user）、compaction 摘要封顶 32 KiB 且不送密文。
- **tools schema 深度规整 + 11129/11152（#251）**：断掉「11129 当通用 4xx → 多轮换号 →
  每个健康号记一次连败 → 触发 degrade_threshold → 全池降权 → 后续全 503」这条链。
- **`X-Client-*` 三头（#257）**：国内版补 `X-Client-Version/Product/Platform`（5.11.3），
  小程序口径撤掉桌面端三头。顺带修掉 `fetchV3ConfigModelMap` 两处真实偏差：漏发
  `X-Request-ID`、多发 `X-CodeBuddy-Request`。
- **救援判据**：聊天文风不再当预告句救、英文现在分词旁白照救、「已完成」出口、
  枚举化诊断 `rescue_trace`（默认关）。
- **首帧请求级错误**：`FrameKind` 改 code 优先；请求级错误不记账号故障、不解绑粘性、
  观测标 400。真实最常见的 11129 是 HTTP 400，那条路径本来就即刻 400（上游只打 1 次、
  三号连败计数为 0）。

### 上游 2026-11-19（3 条）

- **免费端点进请求台账（#275）**：`/v1/search` `/v1/fetch` `/v1/embeddings` 此前在面板上
  **完全不存在**（8 天 22573 条归档里一条都没有）。准入标准从「会不会扣积分」改成
  「任何被代理到上游的 POST」。
- **救援开关 + 自报身份（#273）**：`features.narration_enabled`（默认 true、热生效）；
  两条 nudge 加 `【wb2api 网关自动续写·非用户消息】` 前缀。这条救援往对话里插的是
  `role=user` 指令，实测被 agent 客户端当成「用户批准」跑了 9 分钟工具调用。
  面板新增「今日救援」计数。
- **选号失败成因拆解（#276）**：503 的 `gateway_hint` 直接带
  `no_pick{total=… reserve=… floor=… tried=…}`，不用登服务器翻日志就知道该充钱、
  调阈值、提并发还是等冷却。

### 修 #261 安全回归（我们自己带进来的）

`09189a5`（11-16 那批）把「等用户回话」改成只看末行，于是「确认请求 + 后面跟草稿
（收件人/主题/清单）」这种形态末行没有措辞 → 救援带着「直接执行它」续写 →
**模型把发送 / 删除做掉了**（#209 事故形态）。

已改成：明确对用户说的话**整段**认，deliberation 类按三种位置认（末句 / 末尾问句且其后
只剩无句读草稿 / 措辞后紧跟我-你）；toolonly 恢复整段认。

### 新增开关

| 键 | 默认 | 作用 |
|---|---|---|
| `features.narration_enabled` | `true` | 预告式收尾救援总开关；关掉后网关不再往对话里插 user 消息 |
| `WB2A_RESCUE_TRACE=1` | 关 | 救援判据枚举化诊断（只记枚举码，不落请求内容） |

### 验证

- 全量测试 → 19 个包全 PASS
- `WB2A_PARITY=1`（官方头对拍严格门禁）→ PASS，差异 0
- `gofmt -l internal cmd` → 无输出
- 本版累计 **20+ 组变异验证**（改坏 → 必红 → 还原），覆盖 schema 规整、11129 分类、
  首帧请求级、reasoning 回放、tool_call_id、管线顺序、保活、Close 回收、救援判据、
  选号拆解、管理员密钥明文

## v1.35.18（2026-11-16）

> 原生控制台三项（issue #167，三条互不依赖）：**跟随系统深浅色**、**用量页柱状图**、
> **账号池积分到期提醒**。前两条的瓶颈都不在后端 —— 到期字段与用量时序后端早就在返回。

### 1. 原生控制台跟随系统深浅色

- `Theme` 的调色板从 `static final` 改成**可变 static** + `apply(ctx)`：全仓 700+ 处
  `Theme.XXX` 引用，改成「按 uiMode 返回调色板」的方法要动每一处；换成可变字段只动声明，
  调用点一行没改。
- 新增浅色令牌。**不是深色的反色**：玻璃卡在浅底上会发灰，所以卡片改半透明白、叠加层与
  描边改成低透明度黑、强调绿压深到 `#15A34A`（`#22C55E` 在白底上做前景只有 2.3:1）。
- 设置页新增「外观」：跟随系统 / 深色 / 浅色，默认跟随系统。手动覆盖走 `setTheme()`，
  否则系统绘制的部分（对话框、Toast、滚动条）会跟界面反着来。
- 新增 `res/values/themes.xml` + `values-night/themes.xml`：清单从固定的
  `Theme.Material.NoActionBar` 换成 `@style/AppTheme`，跟随系统由资源限定符成立。
- 三个 Activity 的 `configChanges` 去掉 `uiMode`，系统切主题时正常重建。
- **修掉一处隐患**：`MainActivity` / `ConfigActivity` 曾把颜色复制成自己的
  `static final`，那会让切换后一半界面仍是旧色 —— 改成可变别名 + `refreshThemeAliases()`。

### 2. 用量页时间分布柱状图

- 新增 `BarChart`（Canvas 自绘，与 `Sparkline` 同路子，零依赖）：柱状 + 基线 + 稀疏 x 轴
  标签，左上角标最大值。
- 数据源是 `/panel/api/usage` 的 `series`（**后端早就在返回**，日桶 + 小时桶拼成一条），
  网页端 `renderUsageChart` 消费的就是它。
- 指标可切请求 / TOKENS / 积分。**24H 只取小时桶、其余只取日桶** —— 混着画会把同一段画两遍；
  小时桶只保留 7 天，所以 30D 本来就没有小时点。

### 3. 账号池积分到期提醒

- 口径与网页端 `renderExpirySnapshot()` 一致：按最早到期升序、色点 ≤3 天红 / ≤7 天黄 /
  其余绿、日均需耗 `ceil(剩余 / max(1, 天数))`、天数按**日历日差**算。
- 「检查」拉逐包明细（`svc.packages()`）并给「7 天内到期合计」；不走系统通知 —— 卡片本身
  就是提醒。
- 解析注意：`credits_earliest_expiry` **永远有值**（Go 的 `time.Time` 是 struct，
  `omitempty` 对它无效，无到期时是 `0001-01-01T00:00:00Z`），所以判定看「年份 < 2000」，
  不能只看字符串空不空。日期只取前 10 个字符，不碰 RFC3339Nano 的纳秒位。

## v1.35.17（2026-11-16）

> 补 `1.35.16` 剩下的那一半：**Android App 注入的面板密钥也要跟着换成 admin_api_key**。
> 服务端能设了，但 App 每次加载仍把客户端 key 注进 localStorage，配好管理员密钥的部署
> 会陷入「首屏 401 → 弹密钥门 → 敏感操作还是 403」的循环。

### Android App：注入面板密钥时优先 admin_api_key

- `MainActivity.readPanelKey()`（新）：读 `config.json` 的 `admin_api_key`，没有才回落
  `api_key`；`injectKey()` 改用它。没配管理员密钥的老部署行为完全不变。
- `PanelApi.key()`：同样优先 `admin_api_key` —— 原生控制台（账号列表 / 任务 / 配置）
  走的就是这条通道，只读 `api_key` 会每次请求 403。
- **`copyApi()` 不动**：复制给下游客户端的那份仍是 `api_key`。换成管理员密钥等于把
  面板管理权发给所有客户端 —— 那正是 P0-1 要修的形态。
- 文案：注入失败与状态条提示从「拿不到 api_key」改成「拿不到密钥（admin_api_key / api_key）」。

## v1.35.16（2026-11-16）

> 一个补丁版本，只修 `1.35.15` 带出来的一个可用性问题：**面板没有设置 `admin_api_key`
> 的地方**。P0-1 把面板的管理接口锁上了，却把钥匙留在了屋里。

### 面板：管理员密钥自举

`1.35.15` 里，没配 `admin_api_key` 的部署在敏感接口上一律 403（导出凭据 / 读写配置 /
导入 / 登录 / 账号增删停改），而「配 `admin_api_key`」本身要写配置 —— `POST
/panel/api/config` 正好也在被拒名单里。老用户升级后打开面板，除了只读页什么都点不动。

- **面板顶部横幅 + 设置弹窗**：随机生成或自己填（≥16 位）→ 保存，**即时生效、无需重启**。
  保存后当前会话自动切到新密钥并重拉一轮（否则敏感接口继续 403，用户会以为没保存成功）。
- **新端点 `POST /panel/api/admin_key`**：只接受**回环**来源。能打到 `127.0.0.1` 的人
  本来就有本机的执行权（Android App 的 WebView 正是走 `127.0.0.1`），而远端的客户端
  key 持有者打不到；只看 `RemoteAddr`，**不看 `X-Forwarded-For`**（那个头客户端可写）。
- **已配过即关闭**（409）：轮换走设置页，否则拿到下游 `api_key` 的人能随时把管理员的
  key 顶掉。密钥校验：≥16 位、无空白/控制字符、且不能等于下游 `api_key`（那正是 P0-1
  的原始形态）。
- **403 分岔**：还没配 → 引导去「设置」；已配 → 提示当前会话用的是旧客户端 key，去
  「输入」。不区分的话，已配好的部署上会弹出一个必然 409 的设置窗。
- 启动 WARN 从「请设一把独立密钥后重启」改成两条可执行出路（本机横幅 / 改 `config.json`）。

远端（反代 / 局域网）打开面板的用户仍走 `config.json`：

```json
{ "admin_api_key": "<16 位以上随机串>" }
```

### 已知遗留

Android App 的 `PanelApi.key()` 读的是 `config.json` 里的 `api_key`（客户端 key），配好
admin key 后 App 每次加载仍会把客户端 key 注入 localStorage → 首屏 401 → 弹密钥门
（输入一次 admin key 即可，但每次启动都要来一遍）。正确修法是让它优先读 `admin_api_key`，
属 Java 层改动，留作下一轮。

## v1.35.15（2026-11-15）

> 45 个 PR / 47 个提交。两条主线：**上游 62 条全部合完**（`7a48d72e` → `7dcae8ed`，21 批），
> 以及**按 962KB 代码审查报告修完 P0 + P1 精编 37 条 + P2 338 条**（13 批）。
>
> 继续 1.35.x 补丁线而不是跳 minor：这一版的主线是安全与稳定性修复，不该被
> 版本号策略卡住。minor 留给功能面有实质扩张的那一轮。

### 安全（升级的主要理由）

- **面板门禁改用独立的 `admin_api_key`**（审查 P0-1）：此前面板客户端 key 直接当池管理 key 用，
  一个泄漏的客户端 key 就能读全池凭证状态、改账号、清冷却。现在两者分离，未配 `admin_api_key`
  时按旧口径回落并在启动日志里提示。
- **显式会话键按调用方隔离**（A5）：`conversation_id` 由下游直接给出时，不再跨调用方共用同一账号绑定。
- **视频 / 3D 任务按调用方归属**（A6）：任务 id 只对提交它的调用方可见，不再能拿别人的 id 查结果。
- **A1 / A2 / A3 / A8 四条**：路径穿越、越权读取、错误回显上游原文、`/metrics` 无鉴权。
- **面板配置读取打码 + `Cache-Control: no-store`**：`/panel/api/config` 不再回明文 key；
  前端把打码串原样提交回来视为「没改」，不会把真 key 覆盖成 `•••redacted•••`。
- **夹具与台账脱敏**：真机 uin / 第三方路径 / 加密 key 不再出现在仓库与公开台账里。

### 上游 62 条（21 批）要点

- **风控与选号**：连坐阈值改成「本域可用号数的 1/10」（下限 2），暂停 30 秒起、2 倍退避到 10 分钟，
  平静 30 分钟清零——340 个号的池子不再因为 2 个号出事就整站 503；免费号事前不派「免费调不通」
  的 exclusive 模型；账号目录热重载不再清空整池、不覆盖刚刷新的令牌，移出的号改为暂存；
  额度窗口探针（`schedule.window_probe_enabled`，缺省关）。
- **流式与会话**：首帧心跳收进 `StreamHint` 同协程写；粘帧（一帧里粘了多个事件）拆开解析；
  安全续写在裁决前不漏任何字节，截断/断流/报错段不采纳；已写出 error 帧就不再补截断终态；
  逐帧 flush，流不再慢一拍；粘性键掺入调用方 `user_id`，不同下游用户不再撞同一账号。
- **记账**：续写/救援的每一段 usage 纯求和后记账（此前只记末段，中间段白送）；视频扣费幂等；
  到期日「按计量周期推算」的标记一路带到面板并单独限频告警；`total_results` 只扣丢弃数；
  `IsPaidUser` 缺失记为未知（此前落成已知免费，exclusive 闸门会误排付费号）。
- **端点**：混元 3D 全量（`/v1/3d/*` + MCP `generate_3d`/`get_3d_task` + 临时云凭证自动签发）；
  Anthropic `output_config.format=json_schema` → `response_format`；6020/6021 排队先在请求内等一轮
  （`features.busy_retry`，默认开）；DeferredToolCall 残缺参数修复（默认关）；根路径 302 到 `/panel/`。
- **面板**：新增**模型规则页**——命名的一组模型 + `deny`/`allow` 模式挂到账号上即刻生效，
  多条规则 deny 取并集、allow 取并集、并存时 deny 优先，模型名可带 `cn:`/`global:` 前缀；
  余额趋势对失效账号用灰线且不占色板序号；活动领奖加护栏（限定账号、互斥、限速、断开即停）
  并回读 `claimed_at` 才算入账；授权链接二维码升到 v9、补 `loginSessionId`。
- **鉴权**：支持 `$wbEncrypted` 加密 auth 文件，回写时保持加密并保留桌面端字段与类型；
  拒绝把明文快照写进加密文件（`ErrEncryptedDowngrade`）。

### 代码审查修复（P0 1 条 / P1 63 条 / P2 338 条）

- **崩溃、死锁、泄漏**（C1/C2/C3/C7/C8）：nil map 写、锁内 panic、goroutine 泄漏、
  `ReadString('\n')` 无行长上限、`closeTruncatedJSON` 把半截字符串补成「真值」。
- **状态与资源**（C4/C5/C6/B4）：积分闸覆盖 embeddings / search / fetch / 3D；无 token 的扣费不丢；
  贵端点占在途名额；`usage` 小时桶 7 天 / 日桶 90 天分层保留。
- **调度族锁（E4）**：同一账号的签到 / 旅行 / 成长任务此前有 7 个旁路入口能并发进，
  现在统一走 `TryBeginAccountTask`。
- **性能**：`pool` 落盘 IO 移出写锁（`snapshotLocked` 只做内存快照，写盘无锁）；
  上游劣化滑窗改固定桶计数，不再随流量变慢。
- **SSE 四条**（D2/D3/D6/D7）：终态只写一次、`finish_seen` 与注释帧分家、meta 行不跨事件、
  半行缓冲。
- **各包零散修复**：`session` 会话表上限 20000 + GC 后不再写表；`redisstore` 写超时与失败计数、
  `SaveState` 永不丢；`proxypool` 拒内网地址、导入上限 5000 节点 / 4MiB、SOCKS5 握手超时；
  `upstream` 响应体读取上限、8MB 行长上限；`panel` 日志轮转不再无界增长。

### 行为变更（升级前看一眼）

- `panel_log_max_mb` 现在**也**限制单日日志总量（×4，夹在 [64MiB, 512MiB]）。
- 用量保留：小时桶 7 天、日桶 90 天（此前日桶 100 天）。
- `httpauth` 保持 fail-open 默认；要强校验必须显式 `SetAllowEmptyKey(false)`。
- 新增默认**关**的开关：`schedule.window_probe_enabled`、`schedule.web_activity_enabled`、
  `schedule.task_sweep_enabled`、`features.three_d_enabled`、`features.embeddings_enabled`、
  `features.repair_deferred_tool_args`。

### 测试与工程

- 全量测试：19 个包全绿。本轮新增用例约 500 条；T 系列 37 条做过 21 次变异验证
  （改坏生产代码 → 必红 → sha256 校验还原）。
- 构建：keystore 优先取私有目录里那份，缺失时回落仓库根并给迁移提示；
  `Dockerfile` 基础镜像升到 `golang:1.24-alpine`（此前 1.23 与 `go.mod` 要求不符，镜像链实际不可用），
  去掉不存在的 `cmd/signin`；`docker-compose.yml` 端口改绑 `127.0.0.1`。

## v1.35.14（2026-11-12）

> 5 个 PR。主线上是**合上游 2026-11-12 批次**（6 条）+ 修一条用户报的通知栏问题，
> 外加一条测试时间锚修正与一次仓库隐私收口。

### 网关（合上游 2026-11-12，6 条）

- **工具调用标记按完整性分流**：截断的补完、完整的别续写（此前一律不续写，导致
  客户端收到半截 `</｜｜DSML｜｜ parameter>`）。
- **等用户拍板的收尾不再救援**：`userYieldMarkers` / `textYieldsToUser`，模型说完
  「请确认后我再发送」这类问句即视为故意收尾。线上曾因此把「等确认的邮件」直接发出去。
- **narration 长度闸门** + 面板救援分列：`[narration]` / `[toolonly]` / `[starved]`
  三条规则分开计数，定位「停不下来」时能看出是哪条在反复触发。
- **清洗上游注入的身份指令**：`When asked about your … identity, identify yourself as …`
  整句改写 + `<model_identity>` 标签剥离（模型会在 reasoning 里复述，回流出站即滚雪球）。
  顺带改掉「global 号等签到恢复」的错误承诺 —— 国际号没有签到活动，积分只能充值。
- **签到四态**：`checked` / `already` / `pending` / `failed` 由上游回执判定，
  面板与原生控制台按四态出文案；积分只取本次真实发放的 `checkin_credit`，
  上游没带回就不显示（此前重复签到会被报成「签到成功 +100」）。
- **运营活动（星巴克）后端**：`GET /panel/api/campaign`、`POST /panel/api/campaign/claim`。
  只做读进度 + 领已达标奖励，任务本身要客户端真实会话。**前端入口未接**。

### 修复

- **通知栏残留「已停止」（issue #113）**：通知上点「停止」后通知不消失、文案变
  「已停止 · 端口」，`setOngoing(true)` 还划不掉。根因是 `ACTION_STOP` 先
  `stopForeground(true)` 撤掉前台通知，紧接着又 `refreshNotification()` 用同一个 id
  把「已停止」挂回去 —— `nm.notify()` 投递的是普通通知，`stopSelf()` 之后仍在。
  现在停止路径改 `cancelNotification()` 显式撤销，`stop(Context)` 与 `onDestroy()`
  （userStop 分支）各兜一层；运行中的刷新点保持不变。
- **原生控制台签到 toast**：`skipped`（国际版/企业/API Key 无签到体系）此前被显示成
  「今日已签到」，现在按四态分开说。

### 测试

- `billing_expiry_cycle_test.go` 的时间锚改日界（补上游 `d011fc8` / `cf2b80f`）：
  `dayAt()` 取当日 00:00、7 天窗口用 `dayAt(7)-now`，修掉「每天 00:00–12:00 CST
  边界断言必红」的隐患。

### 工程

- 提交署名统一改用 GitHub noreply，文档里不再出现个人邮箱（公开仓库不留个人信息）；
  维护者笔记 写明历史旧邮箱的现状与清理代价。

## v1.35.13（2026-11-11）

> 自 v1.35.12 起 34 个 PR。这一版的重心是**手机端**：原生控制台从零做到覆盖网页
> 面板全部功能，随后整层重做视觉，并把「界面」与「网关连接」拆成两层；收尾阶段又
> 把「一键完成」改成异步、把任务弹层按状态分组、把源码与测试分开。网关侧另有上游
> 批次合并、运行日志落盘/导出、账号目录热重载等。

### 回退：液态玻璃材质

- 已撤回 PR #110 的液态玻璃层（极光采样 + AGSL 棱边折射 + 浮层导航）：真机上边缘
  折射会把小字号文字拉出轻微色散，滚动时玻璃的对比度也不稳，先回到原来的玻璃拟态
  （半透明卡 + 1px 冷边 + 底部线性导航）。
- 实现完整保留在 PR #110（`6fc6d12`）里，要再试直接从那个分支取回，不需要重写。

### 原生控制台（Java + Go 后端不变）

网页面板不再是唯一入口：应用内自带原生控制台，数据全部走同一套 `/panel/api/*`。

- **账号池**：状态点 + 标签（国际/企业/KEY/强制类型）、积分/成功/失败/在途四列、
  行内动作（签到、余额、任务、暂停、更多）。
- **账号动作**：签到、余额（显示真实数值）、探活（只读判封禁）、备注、分组、
  账号类型（自动 / 强制企业 / 强制个人）、模型开关（逐模型勾选，永久写入 state.json）、
  清空任务跳过名单、导出/导入/登录添加、API Key 添加。
- **数据页**：积分构成（逐包剩余/面额/到期）、余额趋势（自绘折线 + 窗口内净变化）、
  开学季券码（可选中复制）。
- **用量页**：24H/3D/7D/30D，总计 + 按账号/按模型前 N。
- **模型页**：价格、限时优惠（生效价 + 原价）、思考/图片/工具能力标记。
- **任务页**：队列（运行状态/条目/并发）、作业历史（完成/失败/跳过/更新时间）。
- **一键完成改为异步**：服务端 `?async=1` 立刻 202 + 作业 ID，流水线在后台跑，
  客户端轮询 `accounts/{uid}/tasks/job` 拿「当前项 / 已处理项数」。此前是同步请求，
  整条流水线期间客户端通道被占住，全站一个数据都刷不出来（点开一键完成就卡死）。
  任务页顶部新增执行中横幅（当前项 + 进度条），跑完自动变「上一轮：成功/跳过/失败」。
- **积分任务弹层**：先给总览（已完成 N / 总数 + 进度条 + 可领分数），再按
  可领取 / 进行中 / 未开始 / 未解锁 / 已完成 分组，能动手的排前面、已完成沉底；
  每张卡用描边色 + 前置勾 + 状态胶囊 + 进度条四层信号区分状态，不必逐条读文字。
- **日志页**：运行日志（频道筛选 + 自动刷新）、请求日志（100 条，点行看详情：
  request_id、降级模型 `→`、缓存命中、工具调用、来源 IP/UA、会话上下文），清空归档。
- **设置**：常用开关 + 「全部配置（高级）」—— 按 `config.json` 的 JSON 类型自动生成
  控件（bool→开关、number→数字、string→文本、数字数组→逗号分隔、结构体→JSON 弹窗），
  保存整份回传，需要重启的字段由后端 `restart_required` 回显。
- **网关与保活**：状态块（保活/省电/图层/自愈/系统重启）从首屏移入二级页，
  带重启网关、复制密钥、保活设置、网页面板入口。

### 界面重做（ui-ux-pro-max 设计系统）

- 令牌：`#0F172A` 背景 / `#1B2336` 玻璃卡（1px 冷边）/ `#22C55E` 强调 /
  Fira Sans + Fira Mono（随包，离线可用）。
- 导航：底部 5 项（账号·概览·数据·日志·更多），二级页从「更多」进入；
  旧版 8 个横滑 tab 取消。
- 弹层：锚定下拉（账号「更多」）+ 底部玻璃面板（单选/确认/自定义内容），
  取代系统 AlertDialog 的灰色列表。
- 命中区：按钮 48dp、胶囊 40dp、图标按钮 44dp；图标为 8 个自绘 VectorDrawable。

### 工程结构（源码 / 测试分离）

- 新增 `tests/`：Go 单测入口（原 `patches/test.sh` → 测试入口）、App 侧自检
  （`tests/android/{WatchdogSelfCheck,GwConfigSelfCheck}.java`）。
- 新增 `dist/`：APK 产物统一落这里（打包脚本 写入、发布脚本 取附件），
  仓库根不再出现 `.apk` / `.idsig`。
- `.up_files` → `docs/upstream-file-list.txt`；新增 `docs/LAYOUT.md` 说明每个目录
  放什么、新增文件该往哪放。
- Go 的 `*_test.go` 仍与被测包同目录：`go test` 的包加载规则要求如此，搬走只能改成
  黑盒测试并丢掉对未导出状态（锁 / 队列下标 / 计数口径）的断言。约束与替代方案写在
  `tests/README.md`。

### 分层重构

`PanelApi`（传输）→ `PanelService`（路径/解析/模型，零 view 引用）→ `Console` /
`ConfigActivity`（纯界面，零 HTTP、零 JSONObject）。接口加字段只改数据层。

### 网关与上游

- 合上游 11-09 / 11-10 批次：预告式收尾续写、32k 长文续接、空 text 补位、
  flush 批处理、粘帧拆分、工具轮安全续写、出口级失败归因。
- 运行日志按天落盘 + 区间导出 ZIP；账号目录热重载（auths/ 增删改免重启）。
- 选号策略可配（加权/轮询/顺序）+ 上游劣化滑窗告警。
- 资料接口平铺响应与空昵称兼容；导入形态兼容。
- 新增 `GET /panel/api/accounts/{uid}/models_off`（只读模型开关清单）。

### 修复

- 「强制个人」未真正生效（企业会话第二层判据）与任务弹窗被拉长。
- 动作后整页弹回顶部（ScrollView 重建丢失偏移）。
- 日志频道筛选恒高亮「全部」（旧筛选栏未清理直接叠加）。
- 点余额只回「完成」而不显示数值。
- 冷启动抢跑端口探测/接口请求（改为网关启动中重试）。

## v1.35.12

> 8 个 PR。主线两条：**长回答不再停在半句**（截断自动续写），以及把上游那批
> 配置能力补齐（补领清扫 / 账号级路由 / 两个缺省关的开关 / 脱敏作用域）。

### 截断自动续写：长回答不再停在半句

上游对单次响应有硬上限（实测 `cn:deepseek-v4.1-flash` = 32000 输出 token，请求显式
50000 也被夹回 32000）。Codex 这类不带输出限额的客户端，写大文件/长分析会在 32000
处被截，旧行为是报 incomplete 让客户端重试 —— 而重发几乎不带前段输出（≈重新生成）。

现在网关在帧级把截断点接上：同账号同模型补发「已输出内容作 assistant + 续写指令」，
续写帧接进同一条流，终端帧被吞、usage 跨段合并，客户端只看到一次连续输出。

判定表：

| 形态 | 处置 |
|---|---|
| 未带输出限额 + `finish=length` | 续写 |
| 带了限额（Claude 客户端每回合都带） | 不续，两个例外：思考吃光预算（think ≥ 本段 50%）/ 网关抬过额度 |
| 工具调用分片在场 | 不续（拼接残缺 JSON 比不续更糟） |
| 上游断流（无 finish、无 `[DONE]`） | 盲重试一次（幂等），主段同样给 |
| 客户端已断开 | 发请求前就拦掉，不白烧额度 |

闸门：段数上限 8（防套娃），真正的闸门是**累计输出 token** = 本轮档位下限 × 4
（无下限兜底 32768）。固定「最多 3 段」时低档位写到 9414 token 仍是半句。

同批还修了两件相关的事：上游偶发把整段思考当正文下发时，正文里的 `<think:SUF>`
会拆回 thinking 块（Anthropic 客户端只认 `content_block.type=thinking`）；高档位
思考把同一份额度吃光时，出站前按档位抬 `max_tokens` 下限（4k/6k/8k/12k/16k），
续写段与救援段继承同一份下限。

### 补领清扫：达标未领的奖励不再挂着

任务进度是**异步**计分的：新号自动跑那一刻待办往往还没达标，成长队列一天才跑一次；
白名单外的码更是永远进不了队列。于是「已达标、未领取」的奖励会一直挂着直到下次有人
手动执行同一任务。

现在有分钟级清扫（`schedule.task_sweep_enabled`，缺省开，15 分钟）：只 accept 待接受的、
只 claim 已达标未领的，不跑行为链路。判据与任务中心一致（禁用 / 国际区 / 企业版零请求），
正在跑动作的账号让位；mp 专属码走 mp 领奖（Web 域对它们 400）。

面板的「立即补领」按钮与周期任务现在共用同一执行体（此前是两份实现，口径会漂移）。

### 账号级路由：保留积分 / 优先分层 / 占比分流

- `pool.reserve_credits`（缺省 10）：余额**已知**且 ≤ 阈值即停止接单，仍在池里照常签到，
  充值自动恢复。免费档豁免、余额没观测过的号不受影响；按域可覆盖。
- `pool.account_priority`：小 = 先烧。配了的号构成「先烧层」，层内可用时其余号不接单，
  层内烧空/冷却/停牌后自动让位。
- `pool.account_share`：同层按归一化比例分流量（70/30）；全不可用时回到加权路由。
- `pool.credit_floor_max_rate`：触底号上放行目录倍率 ≤ 该值的便宜模型（0.2 = x0.11 放行、
  x1.62 仍拦），让新模型跑出第一笔账本。

`/status` 透出 `reserve_blocked` / `priority` / `share`，uid 打错时这三个值恒 0，配置能自证。

### 两个缺省关的开关

- `features.embeddings_enabled`（缺省 false）：`/v1/embeddings` 现在真的有关闸了
  ——关着回 `403 embeddings_disabled`（不是 404：「功能存在、只是没开」与「没有这个协议」
  要能区分）。此前文件头注释写着默认关，代码里没有任何闸。
- `schedule.web_activity_enabled`（缺省 false）：国际版网页活跃腿此前**无条件跑**，每个
  国际号每天建一条真实网页会话、占一条活跃名额（上限 10，漏收尾永久少一条）。而每日
  30 积分的判据是活跃上报本身，这条腿不是必要条件。

### 脱敏作用域：不动用户自己写的内容

`features.sanitize_brand_scope`（缺省 `all`，与旧行为逐字节一致）。

- `all`：身份类规则（品牌词 / 身份句式）作用于所有消息角色；
- `identity`：只改 system/developer，user/assistant 原样透传 —— 用户在对话里写
  「DeepSeek Harness」，回看历史不会再发现词被网关改过（实测 user 里的品牌词不触发
  上游 11‑-128）。工具描述恒按身份口径处理（它与 system prompt 同源，漏了就是拦截面）。

### 观测与小旋钮

- **请求记录区分降级前后模型**：`model_eff` 落到归档与流水行，筛选同时匹配请求模型与
  实际模型，面板显示 `请求 ⤳ 实际`。6004 降级不再事后不可见。
- **账号级后台任务作业记录**：每账号一条最新作业（当前项 / 完成·失败·跳过数 / 逐项结果），
  落盘 `<state 同目录>/task-jobs.json`；**重启后把上次没跑完的作业如实标 interrupted**，
  不装作还在跑。新增 `GET /panel/api/tasks/jobs` 与
  `GET /panel/api/accounts/{uid}/tasks/job`。
- `schedule.growth_concurrency`（缺省 1，上限 4）：定时成长队列也能调并发（此前写死 1，
  面板手动入口却能选）。
- `panel.poll_interval_sec`：面板自动刷新间隔可配（0 = 5s，负值 = 关闭自动刷新）。
- `WB2API_PPROF`：设了才起独立的 pprof 监听，默认不存在。

### 工程

- `patches/test.sh` 补 `CGO_ENABLED=0`：不带它时一半包在编译期因 cgo 失败（
  `fork/exec aarch64-linux-android-clang: permission denied`），与改动无关却极易误判；
  失败分支改为先打印失败用例名。
- 修掉一条从 11-08 起假红三次的测试竞态（`TestImportCockpitNewAccountSkipsVerify`
  把任意上游请求都算成凭据刷新，而导入后的异步激活走同一台假服务）。

### 不移植

本版逐项对照了上游整棵树（文件清单、包清单、面板路由、配置结构体字段、main 装配点）。
仍未移植的：代理池（明确排除）、`internal/updater`（原生二进制自更新，APK 不适用）、
`wbencrypted`（需桌面 at-rest 密钥）、`jsonscan` 与 `timing`（性能/观测等价重构）、
`cmd/signin`（本地有 `signin.sh`）、盲盒消费（要新接两个上游端点）。
理由都记在 `workbuddy2api-panel/UPSTREAM-MERGE-LEDGER.txt`。

## v1.35.11

> 两件事：**国服个人号被判企业版**（签到 / 成长任务全被门控）修掉了；
> 上游 11-08 批次里「11134 供应商过载别罚号」「上游断流别伪装成正常收尾」也合了。

### 修复：企业版误判（会误伤所有人）

国服个人号也会带一个 `enterpriseId`（个人空间/默认租户），而旧判据是
`enterpriseId != ""` —— 于是**任意账号**都被判企业版：面板挂「企业版」标签，
签到 / 成长任务 / 连登管家 / 猫猫旅行全部被门控，用户看到的就是「所有号都不签到了」。

判据改成官方 CLI 那套（`@tencent-ai/codebuddy-code` 2.181.0 反查）：

- `account.type == personal` → **个人号**（即使带 enterpriseId）；
- `type ∈ {ultimate, exclusive}` → 企业版；
- `type` 缺失（旧 auth 文件）→ 回落 `enterpriseId`；
- `enterpriseId` 的占位值（`"0"/"null"/"nil"/"none"/"false"/"undefined"/"personal"/"个人"/"无"/"-"`）
  一律视为**没有**企业身份（读取时归一，旧文件重启即纠正）。

顺带：登录时账号信息端点**两种形状都认**（扁平 与 `{account:{…}, auth:{…}}` 会话形），
`type` 随登录 / 导入 / 导出全程携带，迁移后判定不会翻转。

### 上游 11-08 批次（17 条，合 3 条）

- 🛰️ **11134 供应商过载**：不再按 5xx 罚号（原来熔断 3 次就 30 分钟冷却，高峰期整片
  健康号被打进冷却），也不再换号 —— 换号撞的是同一个 provider，还会打断会话粘性的
  账号级前缀缓存（同号命中 97–99% vs 换号 0–12%）。等待口径取 `retry_policy.retry_after`，
  末端 429 + `Retry-After`
- ✂️ **上游断流不再伪装成正常收尾**：既没 `[DONE]` 也没 `finish_reason` 就 EOF 时，
  补一帧 `finish_reason=length`（chat=length / responses=incomplete / messages=max_tokens），
  客户端据此知道「被截断」而不是「说完了」
- 🔍 上游错误 WARN 的 body 截断 200→512：`retry_policy` 的值不再被切掉（`Error.Msg` 仍 200）

不移植 14 条（`continue.go` 续写、`wbencrypted` 加密 auth、reqlog `model_eff`、
面板像素修补、autobot 清单），理由记在 `workbuddy2api-panel/UPSTREAM-MERGE-LEDGER.txt`。

### 工程

- **提交改走 PR + CI 绿了才合并**（维护者笔记 §5）：main 不再接受直推
- 签名身份备份到私有仓 `adeahejshshsh/workbuddy2api-signing`（keystore + 口令 + 证书 +
  恢复步骤），避免再发生 v1.35.10 之前那种「密钥永久丢失」

## v1.35.10

> 换签名 + 换包名的一版：旧签名密钥永久丢失，新包 `com.workbuddy.api` 可与旧包共存。
> 同时把上游 11-07 的两批提交（13 条）吃完，并补上「导出 → 导入凭据」这条迁移闭环
> —— 旧包私有目录搬不过来时，这是唯一不依赖 root 的路。

### 破坏性变更：换签名 + 换包名

- 包名 `com.dsh.wb2api` → **`com.workbuddy.api`**，应用名 `WorkBuddy API`
- 新签名密钥（keystore 与口令都在 `.gitignore` + 推送排除清单里，永不入库）；
  旧包**无法覆盖升级**，但两个包可以同时安装，便于过渡
- 旧包的账号/配置在私有目录里（`allowBackup=false`、无导出端点、非 debuggable），
  换包后搬不过来 —— 用下面的「导出 / 导入」闭环

### 新能力：凭据迁移闭环

- **导出**：`GET /panel/api/export/accounts`（走 Bearer 鉴权）。输出与导入**同构**的
  snake_case 数组，含 `refresh_token` / `device_token` / `realm` / 企业标识；
  只导有 refresh token 的号，`Cache-Control: no-store`，日志不记 token
- **落文件**：面板「导出已登录账号」由壳写进系统「下载」文件夹（MediaStore，
  API 29+ 免权限），文件名 `workbuddy-accounts-<时间>.json`；桥不可用时退回剪贴板
- **导入**：认三种形状 —— cockpit 导出（snake_case 数组）、本仓 `auths/*.json`
  （嵌套/扁平）、`{"accounts":[…]}` 包装；文件框支持多选（前端合并成一次上传），
  另有「粘贴 JSON」兜底
- **覆盖前求证**：导入会盖掉同名凭据，所以先跑一次 refresh 三态判定 ——
  只有 alive 才覆盖，dead / inconclusive 保留原凭据（上游 `e36ad07`）

### 上游 11-07 两批（13 条，合 8 条）

- 🃏 **`/v1/search` 卡片改写**：上游把答案引擎的富文本卡片混在 results 里（`url` 为空），
  DSH 插件一条不合法就整包作废；现在改写成同词检索链接（`29d9879`）
- 🚧 **11140 风控连坐**：中文「账号存在异常行为」此前只落软冷却 10 分钟、请求继续换号，
  一个请求能把整池送进风控；现在命中即停手，15 分钟窗内 ≥2 个号被限制则全池暂停
  （`upstream.restriction_hold_seconds`，默认 1800s）（`b494426`）
- 📦 **超限 413 前排空**：换成自己数字节的包装，超限先把剩余上传读掉再回 413 ——
  否则客户端还在上传，只看到 connection reset（`b494426`）
- 🐌 **慢上传告警**：读体 >3s 记一条 WARN（方法/路径/字节数/耗时），不含 body
  （`c6f953a`）
- 🎭 **兜底 system 去身份**：global 兜底 system 从「You are a helpful assistant.」改成
  只写行为约定 —— 身份句会被模型当成注入而拒绝执行（`e4e6f5c` / issue #187）
- 📄 README 补「Windows 常驻运行」章节（`df988aa`）；面板余额趋势控件接线用例（`f6335ce`）
- 不移植 5 条（在途名额用例 / 盲盒与 10105 自救 / `$wbEncrypted` 解密 / 两条 autobot
  清单），理由记在 `UPSTREAM-MERGE-LEDGER.txt`

### 修掉的坑

- 📎 **面板「选择文件」唤不起选择器**：WebView 需要宿主实现 `onShowFileChooser`；
  选完仍显示「未选择文件」则是 `content://` 读权限问题 —— 现在先复制进 App cache
  再交给 WebView
- 🧭 **导入页 UI**：底部不再挂「获取授权链接」；选文件与导入拆成两步（先看「已选 N 个」）；
  粘贴框纳入面板配色（原来是浏览器默认白底）
- 🛠 **脚本硬编码路径**：打包脚本 / 服务端重编 / `run.sh` / 面板样式注入
  改成按脚本位置相对定位
- 📝 README 两处过时说明（`max_body_mb` 早已加回，文档还写着「已移除」）

## v1.35.9

> 这一版是「把审查和上游一起吃干净」：上游 8 个提交（出视频 / MCP / 去水印）、
> 两份独立审查共 39 条发现全部落地。其中 **6 条是「仓库以为已经修好、实际没修」**。

### 三个新能力

- 🎬 **出视频**：`POST /v1/videos/generations`（缺省阻塞到出片，`wait=false` 秒回
  `task_id`）、`GET /v1/videos/{task_id}`、`POST /v1/videos/tasks`。任务→账号台账
  （进程内）：任务只对**提交它的账号**可见；收养来的外来任务可查但**不记账**，
  避免一个外部署的 `task_id` 污染成本账本。视频模型进 `/v1/models`
  （`video_generation: true`）
- 🔌 **MCP 服务端**：`POST /mcp`（JSON-RPC 2.0，无状态、无 SSE）。把生图 / 改图 /
  出视频 / 查任务包成工具面，Claude Desktop / Cursor / Codex / DSH 配一个 URL 就能用；
  工具内部直接调网关自己的 handler，换号 / 错误策略 / 记账 / 日志与 REST 同一条路径
- 🧽 **去水印**（`features.watermark_strip_enabled`，缺省关）：`POST /v1/images/
  strip-watermark` 把成品图底部纯白留白整条裁掉，右下角水印随之消失。纯本地图像处理、
  不扣积分；留白不足回 422 并给实测像素数（绝不硬裁）。随带修了「回读图片跟随重定向
  绕过域名白名单」的安全问题

### 六条「以为修好、其实没修」

- 🧾 **6004 降级后成本倍率不重算**：`modelRate` 在轮转循环**外**算一次常量，而
  `applyFallback` 会改 `curModel` —— 降级流量按原模型倍率记账，而这张账本是
  「哪个号在哪个模型上免费/收费」的唯一事实来源（costTier 与积分保底都读它）。
  CHANGELOG 里写着「改用 curModel」，但只改了 `delta.Model` 与 `NoteModelCost`
- 🧬 **`baggage` 头未清洗客户端输入**：`conversationId` 来自请求体，客户端塞个
  `"abc\r\nX-Whatever: 1"` 就让 `net/http` 报 invalid header value → 走传输错误分支
  → 判「网络抖动」→ 单账号池连续 5 次即降权出池 10 分钟。同函数族的另外四个会话头
  早就套了 `HeaderSafe`，这是第三处漏网
- 🧠 **面板默认档设成 `off` 时对所有模型塞 `thinking:{type:disabled}`**：不接受该字段的
  上游直接 400，落 `ErrBadParams`（不罚号不轮转），日志里只有上游原文 —— 看不出是
  网关自己塞的。加 `ThinkingSwitchSupported` 门控
- 💾 **面板保存配置不 fsync**：config.json 是 `api_key` 的唯一载体，点保存后断电可能
  留下 0 字节 → 下次启动 `parse config` 失败退出、密钥一起没了。同一失败模式在
  `WriteDefault` 与 `ReplaceAtomic` 里都修过，只有这条路没对齐
- 🚦 **`run.sh` 的 8 秒硬杀架空 `shutdown_timeout`**：一条 3 分钟的流式对话在途时
  restart（watchdog 自愈也走这里）→ SIGKILL → 客户端拿到连接重置；把配置调到 60s
  也一样被杀。改为从 config 推导等待预算
- 📝 **`MaxBodyMB` 注释与实现相反**：注释说「0 = 不限制」，实际 0 走 32MB 安全上限

### 其余修复（摘要）

- 积分闸挪到**鉴权之后**（此前跑在 `withAuth` 前，未鉴权请求能读到成本水位、
  并把 `budget.rejected` 打脏）；出图/出视频此前只记账不 admit
- `Cooldown` 补「未到期 CoolHard 不被 CoolSoft 覆盖」守卫（另两处早就有）——
  此前表现为「签到了、余额也有了，号还锁到墙钟」
- 视频台账未命中时不再拿全池号逐个试并收养（改标 foreign：可查、不记账）
- `modeltier` 落盘只在事实新增时做（此前每个 11158 请求都在**持池写锁**下 fsync）
- `/metrics` 按模型 map 满了淘汰请求数最少的（此前静默丢弃 → 垃圾名挤掉真实模型）
- `web_search` 的探测/检索改占在途名额 + 探测扣费进预算
- 余额刷新的抖动 key 并入轮次（此前 key 恒定 = 固定相位，不是真抖动）
- 桌面专家路径的 `Accept` / `X-Private-Data` 与主 chat 路径统一
- SSE 多行 `data:` 正确拼帧；`data:` 无空格形态也认（抽 `cutDataPayload`）
- 轮转退避的翻倍/封顶/抖动补上用例（此前 TestBase 置 0，三条逻辑从未被测）

### 构建

- 补回 `android.jar`（platform-35）：Java 改动现在能真正编进 dex（此前只能复用旧
  dex，Java 改动会直接阻断构建）
- 打包脚本 的清单/资源指纹守卫**排除版本号**：否则每次发版都会被自己挡住
- keystore 缺失改为硬失败（自动换签名密钥 = 已装用户无法覆盖升级）；
  签名口令与 GitHub token 不再进 argv

## v1.35.8

> 上一版是对齐「发出去的请求」。这一版补的是**能被谁接进来** —— 三条主流客户端协议
> 全部落地，顺带修掉四个静默出错的地方（余额恒 0、假日志、误判账号故障、闸门不计数）。

### 三条协议都能接了

- 🗣 **Anthropic Messages 入站**：`/v1/messages`（含 `/messages` 别名）与
  `/v1/messages/count_tokens`。Claude Code 这类只认 Messages 协议的客户端可直接接入；
  流式按 Anthropic SSE 事件下发，usage 按 Claude 口径（`input_tokens` 不含缓存读写）。
  声明 `web_search` 服务端工具时由网关侧代执行检索（探测→检索→结果注入），失败降级为
  普通对话——联网是加分项，不该让整轮请求失败。
- 🧩 **OpenAI Responses 入站**：`/v1/responses`。Codex 可直接接入；推理走
  `reasoning_summary_*` 事件族（混进正文会让客户端显示错乱），截断如实报
  `response.incomplete`。`custom`（freeform）工具与 `namespace` 工具组出站降级、回程
  还原——不还原的话客户端永远收不到工具调用。`GET /v1/responses` 回 426，让 Codex
  **立刻且粘性**回落 HTTPS（其它状态码会让它空转 max_retries 次）。
- 🖼 **图像端点**：`/v1/images/generations` 与 `/v1/images/edits`。出图模型不进对话
  列表（选了会 11102），模型名按 `cn:`/`global:` 前缀路由；`/v1/models` 里以
  `image_generation: true` 单列，视频不列（没有视频端点）。分档实扣（尺寸×画质）单独
  记一份——两域计费口径不同，混成单一均值会骗人。

### 修掉的静默错误

- 💰 **国际版余额恒 0**：官方 5.8.4 把额度查询换成 summary + paid/free 三件套，我们
  仍走 CN 老路径，返回形态里没有 Accounts 树 → 解析结果恒 0。后果不只是面板显示 0：
  **积分保底会把余额读成 0，把好号当耗尽号挡出选号**。新链路里同 `PackageCode` 的
  多条周期明细按码归并、只认最早的未来到期那条（否则同一笔余额重复计入 N 次）。
- 🎁 **新手礼包假日志**：`ClaimGift` 对「已领过」也返回 `(0, nil)`，盲领写法给每个
  已领号**每天**打一行「🎊 新手礼包 +0c」，日志有、余额流水里 delta 一次都没有。
  改成先查状态（`active && !claimed && credit_num > 0` 三与门），无活动是正常 200
  不报错。
- 🚦 **14401 被当成账号故障**：`IsModelBlocked` 只认 11102 的 "service info not
  found"，漏了图像模型的同族答复 "route config not found" → 14401 落 ErrClient，
  把整池健康号轮一遍后仍失败。现在两个窄短语都认，直接 fail-fast 透传 400。
- 📊 **日预算从不累计**：`dailyBudget.add` / `observeCache` 全仓**没有任何调用方**，
  于是 `/status` 里 `daily_budget.used` 永远是 0、日预算闸永不触发（只有突发积分与
  缓存率闸在工作）。现在 `chatStat.done()` 是唯一记账点。

### 运维看得见了

- 📝 **请求事件可展开看上下文**（`logging.request_archive_context`，缺省关）：面板
  「请求记录」点行看这次实际发出去的 system/messages 原文。比 IP/UA 敏感得多（是用户
  的真实对话），所以单独一个开关；单条 16KB，超长按「丢最旧轮次 → 截断最后一条」收敛，
  **始终是合法 JSON**。
- 🧮 **错误汇总**：日志环里的 WARN/ERR 按「账号 × 错误类型」聚合。原始日志里几十行
  同质告警，人眼抓不到真正重要的差异（某个号报错 44 次、另一个只 1 次）。未识别的行
  归到「其它」而不是静默跳过——否则新错误类型会完全隐形。
- 🔔 **池可用性告警**（`alerting.*`，缺省关）：健康号低于阈值 / 熔断号过多 / IP 级
  WAF 拦截时推 webhook，**连续 N 个 tick 都坏才告警、连续 M 个 tick 都恢复才解除**。
  HMAC-SHA256 签名可验真，跨 host 重定向直接拒绝。
- 👁 **上游目录改版监控**（`watchdog.*`，缺省关）：盯「客户端实际看到的 `/v1/models`」
  的指纹（零新增上游请求），模型增删或字段变动就推一条。首轮只建基线。
- 🛠 **运维接口**（`admin.enabled`，缺省关）：`POST /admin/tasks/{name}/run` 手动补跑
  排程（含 `growth` 成长队列），202 + 后台执行、同名任务不并发；`admin.audit_enabled`
  时每次操作落一行 JSONL 审计，**只写 8 位密钥指纹，绝不写明文 Key**。
- 🔐 **余额 401 的登录态求证**：余额刷新拿到 401 此前只写日志、不碰池状态 —— 上游
  批量注销会话后，号在面板上仍显示「可用」，要等保活连败满阈（≈3 天）才转 disabled。
  现在用 refresh 求证分开「会话真死」与「降级 token」（后者计罚会误杀健康号），并配
  30 分钟退避（否则降级 token 一天轮换 288 次 RT）。
- 🏷 **账号套餐分类**：从积分包名判免费版/体验版/活动号/标准版 —— 账号的「来头」
  决定稳定性，面板标出来一眼知道该指望哪个号。判不出来是 unknown，不猜。

### 检索

- 🔎 `/v1/search` 支持 `"deep": true`：走官方综述式检索（`agentic_search`），服务端
  自己跑多轮检索 + 抓页 + 综述，done 帧一次给全（带引用的综述 + 整页正文）。实测
  40~66s、prompt 47K tokens，所以默认仍是 ~1s 的 snippet 快路径。

### 已知边界

- 上游 `continue.go`（截断自动续写）**未移植**：上游自己也没接线（`continueReader`
  只在它自己的测试里构造，生产路径零引用）。细节见 维护者笔记 第六节。

## v1.35.7

> 上一版把「发出去的请求长什么样」对齐到了逐字节。这一版补的是**这套对齐在什么
> 情况下会失效** —— 以及几个静默出错的地方。

### 指纹不再因代理失效

- 🛡 **代理下保住 TLS 指纹与头序**：`http.Transport` 只要配了代理，HTTPS 目标就由它
  自己 CONNECT + `crypto/tls` 握手，我们接管过的 `DialTLSContext` 完全不参与 —— 于是
  **JA3/JA4 退回 Go 原生形态、头发送顺序退回 key 排序**。上一版做的对齐，一开代理就
  全废，而且不报错。
  现在自己建隧道：HTTP(S) 走 CONNECT（https 代理先与代理握手）、SOCKS5 走 RFC 1928
  （目标恒以域名发出，本机不做 DNS），隧道建好后仍按 `node` 档做同一套指纹握手。
  未知代理 scheme 直接报错，不静默直连（静默直连等于把本机 IP 暴露给上游）。
  已知边界：明文 `http://` 目标不经代理。

### 安全

- 🔒 **面板鉴权改成「默认拒绝」**：此前 49 条路由逐条包鉴权，漏一条就是静默匿名公开。
  现在收到 `ServeHTTP` 一处，除三个静态资源（页面、`theme.js`、`app.js`）外一律先验
  Bearer；未注册路径由 404 变 401（先验后分发，不暴露路径是否存在）。

### 修复

- 🎚 **思考档位不再静默降到 `off`**：`glm-5.2` / `deepseek-v4-pro` 这类支持列表是
  `[off, high, xhigh]`，默认档填 medium 或 low 时「没有更低的正档」会落到 `off` ——
  操作员想要弱一档，实际把该模型的思考**完全关掉**，而面板上显示的还是 medium。
  现在越过 `off` 取最低正档；只有 `off` 的退化列表返回空（不改写）。
- 👤 **成长体系门控统一**：新增 `SupportsPersonalGrowth = !企业号 && !API Key`。此前各处
  只判企业号，**漏掉了静态 API Key** —— 那种号去签到只会把必然失败的错误写进日志。
- 📥 **导入保留企业标识**：cockpit 导出里的 `enterprise_id` / `enterpriseId` 两种命名都认。
  丢了它，企业号导入后会退化成个人号，签到与成长任务全线白打。
- 🔑 **模型别名支持通配**：`claude-*=glm-5.2`。精确键优先；多个通配命中时模式长的优先
  （`cn:claude-*` 压过 `*`）。客户端每升级一个小版本就换个名字，逐条精确配跟不上。
- 🧾 **面板降级标注按域查找**：此前裸名优先，两域各配不同目标时会显示错的；锁池表补
  「⤳ 已路由至 X」。
- ➕ **补回官方必发的 `Connection` 头**（6 份 `keep-alive` / `/v3/config` 是 `close`），
  并用真实 TLS 连接钉死它没有破坏连接复用。

### 新增

- ⚖️ **积分保底可按域覆盖**：`pool.credit_floor_by_realm`，键只认 cn/global，未写的域
  回落全局值，写 0 = 该域关闭。留 1000 分养号的国内池和只留 350 分接低流量的国际池
  终于能分别设。
- 🎯 **默认网关档位可在面板配置**，并实时提示「选中的档位有几个模型不支持、分别降到
  哪一档」——保存前就能看到，不用事后去日志里猜。

### 打包

- 🧱 修 APK 装不上：Android R+ 要求 `resources.arsc` **未压缩且 4 字节对齐**，打包脚本
  在降级路径（复用上版资源）会把它重新压掉。新增 `zip_align.py` 在组装与签名之间补一道
  对齐工序。

## v1.35.6

> 本节主线只有一件事：**把出站请求做到与官方客户端逐字节一致**。前面几版一直在补
> 单个头，这版换了个做法——先把真机抓包做成夹具、让门禁能自己量出差异，再按量出来
> 的差异逐项清。做完之后又发现 HTTP 层本来就只是半张脸。

### 指纹对齐（HTTP 层）

- 🔤 **头名逐名映射**：Go 的 `CanonicalMIMEHeaderKey` 会把 `acp-connection-id` 归一成
  `Acp-Connection-Id`、`X-B3-ParentSpanId` 拍成 `X-B3-Parentspanid` —— 头集合与取值
  全对，**逐字节看仍是另一族包**。按 45 项真机表逐名纠正（不是无差别小写化，那会把
  `User-Agent` 打回 `Go-http-client/1.1`）。
- 📐 **头发送顺序**：Go 按 key 排序写头，官方是 Node，按代码插入序。在 conn 层重排成
  官方顺序（43 头 / 11 头 / 8 头 / 6 头四张表，表外路径不动）。
- 🎯 **头族作用域纠偏**：`/v2/chat/busy` 此前套的是 chat 族 43 个头的集合，官方只发
  **8 个**。这类问题的根子不在某个头，在**头族的作用域** —— 一个端点的头集合应该是
  一整套，而不是从别处顺手套过来的。
- ➕ **补回 `Connection`**：7 份夹具里 6 份 `keep-alive`、`/v3/config` 是 `close`，
  官方每条 RPC 都显式写。HTTP/1.1 默认复用，Go 永远不发这一行。
- 🧩 chat 补齐 4 个链路头（`traceparent` / `b3` / `X-B3-ParentSpanId` / `acp-connection-id`）；
  去掉 chat 不该有的 `x-no-*` 哨兵；`X-Product` 改回官方 `SaaS`；`Accept` 改回
  `application/json`（SSE 不靠请求头协商）。
- 🗜 **`Accept-Encoding` 补齐真机四段** `gzip, compress, deflate, br`，配套实现
  gzip / deflate(zlib+裸) / br 解码 —— 显式声明会关闭 net/http 的透明解压，两边必须成对。

### 指纹对齐（TLS 层）

- 🔐 **出站 TLS ClientHello 复刻官方 Node/OpenSSL**：头做到 100% 一致也只到 HTTP 层，
  TLS 握手在它之前就完成了。用 uTLS 手搓官方 ClientHello，**JA3 / JA4 与真机常量相等**
  （`71dc8c53…` / `t13d0a1200_…`，CN 与 GL 同值）。配置 `upstream.tls_fingerprint`
  可切 `node` / `go`。

### 门禁与回归

- 🧪 **真机头夹具 + 逐路径对拍**：7 份抓包原文进 `testdata`，`WB2A_PARITY=1` 逐头比对
  名字 / 值 / 大小写 / 顺序。先落量具、再清差异、最后才接进 CI —— 红门禁进 main 只会
  逼着以后绕开 CI。
- 🚨 对拍立刻量出两处老问题：`/v2/chat/busy` 我们发 34 个头（官方 8 个）、chat 缺 4 个
  链路头。**没有这把尺子，这些差异会一直躺在那里。**

### 修复

- 🌐 **抓取跨域兜底**：CN 域对 Google 系域名一律 403 `15021`（域名级判定，换遍全池都是
  同一个 403），此前在默认配置下「抓 Google 文档」必失败，还会把整池 CN 号逐个喂到
  连败出池。现在识别 15021、不罚号、改试 global 域。
- ⏳ 6020 带 `retry_after` 时不再换号（白烧一个号不如等）。
- 🔑 `model_fallback` 支持 `cn:` / `global:` 域前缀键，且**只在本域生效**（跨域串味会
  凭空多出一条没验证过的降级路径）。
- ✂️ `prompt.keep_recent_rounds`：出站前只保留最近 N 轮（整轮边界，system 全留）。
- ⚖️ 账号调度按窗口用量加权，热门号自动降权。
- 🔌 登录链路禁 h2 + 三档超时（握手 8s / 首字节 15s），半死连接不再拖到超时。

### 面板

- 🗂 配置页新增「分域配置」：可直接编辑国内版 / 国际版的 `chat_base` / `billing_base`
  （此前只能手改配置文件）。三档切换（全部 / 国内版 / 国际版）只控制可见性，保存仍回传
  整份配置，切换不丢字段。
- 🧾 模型列表按 models.dev 形状输出（context / efforts / 图片输入）。

## v1.35.5

### 新增功能

- 🧠 思考档位策略：客户端没发档位时自动补默认档；也可切「网关优先」强制改写客户端档位。「模型与档位」页每行可直接选档，配置页可切三种策略，改完热生效。
- 🌍 国际版每日活跃：签到改为「先查活动状态、确认开启再领取」，不再整段跳过；另增网页会话通道——每日 30/50 积分认的是跑完的网页 agent 会话。
- 📏 模型列表输出可切换的上下文档位（如 400000 / 1000000），客户端终于能发现 1M 档。
- 🗂 账号池支持「国内版 / 国际版」分类切换，每类带实时计数。
- 📝 账号行内备注：只存在本机浏览器，不改服务端任何数据。
- 👁 模型「下游可见」开关：一键从 /v1/models 隐藏并拒绝点名调用，保存即生效。

### 体验优化

- 🎯 /v1/models 改按官方客户端菜单口径输出（国内 58 条 → 17 项）。此前多列 41 条补全模型、路由变体与历史别名——客户端一个都不画，点了还会 11102。
- 🔁 任务链撞上游软限流时按窗口等待重试，不再直接记成「查询任务失败」；同一账号撞过一次后本轮后续动作快失败，避免几十个动作逐个睡死后台。
- 🧩 工具 schema 里只写 enum 不写 type 的属性自动补推断类型。Kimi 系对这类写法直接 400，此前等于该模型对整套工具定义全废。
- 🪶 上游排队（6020/6021）改为 429 + Retry-After，并恢复请求内轮转。

### 修复问题

- 🛡 客户端指纹对齐官方 5.9.3 共 9 处：客户端/CLI 版本号、`X-Private-Data`、`X-Agent-Runtime`、`baggage` 六键、删掉自造的设备头、剥离 chat 的浏览器语义头、请求体改 gzip、`/v2/report` 版本四元组。
- 🚫 修掉三类会撞 400「未授权渠道」的请求形态：DSH 的 `@` 路径说明段（该段不含任何品牌词，此前所有规则都碰不到它）、身份句式骨架、以及抢救次序改为「先拆句、再搬家、最后才替换」。
- ⏱ 11102 负缓存 6 小时 → 2 分钟。一次误判原会把整个池子的该模型锁死半天，实测同号两分钟即恢复。
- 🔄 上游排队（6020/6021）不再回 503 —— 官方 CLI 对 503 会直接中断任务，对 429 才按头重试。
- 🩺 国际版 `/v2/chat/busy` 不存在（真机 10 次全 404，官方客户端自己也在打），探到即记、不再每轮重打，也不再拖死模型目录缓存。
- 🌐 国际版推理档位静态表按官方目录重写：下架 7 个已不在目录里的模型、补 11 个新上架的。

### 内部改进

- ✅ 16 个包、**1086 条用例全绿**。
- 🧪 `prompt`、`loginsite`、`httpauth` 三个包的用例此前没进回归脚本（等于没有保护），本版一并纳入。
- 📒 `UPSTREAM-MERGE-LEDGER.txt` 记录本批 25 条上游提交的取舍：每条为什么合、为什么不合、四个已知缺口。

## v1.35.4

> **已发布：2026-10-27。此后任何改动都归 `v1.35.5`** —— 不要再往本节追加。
> 另：Release 附件从本版起统一用**带时间后缀**的产物
> （`WorkBuddy2API-v<版本>-<YYYYMMDDHHMM>.apk`），工作区里的同名稳定副本仅供本地安装。

**本版 = 上游 10-25/10-26 增量 4 条**（`d30f7fd..4662949` 里挑的），其中两条修的是
正在发生的事：把健康号误判成死号、以及让客户端按 `Retry-After` 静默挂起。

### 一、refresh token 失效不再当账号死（上游 issue #83）

refresh token 失效 ≠ 账号不可用。上游 2026-10-25 生产实测：**29 个账号里 4 个
refresh 恒回 12153，AT 却还有 26~333 天，`/v2/chat/completions` 全 200**。旧逻辑把
这种号按 session dead 连续计数，3 轮后永久禁用 —— 面板一片橙色「疑似登录失效」，
对话却秒回。

判据收敛到 `upstream.SessionDeadButUsable`（只看 AT 是否仍有效），本仓两处调用：

| 位置 | 旧行为 | 现行为 |
|---|---|---|
| `scheduler.runKeepalive` | 计 session dead，3 轮禁用 | 不计死，降 INFO（面板错误汇总按 WARN 聚合，打 WARN 会让「保活失败」一直挂在页面上） |
| `server.chatCompletions` 预刷新 | `fail` + 换号重试，累计后禁用 | 不罚号也不换号，**直接拿现有 AT 发这次请求** |

判据为什么不能更省事：**不按上游文案**（同一账号重试，措辞会从「Session doesn't
have required client」变成「Invalid refresh token」）、**不按 JWT azp**（实测 29 个号
azp 全是 console，其中 25 个 plugin 源 refresh 正常）。唯一稳定判据是 AT 还能不能用。

反向保护也有用例：AT **已过期**时 refresh 判死仍按老语义罚号换号 —— 那时账号是真的
不能用了（`TestChatRefreshDeadAndAccessTokenExpiredStillFails`）。

### 二、全池模型配额锁（6004/6000）直接回 429

全池该模型都被「使用量已超出频率限制」挡住时，此前按「模型繁忙」回 503 +
`Retry-After` = 剩余锁时长，**且无上限**。客户端把这个头当成「睡多久」的指令
（codebuddy CLI 直接 `delayMs = retry-after×1000`，不看上限），20 分钟的冷却就变成
20 分钟静默挂起 —— 比报错更难排查。而配额锁在重置前重试必然同样失败。

- 全池锁因**清一色**是用量配额（6004/6000）时：**429** + `error.code` = 上游业务码
  （数字）+ 上游原文，**不发 Retry-After**；混因（夹着 14003 瞬时忙）仍走可重试的 503
- 模型级冷却的 reason 保留**上游原文**（此前写死成固定串）：上一批合入 6000 后，
  6000 的锁会被标成 6004，锁因与上游原文对不上、面板也看不出为什么锁
- `ModelBlockStatus.Reasons`（每个被挡账号的锁因）供「全池同因」判定；`Reason` 改为
  绑定**最早解封那条** —— 此前取第一条非空，原因与解锁时刻可能来自不同账号
- 瞬时忙分支的 `Retry-After` **封顶 600s**

`error.code` 用数字是刻意的：客户端按数字业务码判能不能重试，写成
`insufficient_quota` 字符串会让它既认不出配额也认不出业务码。上游的结构化字段
（`upstream_code` / `upstream_request_id` / `upstream_display` / `upstream_message`）
照带 —— 503 路径本来就给这些键，配额分支不给就是一处静默的信息回退。

### 三、周期任务人味化（默认全关）

2026-10-24 上游 11140 集中封禁复盘：池内 6 个号在 3 分钟内被「request illegal /
账号存在异常行为」封禁，日志显示同出口 IP 上全部账号以完全一致的机械节拍活动。

| 新开关 | 缺省 | 作用 |
|---|---|---|
| `schedule.balance_refresh_jitter_permill`（0-500） | 0 = 关 | 余额刷新间隔在 ±该比例内稳定抖动（进程种子，重启换相位）；账号遍历同时摊开到同量级窗口，消除「每 5 分钟整点全池并发齐射」 |
| `schedule.night_account_cap` | 0 = 不限 | 夜猫子只让积分最高的前 N 个号参加，其余号夜里静默 —— 夜猫子是唯一「整任务都是真实模型对话」的，指纹最重。白天任务仍全池保号 |

越界 **fail-fast**（不静默夹紧）：静默夹紧会把配错的数字藏起来，配 5000‰ 以为开了
强抖动、实际被夹到 500 仍是 50%，用户永远发现不了。面板配置页两项都可热改。

错峰**只作用于后台周期刷新**：面板「刷新余额」是人点的，本身就是人味；共用一条路径
会让按钮背后的操作凭空慢出最多 frac×间隔（200‰ × 5 分钟 = 60s），而面板只等 30s，
结果是在刷新其实还在跑的时候弹「仍在后台进行」。

自查时抓到并修掉的两个实现 bug（都是这一版新写的）：

- **错峰偏移会累加**：一开始写成「逐号睡自己的偏移」，而派发循环是串行的 —— 46 个号 ×
  平均 30s（60s 窗口）≈ 23 分钟一轮，比不错峰还糟（一轮间隔才 5 分钟，后面几轮全被
  任务族锁挡掉）。改成「锚点 + 绝对目标时刻」，总耗时回到 ≈ 窗口。
  `TestRunBalanceRefreshStaggerTotalBounded` 钉住（用旧写法会 2.08s vs 阈值 1.5s）。
- **夜间上限先截断再过滤**：`capByCredits(Pool.List(), N)` 在禁用/暂停门控**之前**截断，
  于是「被禁用的高积分老号」会占满名额 —— 夜猫子整晚一个对话都不发，而且没有任何
  日志（门控只是 `continue`）。改成 `nightCandidates`：先剔不参与的号再取前 N。

**与上游不同**：本仓没有补领清扫的周期循环（`StartTaskSweep` 不存在），所以
`task_sweep_jitter_permill` 无落点、不引入；账号错峰在抢并发槽**之前**等（本仓余额
刷新有 sem=3 闸门，抢到槽再睡会占着槽空转）。

### 四、首页刷新异常不再静默

`loadOverview` 的 catch 此前是 `if (!quiet) toast(...)` —— 5 秒轮询（quiet）时异常被
完全吞掉，表现就是「统计正常、表格空白、控制台干净」，只能靠反推。改成异常一律
`console.error` 留痕，非轮询仍 toast。

不取上游 PR #246/#250/#251 的其余部分：两张表各自包 try 会让「账号池渲染失败」与
「模型锁池渲染失败」变成两个互不相干的静默失败，反而更难发现。

### 顺手修的一个既有用例（与本批无关）

`TestRunCatchesUpMissedSlots` 用 `time.Now().Hour()-1` 取「今天已过去的整点」，而
排程时点一律按 CST 解释。本机 TZ 未设置时 Go 的 local 是 UTC —— UTC 22 点取到
hour=21，配上 CST 早上 6 点，「今天 21:00」还没过，补跑不触发。实测 13:30 CST 通过、
06:52 CST 必挂，即**每天约 9 小时必然失败**。改用 `cst.Now()`，仍与线上行为无关。

### 五、上游 10-27 增量（33 条里合 9 条 + 3 处本仓补齐）

| 提交 | 内容 | 合并要点 |
|---|---|---|
| `7d5cbf4` | 12153 中间计数与清零点置脏落盘 | 清零不落盘不是「少一次计数」：磁盘残留旧计数 → 重启后一次失败即达阈值 → **刚被 refresh 证明存活的号被禁用**。本机进程被回收很常见，比上游更容易踩 |
| `09f82b1` | int 转换前用 float 判越界 | arm64 的 float→int 越界**饱和成 MaxInt64**，x86 会绕回负数被拦住 → 只有 arm64 中招。本仓就跑在 arm64 上 |
| `ef646b8` | 池状态迁移留痕 + usage 落盘失败透出 | 禁用/熔断/连败降权三类此前零日志，运维只能靠「面板上号变灰了」发现。usage 的 dirty 恢复本仓早有，只补观测字段 |
| `bf5945b` | 模型锁池域列统一纯文本 | 同列里「国内版」纯文本、「国际版」套蓝框，像两种性质不同的东西 |
| `8550aac` | HTTP 200 内嵌 `{code,msg}` 失败帧 | 详见下方「本仓额外补齐」——上游只修了流式 |
| `ce6e753`+`37b3f4c` | 归档记 tools 声明数 / 调用数 | 直接对应你 10-25 那个「82 个工具、零 tool_calls」：发生率之前不可测，现在可按模型/账号聚合 |
| `1e7a693` | 关停窗口可配（缺省 30s）+ Fatal 前落盘 | 固定 5s 必然把在途 SSE 掐成连接重置；「重启网关」是面板常用按钮 |
| `dc75c04` | `/v1/models` 兼容 `x-api-key` | 双协议共用端点却只认 Bearer，官方 Anthropic SDK 列不出模型 |
| `244d4e6` | CLI 版本 2.174.0 → 2.176.0 + 轮询结果落日志 | 版本串进 risk-context，会进风控判定；轮询日志只在结果变化时记一行 |
| `bd6f6cb` | `models.allowed` 白名单（issue #68） | 与 `models.hidden` 对称；三个生效点共用一个谓词，漏一处即可绕过 |
| `7f44d06` | 粘性恢复改批量 MGET | 逐键 GET 是 N+1 次公网往返，Upstash 下几百条必撞 3s 超时且**静默截断** |

**本仓额外补齐的两处（上游这版没覆盖）**：

1. **非流式路径的内嵌失败帧**。`8550aac` 只改了流式 `writeFrame`；非流式 `Aggregate`
   遇到 `{"code":11140,...}` 时没有 choices 所以不并入内容，但 `validEvents` 已自增
   → 合成 **`content=""` + `finish_reason:"length"` 的假 200**，handler 还会
   `NoteSuccess` 把被封号洗成健康号、粘性把会话钉死在它身上。已补同口径判定，
   升级成 `*ErrorFrame` 交回调用方走既有错误策略（用例实测：旧代码返回真·假成功）。
2. **中文封禁标记**。上游 11140 的**中文-only** 文案是「账号存在异常行为」，不含
   `request illegal`，此前落 `ErrClient`（只换号不罚号）—— 该号被反复选中、每次吃
   一次轮转预算却永不冷却。按上游用例夹具用的这条文案补进 `accountFaultMarkers`。

**没合的（逐条理由，不是漏）**：

- `741cf59` CN 对话主域改 `www.workbuddy.cn` —— 改的是**全部 CN 对话**的出口域名，
  而上游的验证只到「空体打三条只读/错误路径」，**没有一条真实对话**。我们这边
  copilot 一直正常，换域名的收益是「形态更像官方」，代价是新 host 的 WAF 口径/TLS/
  路径全套重踩。要试请用 `cn.chat_base` 覆盖单实例观察，别改默认值。
- `afbcbea` updater 健壮性（417 行）—— 本仓没有 updater（原生二进制自更新不适用于
  APK；要做得改走 PackageInstaller）。
- `717be2c`+`86275df` 请求事件日志大屏（521 行 + reqlog 新字段）—— **全新面板视图**，
  且 `86275df` 是在修它自己那版的三处伪造数据。属新功能，建议单独一轮做。
- `16fc348`+`ff8d0fc` 登录授权链接二维码 —— 属新功能。本仓已有券码用的 QR 编码器
  （v1-5），但 CN 站链接 105 字节距 v5 上限 106 只剩 1 字节，要接就得同时做 v6；
  且手机端加账号时链接本来就开在本机，二维码主要给跨设备场景。
- `5367e78` 三块：`/v1/embeddings`（新端点）、`补签卡每轮上限`（本仓只补「昨天」
  一天，没有「补到卡用完」的循环，无落点）、`下线官方补偿`（约 2000 行删除，
  风险大于收益——活动虽已结束，留着只是每天一条失败日志）。
- `a24c10a` 之外的**已覆盖项**：`394c749`（touch CAS，本仓早按 bug 8 做过）、
  `7f2a8de` 防重入（五个手动全量端点早已各自 `TryBeginTask` + 409）、
  `6fd528f`（signin 已签判定本仓早委托 `upstream.IsAlreadyCheckin`，判据本就窄）、
  `3e2d8a9`（缓存命中率卡本仓已有）、`a0395a8`+`e175dfb`（面板抖动/夜猫子上限正是
  上一版做的，键名一致）、`f3207bf`（本仓 `checkListenKey` 直接拒绝启动，比告警更严）。
- **补上落点后再合的 3 笔**（原本的「无落点」= 它们修的东西本仓根本没有，合它就得
  先补上游那块功能，属新增功能而非修 bug。这轮把三块都补了）：
  - `297c78a` ← 先补**启动横幅**（`maskSecret` / `apiKeySource` / `listenBanner` +
    测试）。顺带把那笔的前提也修对：`loadedFrom` 在 `flag.Parse()` **之后**取值，
    否则 `-config` 自定义路径时横幅报一份没读的文件。
  - `e3ec2f4`+`3922e41` ← 先补**「积分与 token 按小时」表**（表头 + `renderUsageHours`
    + `usHourLabel` + node 切片测试）。顺带给切片测试补上桩，否则它永远在跳过。
- **纯上游内部事务 / 真无对应物**：`b689cd0`/`0ec2de5`（他们开发机器人用的参考仓
  YAML，不是网关代码）、`a1d3be9`（给上游那 4 个新测试文件补 gofmt，本仓
  `gofmt -l` 为 **0**）、`687278c`（本仓 reqlog 用例不依赖 `time.Local`；
  全仓另有 4 处 `time.Local` 在 panel/timerange_test 与 scheduler/activity_test，
  但生产代码与断言同用本地时区、不构成缺陷）、`7f44d06` 的 reqlog 部分
  （本仓 `read()` 早已按文件名倒序 + 凑够即停 + 只读尾部）。

### 六、代码审查：1 处修复 + 2 处误判撤回

全仓 38.6k 行 Go + 5.5k 行前端，走「机械模式扫描 + 高风险路径精读」两条线。**没有
发现现在就会出错的 P0/P1**。

**修了 1 处**：`taskgate.go` 跳过名单排序里的单值类型断言
（`out[i]["code"].(string)`）—— 今天不可触发，但它在 `sort.Slice` 比较器里，一次
panic 就是整个 `/panel/api/tasks/skip` 500。改成带 `ok` 的断言，行为逐字不变。

**撤回了 2 处我自己报错的问题**（写测试时发现的，都回滚了）：

1. 「选号路径的惰性清理不置脏」—— 前提不成立。`stateOverviewLocked` 在**序列化时
   就已经过滤过期条目**（persist.go 的 `if mc.Until.IsZero() || !now.Before(mc.Until)
   { continue }`），磁盘上根本不会有过期项，所以「内存删了磁盘留着」这个后果不存在。
   回滚了那版改动（否则只是给每次 pick 加一次无意义的落盘）。
2. 「4 处 `time.Local` 是隐患」—— 那 4 处是正确的。`parseTimeParam` 用
   `time.ParseInLocation(..., time.Local)`、`nextWake` 用传入 `now` 的时区，测试与
   生产**同口径、构造上就一致**；钉成 `+08:00` 反而会在 UTC 主机上弄红。真正踩坑的
   `TestRunCatchesUpMissedSlots` 是「host 的 `time.Now()` 比 CST 排程」，两个时区
   混用，性质不同。

**机械审计（9 项全通过）**：auth 的 RWMutex 重入、前端 XSS 转义、任务族锁配对、
pool 的 dirty 记账（139 个赋值点）、单值类型断言、`auth.Auth` 按值拷贝、
`context` 未 cancel、`resp.Body` 未关闭 / 循环内 `defer`、路由鉴权覆盖。

**精读通过**：`reqlog.go`（入队丢弃三种口径、轮转、prune 按文件名日期且跳过当前
文件、`w.path` 只在写协程访问）、`taskcenter.go`（6 acquire / 6 release 全 defer）、
`autotask.go` 的锁路径与跳过门控（`skipNote`/`skipReset` 对称、`skipBlocked` 在 4 个
执行点都真的被查）。

**观察到但未修（P2）**：`autotask.go:1995→2014`，账号锁拿到后有 9 行窗口才把释放
挂进 goroutine；若 `watchAbort` 等中途 panic，锁会泄漏到进程重启，该账号任务动作恒
409。窗口里都是不会 panic 的操作，属理论风险。

**这轮做不到的**：`go test -race` 在 `android/arm64` 目标上不支持、`go vet` 同样跑不起来
—— 并发 bug 的两个最强检测手段缺席。

### 未合

`4662949`（面板资源占用：后台暂停轮询 / 增量拉日志 / 跳过无变化重绘）、
`865c95e`（裸模型名落错域的 hint —— 本仓已有更强的 `realm_required` 400 指引）、
`79897f3`（版本检测与自动更新，1730 行：它是**原生二进制**自更新，本仓服务端是 APK
里的 `.so`，要做得改走 PackageInstaller）、`8d5e931`（开发机器人的仓清单，无关）。

前两条按需再取：`4662949` 里「后台暂停轮询」对手机宿主有实际意义（WebView 切后台后
仍每 5 秒打本地服务），但它为上游分叉改过 `renderAccounts`/`logsHandler`，而我们分叉
更远（七槽位、可用 N/M、error_summary），需要逐个对。

### 测试

**新增 19 个用例**：`TestSessionDeadButUsable`（4 分支）、
`TestRunKeepaliveRefreshDeadButAccessTokenAlive`、
`TestChatRefreshDeadButAccessTokenAliveStillServes`（含「不该换号重试」断言）、
`TestChatRefreshDeadAndAccessTokenExpiredStillFails`（反向保护）、
`TestChatModelQuotaLockedReturns429`（6004 + 不发 Retry-After + 数字码）、
`TestChatModelQuota6000ReportsOwnCode`（6000 不能标成 6004）、
`TestChatModelQuotaMixedWithBusyKeepsRetryable`、`TestChatModelBusyRetryAfterCapped`、
`TestModelBlockedReasonsAndReasonBinding`（Reason 绑定最早解封）、
`TestModelBlockedReasonFallbackWithoutUntil`、
`TestJitterFracStableAndBounded` / `TestPeriodicJitter` / `TestBalanceRefreshStagger` /
`TestStaggerZeroWhenDisabled`、`TestCapByCredits` / `TestCapByCreditsUnknownCredits` /
`TestNightAccountCapSetter`、`TestScheduleHumanizeConfig`（含越界拒绝与 env 覆盖）、
`TestAppJSLoadOverviewNeverSwallowsError`（轮询留痕但不 toast / 手动留痕 + toast /
正常路径不误报且仍返回响应体）。

自查另补 2 条：`TestRunBalanceRefreshStaggerTotalBounded`（错峰总耗时有界 + 手动路径
不等）、`TestNightCandidatesFiltersBeforeCapping`（先剔禁用/暂停再取 Top-N）。

**五（上游 10-27 增量）新增 13 个用例**：`TestSessionDeadCountPersists`（计数与清零
都落盘，旧写法实测 got 0）、`TestStreamEmbeddedErrorFrameSurfaced`、
`TestStreamErrorFrameNegative`（四组反向）、`TestAggregateEmbeddedErrorIsNotFakeSuccess`、
`TestEmbeddedErrorFrameClassifiesAsAccountFault`、`TestRequestMetricsToolsSurface`
（四个子用例，非流式那条去掉 `[]map[string]any` 分支立刻红）、`TestVerifyDual`（七组，
含「错 Bearer + 对 x-api-key 不得绕过」）、`TestModelAllowed`（十组）、
`TestChatRejectsModelOutsideAllowlist`（含「文案不得泄露白名单存在」）、
`TestModelsListFiltersByAllowlist`。

补落点时又加 4 条：`TestMaskSecret` / `TestAPIKeySource` / `TestListenBanner`
（横幅不泄露密钥、来源如实）与 `TestAppJSRenderUsageHours`（按小时表的顺序/空态/脏值）。

**989 通过 / 0 失败**（server 154 / upstream 273 / panel 78 / pool 206 / scheduler 95 /
auth 33 / session 24 / reqlog 10 / usage 16 / redisstore 7 / credithist 8 / cmd-server 65 /
cmd-login 7 / loginsite 9 / httpauth 4）。


## v1.35.3

**本版 = 上游 13 条移植（10-23 批 9 条 + 10-24 批 4 条），其中 3 条修的是线上正在踩的坑。**

**三条要紧的**：`reasoning_effort=off/none` 关不掉思考（`effortRank` 里 `off` 的 rank 0 只是
排序占位，被降级管线抬成最弱正档 —— 实测 `off` 仍返回 157 字思维链，与 `high` 无异）；
`primary-model` 上游 `modelTiers` 漏收录、被面板和 `/v1/models` 当免费可选，实发
`11158 not allowed for user type [personal]`；网关 401 不分成因直接计死、3 次误杀健康号
（issue #66 两号被禁，revive 后连续全 200）。

**本版另有 4 条本仓自有修复，另有第七节的上游 10-24/10-25 增量（5 条 + 2 个片段）、
第八节的面板与登录四项（操作列对齐 / 禁用状态分类 / 登录码语义 / UA 与 version 对齐）**：

- 流式断流若发生在**首帧之前**（一个字节都没写给客户端），旧实现伪 200 + error 帧把
  回合钉死，现在改为换号重试（对客户端透明），名额用尽才回正经 502。
- **静默回合**：模型声明了 tools 却只回 `finish_reason=stop`（零正文零工具调用）时，
  扣住前导帧、把 `tool_choice` 改成 `required` 重发一次 —— agent 回合不再静默结束。
- **传输层失败**：`connection reset by peer` 这类「一个上游响应都没拿到」的失败不再把
  失败号留在 `tried` 里 —— 单账号池此前会因「选不到号」直接 502，一次瞬时重置被放大成
  「网关连不上上游」。
- **`context canceled`**：这是客户端先走了（DSH 超时/点停止/关页面），不是上游故障。
  日志从 `ERR transport error` 改成 `INFO 客户端已取消请求`，并带上「等了多久才走」。

**其余**：企业 `1<<40` 哨兵污染权重分母、4 个专家体验任务、临期窗口刷新 token、
突发积分与低缓存率两道预算闸、`POST /v2/chat/busy`、`/v1/search` 的 count 兼容、
静默回合（声明了 tools 却 stop + 零 tool_calls）记账、面板「⤳ 已路由至」标注、
首屏主题预热；新增 `GET /v1/capacity?model=` 按模型查可用账号容量。

> **已发布：2026-10-25（tag `v1.35.3`）。此后任何改动都归 `v1.35.4`** ——
> 不要再往本节追加。v1.35.2 那次就是把发布后的改动写回了已发版号，日志与
> 实际产物对不上，事后整段重排过一次。

### 一、上游 10-23/10-24 增量（9 条）

对 misakano7545 最新提交逐条评估后合并的 9 条：

| 提交 | 内容 | 合并要点 |
|---|---|---|
| `e0512bc9` | 企业不限量 `1<<40` 哨兵污染权重分母（issue #222） | 取 `secondCredits`（最大值是哨兵时取第二大）+ 余额钳到满权重；`pickWeighted` 改为内部自算分母，签名去掉 `maxCredits` 参数 |
| `4c45b1de` | 适配 4 个专家体验任务 | 任务标签 + `desktop.go` 补 `strings` 导入；测试文件的模块路径改回本仓 |
| `5d037aad` | 首屏主题预热 | 干净合入 |
| `8bb30762` | 记「声明了 tools 却 stop + 零 tool_calls」的静默回合 | 统计结构体合并：保留我们的 `pendErr`，取对方的 `sawToolCalls`/`finishReason`/`thinkTokens` |
| `f1eca4ad` | 面板「⤳ 已路由至 <等价模型>」 | 面板 Config 加 `ModelFallback` 闭包 + overview 输出 `model_fallback`；`app.js` 在我们已有的限流渲染里加标注（对方整块重写过，未采用） |
| `657e7a42` | `/v1/search` 兼容 DeepSeek Search API（count 字段） | 只取 `Count` 与 `compatDeepSeekSearch`；`deep:true`（agentic_search）未移植，对应用例删除。**顺带修**：调用点原本用 `req.MaxResults`，count 回落永远不生效 |
| `14f1824c` | `POST /v2/chat/busy` 端点 | 与 `/v1/fetch` 路由并存 |
| `764293b8` | 按临期窗口刷新 token（PR #244） | `schedule.keepalive_refresh_window`（默认 168h）；`RunKeepaliveNowCtx` 拆出 `runKeepalive(ctx, spread, selective)`，排程 selective=true、手动 false。**窗口 <= 0 视为不过滤**（裸用 Config 的路径不该变成「一个都不刷」） |
| `58262f31` | 突发积分 + 连续低缓存率两道闸 | 只取 `budget.go` 的闸逻辑与 `handler` 的 `setGuards`/`admit`/`snapshot`；同提交里的 admin 端点、`/metrics`、成长并发等未移植。**顺带修**：合并时构造行被覆盖，已恢复 `h := &Handler{...}` 并把 `budget` 初始化进去 |

### 二、上游 10-24 增量（4 条）

上一批 9 条之后上游又推了 9 条，逐条评估后合 4 条（2 条我们上一批已合过、1 条纯文档、
1 条主体在我们这里没有落点）：

| 提交 | 内容 | 合并要点 |
|---|---|---|
| `e7d1e70` | 尊重客户端 `off`/`none` 关闭思考（摘 PR #40 honorClose） | 新增 `effortValueOff`：`off`/`none`/`disabled` 命中时 deepseek 写 `thinking.type=disabled` 并清档位字段，`normalizeReasoningEffort` 开头同样截住。**这是真 bug**：`effortRank` 里 `off` 是 0（排序占位，不是能力声明），又没有模型声明 off 档，于是「关思考」被降级管线抬成最弱正档——实测 `effort=off` 仍返回 157 字思维链，与 `high` 的 159 字无异 |
| `b51ce6d` | `primary-model` 补挂 Pro Only（上游 modelTiers 漏收录） | 加本地兜底清单 `proOnlyFallback`：上游给了文案时以上游为准不覆盖，目录里没有该模型时不凭空造条目。**这是真 bug**：三个 global 号实测全回 `11158 not allowed for user type [personal]`，同档 `gpt-5.4`/`6.x` 都在表内，只有它漏标 → 面板与 `/v1/models` 都把它当免费可选 |
| `afdfe93` | 新增 `GET /v1/capacity?model=<name>`（PR #65） | `Pool.CapacityForModel(model, realm)` + handler 路由；上游的 `hiddenModel` 在本仓叫 `modelHidden`。刻意不过滤在途满载（容量是事实，能不能立刻派单由准入自己判）。保留上游两处已知偏差：`available_accounts` 不按 realm 过滤、未配 APIKey 时回 401 |
| `614e7b4` | 网关 401 先 refresh 求证再计 session dead（issue #66） | 我们那处 `IsGatewayUnauthorized` 分支改成分三路：refresh 成功 → 清计数 + 软冷却 + **落盘新 RT**（refresh 只改内存，不落盘会让重启拿旧 RT 刷新 = 账号真死）；refresh 被应用层明确拒绝 → 计死；无判词（传输错 / 5xx / 429 / HTML 拦截页）→ 只软冷却。冷却用 `CooldownSoftRate` 而非固定 60s，防「chat 恒 401 但 refresh 恒成功」的降级 token 每 60s 轮换一次 RT（1440 次/天） |

顺带给 `pool.Status` 补 `session_dead_fails`（`614e7b4` 的测试要读它；运维也能一眼看出某号是刚踩一次抖动、还是真在往禁用走）。

### 三、流式断流：首帧之前断流改为换号重试（2026-10-24 线上）

线上现象：DSH 偶发「对话失败」，日志是 `WARN: [server] stream acct=… model=…: upstream
read error: upstream stream read failed: unexpected EOF`，流水行 `stream | 502 | TTFB=3845ms |
total=49.0s | out=stream_error | try=1`。

`unexpected EOF` 是上游在 chunked 响应中途关连接。不是我们的超时：超时会报
deadline/timeout，且 `upstream.idle_timeout_seconds` 默认 300s，45s 的静默不会触发。
按「断在第几帧」分两种处置：

| 形态 | 旧处置 | 新处置 |
|---|---|---|
| **首帧之前就断**（一个字节都没写给客户端） | 伪 200 + error 帧 —— 客户端只能把整个回合判死，而此刻换个号本可以完全透明 | **换号重试**；名额用尽才回正经的 502 JSON（客户端可按可重试处理） |
| 吐了若干帧后断 | 补 error 帧 + `[DONE]`（正确，救不回来） | 不变，但 WARN 行补上「断了多久 / 断在第几帧」 |

实现：`StreamHint` 记 `wroteAny`（任一次写成功即置位）。读错误且 `!wroteAny` 时**不写**
error 帧与 `[DONE]`，直接返回 `ErrStreamBrokeBeforeFlush`（包装 `errUpstreamRead`，
旧口径 `IsUpstreamReadError` 仍成立）。此刻响应头还没发出（`WriteHeader` 由首次写触发），
handler 因此能 `continue` 换号，并把 `st.status`/`st.outcome` 复位，让流水行反映最终
真正服务成功的那次。

边界刻意钉在「字节」而不是「内容」：`role` 帧一旦写出，客户端就已经看到一条流，再开
一条会在同一个 HTTP 响应里串流 —— 所以只有**一个字节都没发**才算可重试。线上这条
（TTFB=3845ms 已吐帧、45s 后断）属于第二种，救不回来，但至少现在能看清断在第几帧。

顺带：`chatStatsReader` 加 `Frames()`，断流 WARN 从 `upstream read error: %v` 变成
`upstream read error after 45.2s (frames=312): %v`。

### 四、静默回合：模型不调工具就收尾 → 强制 required 重发（2026-10-24 线上）

线上现象（用户原话「使用时会报错……随后对话无报错停止」）：`WARN: [server] stream
acct=… model=deepseek-v4.1-flash-sg: finish_reason=stop with zero tool_calls despite 82
declared tool(s) (silent stop; client may treat the turn as complete)`。

客户端声明了 82 个 tools，模型回 `finish_reason=stop`、零 `tool_calls`、零正文 ——
agent 回合就此静默结束，用户只能手动再催一句。此前这条 WARN 是**唯一**痕迹
（issue #44 的原始决策是「只记日志、不改成错误」，因为「模型判断不需要工具、直接回答」
是合法行为）。

本版加**救援**而不是改判：只在「整条流一帧真内容都没有」时动手，且对客户端不可见。

| 环节 | 做法 |
|---|---|
| 扣帧 | `WithHoldUntilContent`：`role` / `finish_reason` / 纯 reasoning 这类非内容帧先扣住（上限 256 帧 / 64KB），出现正文或工具调用才整批刷出 —— 正常流延迟零变化 |
| 判定 | 扣到流尾仍无内容 → `StreamHint` 返回 `errSilentEmptyTurn`，**一个字节都不写** |
| 重发 | handler 把 `tool_choice` 改成 `required` 重发一次（`forceToolChoiceRequired`）；只改「客户端没钉死工具选择」的请求，`none` / 具体函数名一律不动 |
| 兜底 | 只重发一次（`silentRetried`）；第二次不扣帧，按原样透传，不会无限重试 |

扣帧边界刻意收得很窄：**只扣 `role` / `finish_reason` 这类空壳帧**。思维链
（`reasoning_content`）一律直写 —— 思考型模型先吐几十 KB 思维链，扣住会让客户端的
「思考中」先卡顿再一次性倾倒，那是每条正常请求都会吃到的体验回退，代价远大于
「纯思考后 stop」这一种罕见形态救不回来。

为什么不 NoteFailures：这一跳上游是**合法响应**（200 + 完整流），卡住的是模型的选择，
记成连败会把健康号降权出池。

顺带两处诊断修正：

- `chatStatsReader` 加 `ContentBytes()`，静默 WARN 从「零 tool_calls」变成带
  `content=0B tool_choice="auto"` —— 一眼区分「模型什么都没说」（已救援）与「模型改说
  人话、把工具晾在一边」（模型行为，网关只能记录）。
- `tool_choice=none` 时不再打这条 WARN：那种请求上游根本没收到 tools，模型不调工具是
  **正确行为**，此前把正常回合报成了故障。

### 五、传输层失败不再把单账号池放大成 502（2026-10-24 线上）

线上现象：`ERR: [upstream] chat_stream acct=…: transport error: Post "…/v2/chat/completions":
read tcp …: read: connection reset by peer`，流水行 `stream | 502 | TTFB=- | total=10.0s |
out=http_error | try=1`。

`try=1` 是关键：**一次都没重试**。传输层错误分支把失败号留在 `tried` 里，下一圈
`PickExcludingForRealm` 选不到号 → 终端的 `no_healthy_account` 被改写成 502
`upstream_unreachable` —— 一次瞬时连接重置被放大成「网关连不上上游」。

而传输层失败**跟账号无关**：同一个 realm 的所有号打的是同一个上游 host
（cn 全走 `copilot.tencent.com`），换号只是换 token。所以放开重选同一个号是安全的：

| 项 | 改动 |
|---|---|
| 重试 | 传输层错误后 `delete(tried, acct.UID)`，单账号池也能重试；次数仍受 `MaxRotate` 约束 |
| 连败计数 | 同一个号一次请求只计一次（`transportCounted`）—— 否则一次抖动被记 3 次，两次抖动就把唯一那个号推过降权阈值（默认 5） |
| 测试提速 | `TestMain` 真的把 `rotateBackoffBase` 归零（backoff.go 里那句「TestMain 已置 0」此前是空头承诺），server 套件从 ~10s 降到 ~6s |

终端语义不变：重试仍全失败时照样 502 `upstream_unreachable`，账号不禁用。

### 六、`context canceled` 是客户端先走了，不该报成上游故障（2026-10-24 线上）

线上现象：`ERR: [upstream] chat_stream acct=…: transport error: Post "…/v2/chat/completions":
context canceled`。

`context canceled` 意味着**出站请求的父 ctx 被取消**，也就是客户端（DSH）先走了：
它自己的超时到了、用户点了停止、或页面关了。这不是上游故障，但日志按 ERR
"transport error" 打出来，排障方向完全反了 —— 会去查上游和网络，实际该查的是
客户端为什么先放弃。

| 项 | 改动 |
|---|---|
| 分级 | 父 ctx 已取消 → `INFO: 客户端已取消请求，放弃出站`；真实传输错误仍 `ERR: transport error` |
| 连接池 | 客户端取消时**不**清空闲连接池 —— 清池是给「连接坏了」用的，用户频繁点停止时按次清池反而拖慢后续请求 |
| 定位线索 | handler 的客户端取消分支补一行 INFO，带「客户端在 Xs 后取消」，这是判断「谁先超时」的唯一线索 |

配套钉子：`TestClientCancelDoesNotPenalizeAccount`（ctx 取消 → 不真打上游、连败 0、
不禁用、不再往死连接写响应）；`TestChatStreamContextRealTransportErrorStillErrors`
（对照组，别把两条路径合并掉）。

### 七、上游 10-24/10-25 增量（合 5 条 + 2 个片段）

上游 17 条提交去掉 merge 与 PR 分支原件后 11 个独立改动，逐条评估后合 5 条、
另取 2 个片段；2 条不用（见下）。

| 提交 | 内容 | 合并要点 |
|---|---|---|
| `cdad965` | 429 code 6000 按模型级限流（msg 含「切换其他模型」） | `IsModelRateLimit` 增加 6000，但**要求文案佐证**：不带该提示的 6000 语义未知，仍走账号级。此前 6000 落账号级 → 单模型超限被放大成整号冻结 2 小时，其他模型一并被殃及 |
| `1e70717` | 429 code 6020「queue.waiting」与 6021 同判渠道级排队 | `isQueueFullBody` 只认 `queue.full` 文本 → 6020 落 429 兜底成 `ErrSoftRate`，实测单次就让整号 `CoolSoft` 10 分钟。改成 `isQueueBody(body, lower)`：文案（`queue.full`/`queue.waiting`）+ 结构化 code（6020/6021）双判 |
| `f0c427d` 片段① | `auth.Parse` 归一 expiresAt 毫秒→秒 | 官方 CLI 凭据写毫秒（`1795254516410`），本仓按秒 → 到期时间推到公元 58800 年 → `NeedsRefresh` 恒 false → token 永不刷新 → 到期后账号**静默全 401**。归一挂在两条解析分支汇合处（嵌套形/扁平形都覆盖） |
| `f0c427d` 片段② | `isGlobalDomain` 认 `*.codebuddy.ai` | 官方 CLI 国际站域是 `www.codebuddy.ai`，与 `workbuddy.ai` 同后端不同主机名，而 token 只在签发域可用。不认它 → 国际站账号被判成 cn → 错域路由 |
| `185ce77` | 静默回合按 content 分级 | 我们那版带 `content=NdB tool_choice=...` 且加了救援，只取级别：`content > 0` → **INFO**（模型选择用文字回答是合法收尾，记 WARN 会进面板「错误汇总」兜底桶持续误报）；`content = 0` → 仍 WARN（救援没成才是真异常） |
| `21a6e45` | 401 求证收敛到 `upstream.VerifySessionByRefresh` | 把昨天内联的判据抽成 `VerifyVerdict`（`Alive`/`Dead`/`Inconclusive`）。这套判据上游已经踩了两次（chat 路径 + 面板探活），收敛后新加的 401 处理不会再各写一套 |
| `b58341f` | 封禁账号只读探活 + 余额趋势「可用 N/M」 | `POST /panel/api/accounts/{uid}/probe_ban`：用余额端点（最轻的只读端点，不占在途、不记连败、不参与选号）探上游是否已解封，**完全不改池状态**。11140 封禁号此前只能靠反复 revive 确认，而每次 revive 都会重新参与选号、立刻再撞 11140，可能加重风控 |

**两处与上游不同、刻意保留的**：

1. **无 RT（静态 API Key）仍按旧语义计死**。上游 `21a6e45` 把「无 RT」归 `Inconclusive`
   （只软冷却、永不判死），对静态 key 来说等于永不自动下线。我们在 handler 外层保留
   `RefreshTokenValue() != ""` 守卫，落到计死分支。
2. **`85e44b2` 不合**：上游说 `CooldownSoftForModel` 的 `Until` 被 `soft_rate_max`(2h)
   截断。我们的 `cappedSoftUntilLocked` 在 429 那次修复里已把 `softResetMax`(24h) 设成
   权威上限、`resetAt` 在 24h 内原样采用 —— 同一问题已覆盖。差别只剩「超过 24h 的荒谬
   值」：他们照抄，我们截到 24h，我们的更保守。

**未合**：`4b489a4`（禁用状态分类标签 + `disabled_at`）、`71e14a5`（任务中心默认收起）、
`b21e471`（账号池操作列槽位对齐）—— 前两条是面板 UX、第三条纯 CSS，按需再取；
`f0c427d` 主体（`loginsite` 包 + 登录码语义 + 站点三选一 + UA 2.174.0，1491 行）
需要真实登录实测，单独一轮做。

### 八、面板与登录：操作列对齐、禁用状态分类、登录码语义、UA/version

| 提交 | 内容 | 合并要点 |
|---|---|---|
| `b21e471` | 账号池操作列固定槽位对齐 | 七个槽位（签到/余额/任务/探活/选号/禁用/移除）按 grid 固定列宽，缺位留空 span —— 否则「解冻/暂停/恢复」互斥、企业号没有签到/任务，按钮个数随行变化、整列左右错位。另两处：`td.acts` 恢复 `table-cell`（通用 `.acts{display:flex}` 会把 td 踢出表格布局 → `vertical-align:middle` 失效 → 按钮顶对齐、行线参差）；按钮固定 `height:26px` + `border-box`，消除 primary 与 ghost 的行高差 |
| `4b489a4` | 禁用状态分类标签 + `disabled_at` | `disabledKind()` 按 reason 归四类（上游封禁 / 登录失效 / 鉴权失败 / 手动禁用），各带语气色与**建议动作**（如「需在官方申诉，解冻无效」）；`disabledAge()` 显示「禁了多久」；`disabled_at` 从 `entry` → `state.json` → `Status` 全链打通，`revive` 时清零。`disable` 端点支持可选 `{reason}` —— 原先把原因写死成「面板手动禁用」，任何来源的禁用都显示成管理员操作 |
| `f0c427d` 片段③ | 登录码语义 | 新增 `internal/loginsite`（UA / 版本 / 码表 / 站点表唯一来源，面板与 `cmd/login` 共用）。`11217/12151` → pending 继续轮询；`12005/11212/11216` → 终态，立即报错并透出上游 msg。此前**任何** `code != 0` 都当 pending，许可类错误空转到 15 分钟 TTL，用户只看到「加账号一直转圈」 |
| `f0c427d` 片段④ | UA / version 对齐 | UA `CLI/2.63.2` → `CLI/2.174.0`（与授权链接 `version=2.174.0` 同源）；`ww_device_nonce` 只在 workbuddy 站且部署侧提供 `CODEBUDDY_LOGIN_DEVICE_NONCE` 时追加 —— 本仓没有官方桌面端设备指纹 SDK，不伪造 |

**没做的两条，理由**：

- `71e14a5`（任务中心默认收起已完成/不适用行）—— **本仓无落点**。我们没有「任务中心
  队列」这个视图：`renderQueue` / `qcList` / `tcSummary` / `tcEmpty` 全不存在，只有单号的
  `openTasks` 弹窗（`app.js` 里那句「该界面已下线」说的就是它）。
- `f0c427d` 的 `intl` 站点（`www.codebuddy.ai` 登录）—— 现有账号都是 cn / workbuddy
  签发的，接入要真实登录实测。没有可登录账号时硬做只会做出「能发起登录、poll 必然
  失败」的半成品。路由侧已认 `*.codebuddy.ai`，手写 auth 文件导入的 intl 账号能正常
  走 global，只是面板没有发起登录的入口。

**测试侧顺手补的两处**：

- `patches/test.sh` 的全量轮加上 `cmd/login` —— 它一直有测试但**从来没被执行过**
  （`ALL_PKGS` 只列 `internal/*`），等于那批 realm/登录码断言形同虚设。
- `cmd/login` 的 `fatal` 输出抽成 `errWriter`，测试才能断言「终态码把上游 msg 抛给
  用户」，而不是只看退出码 —— 只测退出码的话，文案退回那句无意义的「请确认已登录」
  也测不出来。

**没法验的部分（没有可登录账号）**：`version=2.174.0` 是否被上游登录页接受、终态码
集合是否与线上一致 —— 这两条是照上游真机实测结果移植的，本仓只能用 httptest 验判据
与流程，不能验上游行为。真加账号时如果报错，先看面板是否立刻显示上游 msg（而不是
一直转圈）：显示 msg 说明码表生效，把 msg 发我。

### 未合并

| 提交 | 内容 | 判断 |
|---|---|---|
| `9151570`（10-24 批） | 错误汇总 title 用全文 + 前端切片严格模式 | **主体无落点** —— 我们整个没有错误汇总视图（无 `internal/panel/errors.go`、无 `ErrStat`、`app.js` 无 `renderErrorSummary`），`sample_full` 无处挂 |
| `f6b6324`（10-24 批） | README 徽章更新（Go 1.26.10 / API 含 Anthropic） | **不适用** —— 工具链是 go1.27.2，也没有 Anthropic 路由 |

### 测试

**一（9 条）新增 25 个用例**，按风险挑关键的：
`TestSecondCreditsIssue222` / `TestSecondCreditsNormalMaxKept` / `TestSecondCreditsSingleCandidate`
（企业 `1<<40` 哨兵不进权重分母，正常最大值仍保留）；
`TestScheduledKeepaliveRefreshesWithinWindow` / `TestScheduledKeepaliveSkipsFreshToken` /
`TestScheduledKeepaliveNegativeWindowNoFilter` / `TestScheduledKeepaliveDefaultWindowWhenUnset` /
`TestScheduledKeepaliveExpiryMissingOrExpired` / `TestKeepaliveRefreshWindow` /
`TestSetKeepaliveRefreshWindowHot`（临期窗口七分支，含「窗口 <= 0 视为不过滤」）；
`TestDailyBudgetBurstGuard` / `TestDailyBudgetCacheGuard` / `TestDailyBudgetStopsAtLimit` /
`TestDailyBudgetGuardsOffByDefault`（两道闸 + 默认关闭）；
`TestChatBusyBadJSON` / `TestChatBusyLevels`（`/v2/chat/busy` 契约）；
`TestCompatDeepSeekSearch` / `TestDeepSeekSearchClientDetection`（count 兼容）；
`TestStatsReaderSeesToolCalls` / `TestStatsReaderSeesNoToolCallsOnStop`（静默回合）；
`TestExpertExperienceSpecsRegistered` / `TestRunExpertExperiencePicksExpertByID` /
`TestRunExpertExperienceUnknownCode` / `TestRunExpertExperienceFallsBackToStaticSpec`（4 个专家任务）；
`TestThemeBootScriptRunsBeforeStyles`（首屏主题预热）。

**二（4 条）新增 10 个用例**：
`TestThinkingHonorsEffortOff`（snake `off` / camel `none` / off+enabled thinking / 大写带空格
四分支，断言 `thinking.type=disabled` 且档位字段被删）、
`TestThinkingEffortOffNotLeakedToOtherModels`（非 deepseek 不注入 thinking，但非法档位值清掉）、
`TestApplyModelTiersProOnlyFallback`（空 tiers 也挂 Pro Only / 上游文案不被覆盖 / 目录外不造条目）、
`TestCapacityRequiresBearerKeyAndModel` + `TestCapacityRejectsUnconfiguredKey` +
`TestCapacityCountsHealthyModelAccountsWithoutInFlightFiltering`（在途满载不计入过滤）+
`TestCapacityHonorsRealmAliasesAndHiddenModels`（realm 前缀 / 别名 / 隐藏模型归 0）、
`TestGateway401TransientNotDisabled`（refresh 成功 → 不禁用、计数清零、新 RT 落盘）+
`TestGateway401RefreshBlockedNotDisables`（refresh 被边缘拦 502 HTML → 不计死）+
`TestGateway401RealDeadStillDisables`（refresh 被应用层拒 → 达阈仍禁用）。

**三（断流）新增 4 个用例**：`TestStreamHintBrokeBeforeFirstFrameWritesNothing`
（首帧前断 → 一个字节都不写、不 flush、错误可识别）、
`TestStreamHintCommentLineThenBreakKeepsFake200`（已写过心跳行 → 头已发出，退回旧收尾
且**不得**报成可重试）、`TestStreamRetriesWhenUpstreamBrokeBeforeFirstFrame`
（两个账号，首个断流 → 客户端拿到完整流、上游被调 2 次且不是同一个号）、
`TestStreamEarlyBreakReturns502JSONWhenRetriesExhausted`（名额用尽 → 502 JSON + hint，
SSE 头撤净、不写任何 `data: ` 帧）。

**四（静默回合）新增 8 个用例**：`TestStreamHintSilentTurnWritesNothingWhenHolding`
（扣帧时一个字节都不写、不 flush、错误与断流/空流口径分开）、
`TestStreamHintSilentTurnWithoutHoldKeepsLegacyBehavior`（不扣帧时行为零变化）、
`TestStreamHintHoldFlushesBufferedFramesOnContent`（扣住的 role 帧按序刷出）、
`TestStreamHintHoldToolCallsAreContent`（工具调用算内容）、
`TestForceToolChoiceRequired`（8 分支：缺省/auto 两种形态改写，none 两种形态、钉死
函数、无 tools、非法 JSON 一律不改）、`TestForceToolChoiceRequiredKeepsBigNumbers`
（`seed` 超过 2^53 不被改写精度）、
`TestStreamSilentStopRetriesWithRequiredToolChoice`（端到端：零内容 stop → 重发带
`tool_choice=required` → 客户端拿到工具调用，且从未见到被丢弃那跳的 `finish_reason=stop`）、
`TestStreamSilentStopNoRetryWhenToolsOff`（`tool_choice=none` 不重发）、
`TestStreamSilentStopRetryWorksWithSingleAccount`（单账号池 + `MaxRotate=1` 也有救援
机会：救援名额独立于轮转额度，且静默那个号会从 `tried` 摘掉以便重选）、
`TestStreamHintHoldLetsReasoningThroughImmediately`（思维链帧不被扣住，钉死上面的边界）、
`TestStreamHintHoldFlushesOnSilentTurnWhenAlreadyWrote`（客户端已收到心跳行时静默判定
跳过，扣住的 role/finish 帧仍须刷出，不能被 `[DONE]` 顶掉）。

**五（传输层）新增 2 个用例**：`TestTransportErrorRetriesSameAccount`（单账号池 +
一次 `connection reset by peer` → 重试同一个号并 200）、
`TestTransportErrorCountsOncePerAccount`（重试全失败 → 502 `upstream_unreachable`、
打满 `MaxRotate`、连败只记 1、账号不禁用）。

**六（客户端取消）新增 3 个用例**：`TestChatStreamContextClientCancelIsNotTransportError`
（父 ctx 已取消 → 不真发请求、返回 `context.Canceled`）、
`TestChatStreamContextRealTransportErrorStillErrors`（对照组，真实传输错误不被误判成取消）、
`TestClientCancelDoesNotPenalizeAccount`（端到端：不罚号、不写死连接）。

**七（上游 10-24/10-25 增量）新增 16 个用例**：
`TestClassifyQueueWaitingIsUpstreamBusy`（6020 文案/code/换状态码三分支 + 6021 回归 +
`requestId` 含 6020 不误伤）、`TestIsModelRateLimit` 补 6000 三例（带文案命中、
无文案不命中）、`TestNormalizeExpiresAt`（6 分支，含阈值两侧）、
`TestParseNormalizesExpiresAtBothShapes`（嵌套形/扁平形都必须归一）、
`TestIsGlobalDomainRecognizesCodebuddyAI`（含 `codebuddy.ai.evil.test` 反向）、
`TestVerifyAliveOnRefreshOK` / `TestVerifyDeadOnAppReject` /
`TestVerifyInconclusiveOnGateway401`（⭐ refresh 端点自己也被拦）/ `On5xx` / `On429` /
`WithoutRefreshToken` / `TestVerifyNilSafe`、
`TestProbeBanLiftedWhenBalanceOK`（含「不改池状态」断言）/ `StillBannedOnAccountFault` /
`BlockedWhenRefreshStillWorks`（⭐ 401 分不出来时靠 refresh 求证）/ `SessionDeadWhenRefreshRejected` /
`InconclusiveOn5xx`、`TestRealmCodebuddyAIIsGlobal`（走 `Realm()`/`IsGlobal()` 真实入口，
不只测 `isGlobalDomain` —— 函数被内联后单看二进制常量无法反推判据是否生效）。

**八（面板与登录）新增 23 个用例**：`TestAppJSDisabledKindAndAge`（四类禁用成因 +
六种时长 + 空/坏时间戳）、`TestDisabledAtSetOnDisableAndClearedOnRevive`（含 RFC3339
与「落在刚刚附近」断言）、`TestDisabledAtPersists`（落盘 + 重新加载后仍在）、
`internal/loginsite` 9 条（码表 pending/fatal/未知码不误判、realm→站点、三端点、
`version` 补齐/不覆盖、`ww_device_nonce` 只对 workbuddy 且需部署侧提供、坏 URL 原样
返回）、`TestLoginPollFatalCodeReportsImmediately`（三个终态码 → 502 + 上游 msg + 清会话）、
`TestLoginPollPendingCodeKeepsPolling`、`TestLoginPollUnknownCodeTreatedAsPending`、
`TestLoginStartDecoratesAuthURL`、`TestPollFatalLicenseCodes`（CLI 侧透出上游 msg、
不落进 pending 提示）、`TestPollPendingCodeDoesNotFatal`。

**951 通过 / 0 失败**（server 144 / upstream 268 / panel 76 / pool 203 / scheduler 85 /
auth 33 / session 24 / reqlog 10 / usage 16 / redisstore 7 / credithist 8 / cmd-server 61 /
cmd-login 7 / loginsite 9）。
口径是逐个跑测试二进制数 `--- PASS`（顶层用例），与上一版手工统计的 808 不同源。

## v1.35.2

**本版 = 23 条上游移植 + 两轮代码审查（47 条缺陷）+ 429 冷却修复 + 品牌词改零宽形态。**

六个部分按影响排序（一～三为本仓自有修复，四～六为移植与审查）：

**四、上游 misakano7545 移植（23 条）**：model_fallback（6004 限流同账号改道等价模型）、
余额趋势视图、`/v1/search` 与 `/v1/fetch`、models.aliases、静态 API Key 账号（精简版）、
dump 诊断开关、启动补跑去重、账号级摊开按计划时刻、实时繁忙度、11148/11133 请求级错误、
网关 401 归 session 死、缓存槽按对话分配、tier 透出、旅行端点、scheduler 时点枚举重构等。

**五、代码审查 19 条**：重编码丢精度（`UseNumber` + 不转义 HTML）、热更丢表、
空 for 循环、跳过名单键不一致、在途名额缺失、`Hits` 被清零等。

**六、应用缺陷审查 28 条**：search/fetch nil panic、夜猫子漏 disabled 门控、
摊开只排序不等待、降级用量记错模型、`cmd/credit` 企业号显示 0、别名流式回显等。

前三条为本仓自有修复：

1. **429 冷却被 2h 封顶截断**（真 bug，直接导致「冷却过了还是 6004」）：上游说 10 小时后
   恢复，网关只认 `soft_rate_max`=2h。拆出 `soft_reset_max`（默认 24h）专管权威墙钟，
   `soft_rate_max` 回归「无重置时间时的退避封顶」本职。
2. **身份句品牌词改 `DeepSeek`+U+200B+`Harness`**：1.35.1 用的是「换成另一个词」，
   本版改成零宽空格 + 换词双层，源码写 `\u200B` 转义（裸零宽字符在 diff / 终端不可见，
   也没法 grep）。数字错误码那条结论不变（仍走边界正则，不插零宽）。
3. **发布脚本 假成功**：`-c user.name "$OWNER"` 被 bash 拆成 4 个参数，git 把 owner
   当子命令；`|| true` 把失败吞掉，于是「reset 挪走本轮提交 → 新提交没建出来 → 推旧 HEAD →
   打印已推送」。已改成 `-c name=value` + 失败显式退出。

### 一、429 权威重置墙钟被退避封顶截断（2026-10-23 线上实测）

**现象**：上游 429 文案写「您的使用量已超出频率限制，将在 2026-10-23 16:26:37 UTC+8 重置」
（约 10 小时后），网关却只冷却 2 小时；冷却一过立刻再撞 6004，客户端表现为
「一直 429、永远好不了」。

**根因**：`cappedSoftUntilLocked` 把**两种上限当成一个**用 —— `soft_rate_max`（默认 2h）
既是「没有重置时间」时的指数退避封顶，又被拿来截断上游给的**权威重置时刻**
（`min(resetAt, now+soft_rate_max)`）。上游说 10 小时，代码只认 2 小时。

**修法**：拆成两个旋钮，语义分开：

* `soft_rate_max`（默认 2h，行为不变）：只管「不知道上游何时恢复」的指数退避封顶；
* `soft_reset_max`（**新增**，默认 24h）：上游明确给了恢复时刻时的**合理性上限**，
  只用来挡荒谬的解析结果（脏缓存文案 / 时钟错乱），正常墙钟原样采用。

`cappedSoftUntilLocked` 现在是：未来时刻 → `min(resetAt, now+soft_reset_max)`；
过期/零值 → 原来的有界退避 `min(now+base, now+soft_rate_max)`。6004 的模型级冷却与
非 6004 的账号级冷却共用这个函数，两条路径一起修好。

配置 `cooldown.soft_reset_max`（`config.example.json` 已加），env `WB2A_SOFT_RESET_MAX`，
热改生效（`reload` 里同步 `SetSoftResetMax`）。

### 二、DSH 身份句品牌词改成 DeepSeek\u200BHarness

1.35.1 的处理是「把品牌词换成另一个词」（`DeepSeek`+空格+`Harness` → `DeepSeek`+`Runtime`），
当时明确写了「插零宽空格那条路对数字错误码无效，故不采用」。本版只针对**品牌词**换方案：

* 改写值 = `DeepSeek` + **U+200B（零宽空格）** + `Harness`，两层同时动 ——
  中间不是 0x20 而是零宽空格（逐字匹配原串不再命中），后半段也换词
  （即便上游把零宽字符归一化掉，归一后的 `DeepSeekHarness` 与原句仍不同形）；
* 源码写成 `\u200B` 转义，不写裸零宽字符：裸字符在 diff / 终端里不可见，审查时看不出
  改了什么，也没法 grep；
* 特征表仍保留被拦原串（`DeepSeek`+空格+`Harness`）作为触发条件 —— 它要能被识别出来才谈得上改写；
* 单测从「断言含替代词」改为：不含原串、含 ZWSP 形态、**旧替代词彻底消失**、幂等、
  正文多次出现全部替换（`Count == 2`）。三个串一律常量拼接构造，不手打整词
  （这个品牌词在终端里空格形态和零宽形态渲染出来一模一样，手写迟早写反）。

数字错误码（`11‑-128` / `11‑-128`）**不在**这条路上：仍由 `sanitizeCodeRe` 的边界正则处理，
不插零宽 —— 上游会归一化数字串，插了也白插。

### 三、发布脚本与仓库卫生

* **发布脚本 的 `-c` 分词 bug（假成功）**：`git -c user.name "$OWNER" -c user.email "..."`
  会被 bash 拆成 `-c` / `user.name` / `adeahejshshsh` / … 四个 argv，git 把 owner 当子命令
  （`git: 'adeahejshshsh' is not a git command`）；那一行原来挂着 `|| true`，失败被静默吞掉。
  连锁后果：`reset --soft FETCH_HEAD` 已把本轮提交挪走、新提交没建出来，push 推的是旧 HEAD
  （Everything up-to-date），脚本照样打印「已推送」。已改成 `-c name=value`，且重新提交失败
  直接 `exit 1`，不再假绿。
* **`workbuddy2api-panel/signin`（10MB 编译产物）误入暂存**：tar 增加排除项，`.gitignore`
  补同名条目；已推上去的那份用 `git gc --prune=now` 清掉游离提交。
* **维护者笔记 记录发布规矩**：每次改动都必须提交（默认档只推源码），Release 只在需要
  可安装包时才发。

### 四、上游 misakano7545 移植（第一批，2026-10-23）

按「0.1 必须跟 / 0.2 建议跟」清单逐条 cherry-pick，冲突逐个手工适配（我们的树有 24 批
独立修复，直接套补丁会互相踩）。本批已落地 4 条，均带测试：

| 提交 | 内容 | 落地情况 |
|---|---|---|
| `02639df2` | `stop` 字符串形态归一为数组 | 全量移植（函数 + 用例）。上游把 stop 定义成 `[]string`，客户端发字符串即 400 `11101`，网关判 ErrBadParams 但**仍轮换** → 全池试完报 503 |
| `e7c42b9c` | 账号级冷却字段落盘惰性清洗 | 只取 `persist.go` 的落盘判据；配套的 `persist_guard_test.go` 依赖未移植的「损坏 state.json 要打日志」行为，未收 |
| `e278bf3a` | 刷新后落盘有界重试 | 取 `SaveAtomicRetry` + 三处调用点；`RefreshTokenIfNeeded` 封装在未移植的 `280fee08` 里，handler 处改回我们的 `RefreshToken`（`NeedsRefresh` 已在上一行判定） |
| `c7ce5fb8` | 字符串 content 里的图也识别 | `hasImagePart` 改用 `json.RawMessage` 逐条解析；用例里的 `imagePartIfPresent` 属未移植提交，断言已移除 |
| `00fea446` | 透出上游付费层级 tier | 模型结构体加 `Tier` 字段 + 面板「Pro Only / 订阅优先」标签；同提交里的 `SupportsImagesSet` / `GenerationKind` 属别的提交，未收 |
| `2089c262` | 网关 401（APISIX invalid_token 页）归 session 死亡 | 新增 `IsGatewayUnauthorized`（401 且无业务信封）；分类链插在 `sessionDeadMarkers` 之后；handler 侧走**连续阈值**才禁（一次就禁会在上游抖动时把整池打光） |
| `56057810` | body 侧补 conversationRequestId | 只取 `injectConversationFields` 调用 + `conv_fields.go`；同提交的 `prepareBody` 三返回值重构属别的提交，保持我们单返回值签名 |
| `0eb9e37d` | **model_fallback：6004 限流时同账号改道等价模型** | 本轮最大一条。取 `curModel` / `fallbackTried` / `fallbackTo` / `applyFallback` 全套 + 两处调用点（选不到号时先降级、6004 时同账号换模型重试）。**剔掉**同块里的 busy-wait（issue #46，我们没这套 helper）与 hard-credit 细化；6 条用例全过，含「全池该模型冷却时降级而非报 503」与「A→B→A 不循环」 |
| `2892e6a8` | 诊断开关 `WB2A_DUMP_UPSTREAM` | 落上游原始报文（`upstream.dump_dir`，默认空 = 不落盘，正文含用户提示词）。与 `DNSServers` 字段并存 |
| `575611b5` | `upstream.dump_max_bytes` | dump 请求体上限可配（issue #44），干净合入 |
| `e4ef71a7` | `models.aliases` 模型名映射 | 手工实现（未整条 cherry-pick）：`config.Models.Aliases` + `livecfg.NormalizeModelAliases`（键归一化小写、裸名登记两域、非法条目丢弃）+ handler 在 **hidden 检查之前**解析别名并重写出站 body 的顶层 `model`。非流式响应把 `model` 覆写回客户端原发名（严格校验的客户端不报错）。**流式帧的回显未做**（要穿到 SSE 中继里，单独一趟） |
| `44219be4` | `POST /v1/search` 官方联网检索透传 | 新文件 `server/search.go` + `upstream/search.go`；只补一条路由 + 一个 `requestLevelFailFastKind` helper（该 helper 原本在未移植的 images.go 里）。搜索用例里「X-Conversation-ID 必发」那条断言按本仓口径改成只验 RequestID/MessageID（我们不伪造会话 ID） |
| `3d5900fd` | `POST /v1/fetch`（DSH 网页抓取） | 依赖 search 落地的 `WebFetch`/`searchAttempts`，本次一并补齐；路由挂在 `/v1/search` 之后 |
| `2737aed3` | 模型与档位显示官方实时繁忙度 | 取 `internal/upstream/modelbusy.go` + 面板模型列表繁忙度列；**剔掉**同块的出图模型（`GenerationModels` 属未移植的 images 提交），并把该用例一并去掉。繁忙度查询用与目录同一批账号（`cnAcct`/`globalAcct`），不额外选号；查不到就不填字段、不编造 |
| `0b6fe19a` | 账号级摊开改按计划时刻顺序执行 | 用 `spreadPlan`/`plan.order`/`plan.wait` 替换我们原来的「串行延迟」（`accountDelay`）；偏移按「任务｜uid｜日」哈希，当天确定性、重启不重排。新增 `schedule.account_spread_minutes` + `account_spread_min_gap_seconds` 两个配置项；五个任务函数加 `spread bool` 参数（排程 true / 面板手动 false，手动点击不该等半小时）；补 `cst.Day`、`spreadEnabled` |
| `e1735298` | **余额趋势视图** | 新包 `internal/balance`（643 行 + 658 行测试，原样入库）+ 面板新视图。手工合并点：`scheduler.Config.Balance` 采样钩子挂在我们自己的 `RunBalanceRefreshNow` 循环里；`app.js` 只追加视图代码（752 行）并补 `TITLES`/`go()` 路由；`index.html` **不取对方整份**（会带进一套不同的配置表单版本），只加导航 + `<section id="view-balhist">` + 余额趋势专用样式 |
| `44de7912` | scheduler 重构：`enabledSlots` 统一时点枚举 | 把「有哪些任务族 / 下次何时跑」收敛成一个口径，`nextWake` 与 `missedToday` 共用。我们这版没有 `nextFireKind`/`JitterMinutes`，改用现有 `nextFire`（无抖动，行为不变）；另补 `taskKind.String()` 供落盘去重记录用 |
| `2999a8d2` | 启动补跑同一天只跑一轮 | `RunStampFile`（与 state.json 同目录的 `task-runs.json`）+ `runstamps.go`。没有它，每次重启都会把当天已过的时点重打一遍上游 |
| `cce39c30` | 按号旅行端点 `POST /panel/api/accounts/{uid}/travel` | 只取端点 + `RunTravelNowFor`；`travelOne` 我们这版带 ctx，按号入口用 `context.Background()`（面板点击没有请求上下文可继承）。同提交带的 `task_realm_test.go` 依赖未移植的 `globalTaskWriteMessage`，未收 |
| `f9b2f07a` | 只发 user_id 的客户端也按对话分配缓存槽 | `ChatMeta.CacheKeyID` 新增；`prepareBody` 多带一个 cacheKeyID 参数（sessKey 为空时用 `session.DeriveCacheKey(body)` 内容派生键）。修 issue #5「glm-5.3 大上下文命中率掉到 0.2%」 |
| `79a70ef8` | 11148 工具配对断裂 → 400 fail-fast | 新增 `ErrToolMismatch` + 分类（**判在 5xx 兜底之前**，上游会套 5xx 外壳）+ handler fail-fast 分支 + hint「开新会话」。此前落 ErrClient 会全池轮转、每个健康号白记一笔连败，末端还把确定失败伪装成 503 |
| `c587c090` | config.example 守卫 + model_fallback 文档 | `pool.model_fallback` 进示例配置；新增 `TestConfigExampleIsValid`（守卫示例 JSON 合法 + 新键可见）。同提交的 brand_scope 断言随未移植字段一并去掉 |

顺带修两处**与移植无关**的定时炸弹：

* `TestArchivePruneHonorsSize` 把文件名日期写死成 `2026-09-2x`，真实日期越过 30 天保留期后
  会被「年龄」先清空，断言却还在怪大小裁剪 —— 10-23 之后每天必红。改为按今天生成文件名。
* `TestCheckinDoneExpiredYesterday` 见前文（`cst.DayKey`）。

**静态 API Key 账号（`5ce1a2f4`）—— 精简版已落地**：不碰成长任务链，只做
「建号 / 选号 / 额度」+ 任务入口门控。改动清单：
`auth.IsAPIKey()`（`ck_`/`pt_` 前缀，落盘形态里唯一稳定判据）+ `UsesEnterpriseBilling`
+ `SupportsPersonalGrowth`/`SupportsPersonalEndpoints`；`NeedsRefresh` 对静态 Key 恒 false
（refresh 只认 OAuth 设备流，否则会被当坏号冷却换号）；`pool.Status.APIKey` 字段；
额度查询分流到企业口径端点（个人 `get-user-resource` 对静态 Key 恒返回空 Accounts）；
`POST /panel/api/accounts/add_apikey`（先拿企业端点探测有效再落盘，坏 Key 不入池）；
调度器 5 处门控从 `IsEnterprise()` 换成 `SupportsPersonalGrowth()`；面板任务类入口统一
`accountByUIDForGrowth` → 400「该账号没有个人账号身份」；app.js 行内打「API Key」标记
并隐藏签到/任务按钮。

**未做的部分**：面板「添加 API Key」的图形入口（需要 index.html 新标签页），
目前用接口加号：

```bash
curl -X POST http://127.0.0.1:7863/panel/api/accounts/add_apikey \
  -H 'Authorization: Bearer <面板 api_key>' -H 'Content-Type: application/json' \
  -d '{"access_token":"ck_xxx","nickname":"我的 key"}'
```

**（原评估，保留备查）静态 API Key 账号整条 cherry-pick 评估**：22 个文件冲突，核心不是「加个字段」，
而是它与**成长任务重构**（PR #104：`globalTaskWriteMessage`、`ClaimReward` 四返值、
`taskProgressReached`）绑在一起；只并静态 Key 那一半，任务中心会编译不过，全并则等于把
整个任务链一起移植。静态 Key 账号本身适合独立开工：`auth.IsAPIKey`（ck_/pt_ 前缀）+
`SupportsPersonalGrowth`/`SupportsPersonalEndpoints` 门控 + 面板建号端点 + 企业计费口径。

**未落地（依赖我们还没移植的机制，强行套会编译不过）**：

| 提交 | 阻塞原因 |
|---|---|
| `0eb9e37d` `f1eca4ad` `c587c090` model_fallback | handler 冲突块里混着 admin audit / busy-wait(issue #46) / hard-credit 细化，整块取会引入不存在符号；需按我们的 chat 循环单独改写 |
| `5ee3b8fe` reserve_credits 兜底 | 依赖 `reserveBlocked` / `modelFreeOf`（未移植） |
| `065b088a` 品牌词作用域 | 与我们刚做的 ZWSP 改写叠加，需先定作用域语义 |
| `56057810` conversationRequestId | 与 headers.go 现有 trace id 逻辑耦合 |
| `79a70ef8` `280fee08` `2089c262` `2999a8d2` `3fb80272` `f9b2f07a` `54e9862b` `00fea446` `3d5900fd` `58262f31` `e1735298` `cce39c30` 等 | 逐个适配中，见 `.tmp/analysis/misakano-gap-20261023.md` |

### 五、代码审查 19 条（CODE-REVIEW-BUGS）

| # | 缺陷 | 处置 |
|---|---|---|
| 1 | `conv_fields.go` 用 `json.Unmarshal`+`Marshal` 重编码整份 body：>2^53 整数丢精度、`< > &` 被转义 | 改 `UseNumber` 解码 + `marshalNoEscape`（与 payload/cache_key 同口径） |
| 2 | handler 的别名/降级改写同款问题 | 同上，并在 server 包加 `marshalNoEscape` |
| 3 | `saveConfig` 的 `live.Store` 漏 `ModelFallback`/`ModelAliases`：**保存任意配置后降级表被清空** | 补两个字段 |
| 4 | `restartRequiredFields` 漏 8 个启动期装配键 | 补 `pool.model_fallback` / `models.aliases` / `prompt.identity_override_*` / `upstream.dump_*` / `schedule.account_spread_*` |
| 5 | 面板出图模型段是**空 for 循环**，`measured` 无人读 | 删空循环与死映射（出图模型本仓未移植），留注释说明 |
| 6 | 跳过名单键不一致：`skipNote` 用生效码、`skipReset` 用原始码 → 失败计数永不清零 | 统一用 `effectiveTaskCode` |
| 7 | `/v1/search`、`/v1/fetch` 不占在途名额 | 补 `Pool.Acquire`/`Release` |
| 8 | `CooldownSoftForModel` 整体覆盖条目 → `Hits` 清零，11102 的 6h→12h→24h 被打回 6h | 继承 `Hits` 与 `AuditOnly` |
| 9 | 全冷却兜底路径不查 `modelOffed` | 兜底补判据 |
| 10 | `healthy()` 不看 `modelOffed` | **不改**，补注释说明为何：模型维度门控属 `healthyForModel`；把「关了某个模型」当账号不健康会让 `/healthz` 在只关一个模型时就报无可用账号 |
| 11 | `doJSON` 的 ≥400 分支不解析 `Retry-After` | 补 `ParseRetryAfter`，与 `ChatStreamContext` 同口径 |
| 12 | `balance.flush` 用固定 `.tmp` 名，并发互相覆盖 | 改 `auth.ReplaceAtomic`（唯一 tmp + fsync） |
| 13 | `modelAlias` 每请求重建归一化表 | `sync.Once` 缓存 |
| 14 | `mergeV3Routes` 无调用点 | **保留**：代码内注释明确「供日后恢复多路探测」，不是遗留垃圾 |
| 15 | `mustJSONString` 无调用点 | 删除 |
| 16 | `readFile` 无调用点 | **保留**：`regression_20261021_test.go` 在用（删了测试编译不过） |
| 17 | `PickExcluding` / `PickExcludingForModel` 无生产调用点 | 保留（pool 测试覆盖在用） |
| 18 | `RecordModelRateLimitAudit` 无调用点 | 保留（6004 无重置时间时的展示台账入口，删除会改变面板语义） |
| 19 | `IsWafBlocked` 的文档挂在 `IsGatewayUnauthorized` 上方 | 文档归位 |

### 六、应用缺陷审查 28 条（代码审查报告-应用缺陷）

**P0（6 条，全部已修）**

| # | 缺陷 | 处置 |
|---|---|---|
| 1 | `/v1/search`、`/v1/fetch` 全部抢不到在途名额时 `lastErr` 为 nil → 末尾解引用 panic | `Acquire` 失败时写 `lastErr` |
| 2 | 夜猫子不过滤 `disabled`（其余任务族都有这道门） | 补 `st.Disabled` + `includeDisabledInTasks` |
| 3 | 活跃上报/夜猫子只排序不 `plan.wait` → 摊开配置对它们无效 | 两处改用 `plan.wait` |
| 4 | 11133 未归请求级 → 全池轮转 + 误罚号 + 末端 503 | 新增 `ErrModelParamInvalid` + 分类 + handler fail-fast 400 |
| 5 | `ErrUpstreamBusy`/`ErrChannelRefused` 仍轮转，与「换号无用」矛盾 | 两种 kind 直接 `break` |
| 6 | 模型开关按第一个冒号剥前缀，`qwen:7b` 被截成 `7b` | 只认 `cn:`/`global:` |

**P1（15 条，全部已修）**

| # | 缺陷 | 处置 |
|---|---|---|
| 7 | 余额趋势「刷新」与时间窗无事件绑定 | 补 `onclick`/`onchange` |
| 8 | 柱状图 `<title>` 裸挂 `<svg>`，悬浮提示错乱 | 包进 `<g>` |
| 9 | `request_metrics` 失败时丢弃已取回的 `request_logs` | 判据改「metrics 明确说关闭才算关闭」 |
| 10 | `balance.flush` 失败不恢复 `dirty`，采样批次丢失 | 失败回置 `dirty` |
| 11 | 启动补跑用宿主本地时间而非 CST | 改 `cst.Now()` |
| 12 | `model_fallback` 被误报需重启；`models.aliases` 的 live 写入是死代码 | 两个表都改读 live，移出重启清单 |
| 13 | 降级后用量/成本仍记在原模型名下 | `modelRate`/`delta.Model`/`NoteModelCost` 改用 `curModel` |
| 14 | global 窄表形态下面板误报「上游未返回可用模型」 | 回落到 `FetchGlobalModels` 的裸名列表 |
| 15 | 面板单号签到未跳过静态 API Key | 补 `IsAPIKey()` 门控 |
| 16 | `cmd/signin` 对 global 账号必然 FAIL | 补 global 门控（SKIP） |
| 17 | `cmd/credit` 企业/API Key 显示 0；不认扁平形 auth 文件 | 补企业口径端点 + `UnmarshalJSON` 兼容两种形态 |
| 18 | 按号旅行缺企业上下文门控、无账号级互斥 | 补 `skipBehaviorTask` + `tryLockAccount` |
| 19 | 任务中心扫描/券码/单号任务缺企业上下文门控 | 三处补 `IsEnterpriseSession()` |
| 20 | 补跑标记只在启动补跑写，正常排程不写 → 重启重跑 | 每批跑完即 `markRan` |
| 21 | 归档容量提示「0=不限」与实现（<=0 → 100MiB）矛盾 | 文案改为「留空 = 默认 100 MB」 |

**P2（7 条，全部已修）**

| # | 缺陷 | 处置 |
|---|---|---|
| 22 | 14003 轮转耗尽落 503 `no_healthy_account` | 末端补 `ErrModelBusy` 分支（503 + `model_busy`） |
| 23 | `balance.Stop` 未 `Start` 时永久阻塞；`Start` 不幂等 | `started` 原子标记 + `CompareAndSwap` |
| 24 | `versionedIndex` 包级单例，多 Panel 会串版本 | 缓存移到 Panel 实例 |
| 25 | 别名回显只覆盖非流式 | 新增 `WithModelEcho` 选项，SSE 帧同步改写 |
| 26 | `doJSON` 的 HTTP 错误分支不填 `HTTPStatus` | 补 |
| 27 | 按号旅行 skip 文案称「暂停」会被跳过，实际不会 | 文案纠正 |
| 28 | `ReviveJobService` 日志写死 7863 | 改 `GwConfig.port(ctx)` |

### 测试

新增 `TestCooldownSoftForModelHonorsResetBeyondSoftRateMax`（10h 权威墙钟不被 2h 截断）、
`TestCooldownSoftForModelCapsAbsurdReset`（30h 截断到 `soft_reset_max`=24h）、
`TestCooldownSoftRateHonorsResetBeyondSoftRateMax`（账号级同理）、
`TestSoftResetMaxParsedFromFile` / `TestSoftResetMaxDefaultsTo24h` / `TestBadSoftResetMax`；
`TestCappedSoftUntilExpiredResetFallsBackToBase` 的截断断言改注入 `softResetMax`
（原来拿 `softRateMax` 断言，正是本版要修的那个混淆）；
`TestDeepSeekHarnessBrandRewritten` 改写为 ZWSP 断言（含「旧替代词必须消失」）。
顺带修 `TestCheckinDoneExpiredYesterday`：日期改用 `cst.DayKey` —— Go 运行时读不到
`/etc/localtime` 时是 UTC，与北京日界差一天，每天 00:00–08:00（CST）必红。

**808 通过 / 0 失败**（server 104 / upstream 235 / panel 60 / pool 192 / scheduler 65 /
auth 29 / session 23 / reqlog 10 / usage 16 / redisstore 7 / credithist 8 / cmd-server 59）。


## v1.35.1

**本版 = 出站指纹对齐真机 + 业务码归一 + 积分历史台账 + 22 批审查报告修复。**

重点（按影响排序）：
- **出站指纹**：清掉 23 处 `wb2api-*` 自证前缀、消息/会话 ID 改成官方形态（时间前缀 32 hex / UUID v4）、
  补齐 OpenAI Node SDK 的 `X-Stainless-*` 头族、`X-IDE-Version` 按 realm 取值。
- **上游语义**：`11‑-128` 通道分流、`12153` 判会话失效、14003 模型繁忙、6004 只锁模型（不再整号冷却）、
  11102 负缓存、11140 三连击禁用。
- **可靠性**：refresh 单飞补 panic 出口（此前会**永久阻塞**）、state 落盘 fsync + `.bak`、
  计费重试可取消、思考吃光预算的空回复救援。
- **可观测**：积分变动流水（余额比对留痕）、模型锁池视图、请求日志 effort 列。
- **面板**：资源带版本串（CDN 后不再拿到旧 app.js）、Harness 身份句可配置、realm 分组待做。
- **时区**：日界/钟点/夜猫子窗口一律按北京时间（此前随宿主时区漂 8 小时）。

### 一、业务码归一（关键修复，kk-cao `ba71bf25`）

上游这条错误路径实际发的是 `{"code":11‑-128,...}`：**数字里带连字符，不是合法 JSON**；
日志/终端又把它渲染成 `11‑-128`。我们 v1.31.0 的通道校验检测用字面子串比较 + 要求合法 JSON，
**在线上从未生效过** —— 真实报文一律落 `ErrAccountFault`，健康账号被硬禁用。

* 新增 `normalizeBusinessCode`（只保留数字），三种写法归一到同一个键；
* `hasBusinessCode` 改为「JSON 结构遍历（归一比较）+ 原文正则兜底」
  （`"code"\s*:\s*"?([0-9][0-9\x{2011}-]*)"?`）；
* `isChannelRefused` 改用归一比较；
* `IsAccountRestricted` 补**排除软限流文案** —— 11140 也承载模型级限流
  （`The model provider is rate-limiting requests.`），那时账号健康，误禁用代价远高于短冷却。

### 二、出站指纹对齐官方安装包（防风控，kk-cao `ba71bf25` 二 / `9a4a4a87`）

依据 2026-10 解包官方 NSIS 安装包的 app.asar 实测：

* **平台段恒为字面量 `WorkBuddy`** —— 国际版 productName 虽是 "WorkBuddy AI"，
  出站 UA 第二段仍是 `WorkBuddy`。此前按 realm 切成 `WorkBuddy AI` 的依据是第三方
  逆向笔记而非安装包本体，**送错平台段正是 11140 的诱因之一**；
* **版本段按 realm 分档**：CN `5.8.3` / intl `5.8.4`，内嵌 CLI 均 `2.161.0`
  （此前 5.5.4 / 2.137.1，落后一个发布线）；
* **补 `X-Private-Data: true`**，主 chat 路径补齐 `X-Product=SaaS` /
  `X-IDE-Name` / `X-IDE-Type` / `X-IDE-Version` 四项（此前主 chat 只发 UA，缺整套身份头）；
* expert 路径的 `X-IDE-Version` 由硬编码 `5.5.6` 改为按 realm 生成；
* 新增 `upstream.client_version_global` / `cli_version_global`（空 = 内置默认），
  优先级：realm 专用显式 > 通用显式 > realm 内置默认。
* **global 目录探测收敛为单路**（kk-cao `9a4a4a87` 第二部分）：此前并发桌面端 / IDE / CLI
  三路取并集，能多拿 auto-chat / deep-model / o4-mini / enhance-1.0 四个 chat 模型，
  代价是**同一账号在几毫秒内出现三种客户端身份** —— 风控视角就是「一个账号同时换三个客户端」。
  那四个模型用处不大，换身份一致性更划算。CN 目录探测仍用 IDE 身份（实测桌面 UA 会多出
  约 8 条 CN 基址根本不存在的死条目）。

### 三、DSH 身份句品牌词改写（misakano7545 `4f60a4c6`，关键）

上游按**逐字匹配**把 `DeepSeek Harness` 当成「非官方渠道调用」**整单拦截**：
400 `11‑-128 Illegal API invocation from an unapproved channel`。我们跑的就是 DSH，
客户端的 system 提示词里必带这句 —— 不处理的话请求会被上游直接拒。

* `sanitizeFeatures` 补 `"DeepSeek Harness"`（只带这一句也必须进净化）；
* `sanitizeRewrites` 补一条 `{"DeepSeek Harness" → "DeepSeekRuntime"}` ——
  按短语**全局**替换（同一品牌词在长提示词正文里会多次出现），不是只认开头；
* 替代词可见、可 diff；插零宽空格那条路对数字错误码无效（上游会归一化），故不采用。

### 四、模型繁忙语义（misakano7545 `f728859a` / `c083a22f` / `ecbd2f78`）

我们此前**完全不认识 14003**（grep 命中 0），一律当普通业务错误处理 → 换号/冷却，
「明明有号却整段断流」。

* 新增 `ErrModelBusy`：`14003` 或 `model busy` → 模型级**间歇**信号（生产日志里同一分钟
  既有 14003 也有成功），**不罚号**；
* 新增 `Pool.CooldownModelBusy`：只挡这个 (号,模型)，**10s 起、反复命中翻倍、封顶 1m**
  （60s 首档会把 10 秒抖动放大成整段可见断流）；
* `applyErrorPolicy` 对 `ErrModelBusy` 零账号惩罚，只写模型短冷却；
* 末端映射区分两类模型级阻塞：**瞬时忙（14003/6004）→ 503 + `Retry-After` +
  `code=model_busy`（可重试）**；确定性不可用（11102/11158）仍走 400 `model_unavailable`
  —— 号还活着，客户端该等而不是换模型。

### 五、写盘与补领（misakano7545 `4356a346` / `f89f6fc0`）

* **`ReplaceAtomic` 加 fsync**：此前只 rename 不落盘，掉电可能留下「文件名已换、内容还在
  页缓存」的半截文件 → 下次启动解析失败、状态整段丢失。auth 与 pool 两条路径同时受益；
* **state.json 留 `.bak` 并回退**：保存前把上一版内容写 `.bak`，主文件解析失败时自动回退
  并打 WARN，不再按空池处理；
* **扫描期补领**：`Claimable && !Claimed` 的任务直接领，不进动作链。这类任务此前被
  `growthPending` 排除、又不在动作白名单里，奖励会一直挂到下次执行同一任务（可能几天后）。

### 六、日界与钟点统一按北京时间（misakano7545 `025cc107`）

上游的「今天」是**北京时间的自然日**，而网关可能跑在 UTC 主机 / NAS / 海外 VPS 上。
此前只有签到旅行与积分闸钉了 +8，其余全按宿主时区算，UTC 主机上会静默漂 8 小时：

* 排程钟点：配 `activity_hours=[10]` 实际在 CST 18:00 跑；
* 硬冷却「次日 04:00」落在 CST 12:00（签到早结束，白等 8 小时）；
* 夜猫子 23:00–08:00 窗口错位。

新增 `internal/cst`（固定 +8，不依赖宿主 tzdata）作为**唯一定义**，替换原有四处各自内联的
`FixedZone`；排程时点、硬冷却截止、夜猫子窗口改用它。**面向操作者的统计**（用量分桶、
请求日志切天）仍用宿主本地时区，已在包注释写明边界。

### 七、账号级摊开（misakano7545 `3dfe46c3`）

新增 `schedule.account_spread_seconds`（默认 0 = 关闭）：账号遍历型任务按账号错开
最小间隔。一批任务同一秒打几十个号，上游看到的是「同一瞬间几十个客户端」；
按账号错开能显著降低相关性风控。`activity` / `travel` / `blackcat` / `streak` 四条
遍历链路统一走 `s.accountDelay()`（未配置时回落既有 800ms）。

### 八、测试时长：死锁修复 + 节流变量归零

* **refresh 单飞的自死锁**（我 v1.35.1 引入）—— 补丁残留多写了一个 `refreshMu.Lock()`，
  `sync.Mutex` 不可重入，第二次永远拿不到 → 所有 refresh 卡死，`scheduler` 包从 2s
  变成 **311s 且失败**（表现为「一个测试跑四五分钟」）。已删掉重复的 Lock。
* 测试初始化补齐：`activityAccountDelay` / `travelAccountDelay` / `checkinAccountDelay`
  一并置 0（此前只置了 keepalive，另三条链路仍真睡 800ms×账号数）。
* 新增 `upstream.SetBillingRetryDelayForTest`：跨包测试缩短计费重试退避，
  「上游全 500」的用例不再固定睡 12s。
* 新增 `patches/test.sh`：迭代只跑改动包（单包 ≈1s），发版前 `all` 跑全量（≈18s）。

### 九、审查报告 27 条的第二批（行为类 7 条）

* **auth 空 map panic** —— auth 文件内容是 JSON `null` 时 `Unmarshal` 把 doc 置成 nil map，
  随后 `doc[key] = dst` 直接 panic。补回空 map。
* **`CooldownModelBusy` 覆盖更具体条目**（我 v1.35.1 引入）—— 用 14003 短窗口整体覆盖同模型
  条目，把 6004 的 `ResetAt`/`Reason` 一起丢掉。改为只延长 `Until`，`ResetAt` 保留、
  更具体的原因（6004/11102/11158）不被降级。
* **等级闸门分母算了不可选号** —— `disabled`/`paused`/`needAuth` 永远选不到，却能让本该
  整池隐藏的模型继续出现在 `/v1/models`。分母改为只算可能被选中的号。
* **企业端点窄表清空 global 倍率** —— `infos == nil` 时仍 `storeModelRates`，
  积分保底的目录兜底失效到下次 v3 成功。改为仅在非空时回写。
* **`taskByCodeMP` 大小写敏感** —— 与 `taskByCode` 的 `EqualFold` 分叉。
* **mp 任务 accept 后不回读 target** —— target 在 accept 之前取，accept 后被上游改写时
  会按旧值提前领奖撞 400 `task not completed`。三处回读点统一在回读后刷新 target。
* **`already_claimed` 冒充到账** —— 幂等重复领取仍回「已领取奖励（+Nc +Ne）」，
  前端据此提示有新增积分。四处领奖点改为「该奖励此前已领取（本次无新增）」。
* **队列把「无此任务」记成「做不了」** —— 新增 `errTaskAbsent` 哨兵与
  `verdictNotApplicable`：该账号本来就没有这个任务时不喂跳过名单（此前 3 次后 7 天不再尝试）。
* **签到日键按北京时间** —— 用宿主本地日期时，非 CST 宿主上 CST 08:00 一过，
  当天已签的号会回退成「未签」。
* **夜猫子窗口时钟与排程同源** —— 调度器改用 `cst.Now`，此前宿主非 CST 时每天到点被跳过。
* **`doJSON` 空 body 被当失败** —— 任务列表/领奖三处 `json.Unmarshal(nil)` 报错，
  成功却记成失败、自动领奖中断。空响应按「成功、无字段」处理。
* **refresh 单飞顺序** —— 先写结果、关信号，再删表；此前先删再关，窗口内到达的调用会
  用已被 rotate 的 refreshToken 再发一次（撞 12153）。
* **归档天数键名对齐** —— 前端 `request_archive_days` → `logging.request_retention_days`
  （此前读不到现值、保存成未知键，永不生效）。
* **连登管家的死字段** —— `schedule.streak_enabled/streak_hours` 在 Go 侧不存在
  （它在签到末尾自动跑），表单改为只读说明。
* **纯日期 `end_time` 解析为 NaN** —— 先补时间再补时区；到期分布不再漏掉这类包。
* **到期批次日期按 CST** —— 此前 `slice(0,10)` 取 RFC3339 自身时区日期，UTC 宿主上早一天。
* **余额刷新轮询** —— 固定 3×1.5s 只覆盖前 4.5 秒，长任务停在半程且无提示。
  改为按后端新增的 `balance_refreshing` 状态轮询（最多 ~30s），超时如实告知仍在后台跑。
* **企业号「积分构成」恒空** —— `CreditPackages` 补企业分支，用
  `get-enterprise-user-usage` 合成一条「企业版周期额度」。
* **`login.sh` 签到写死 CN 域** —— `--realm=global` 的号这一步必然 404。改为按 realm 选 base。
* **`scripts/task_*.py` 的 uid 硬切** —— 文件名非 `workbuddy-<uid>.json` 时得到空串并
  `SystemExit` 中断整批。改为按前缀正则提取。

### 十、应用层审查报告（19 条）—— 修 18 条

**P1**

* **面板刷新永远等满 30s 且必定误报**（我上批引入）—— `loadOverview` 是 async 但**没有
  `return`**，`const ov = await loadOverview(true)` 恒为 undefined → 循环固定跑满 20×1.5s，
  且不管后台是否早完成都弹「仍在后台」。补 `return overviewData`。
* **「今日已签到」两套日界** —— 写侧 `cst.DayKey`、读侧 `now.Format`。非 CST 宿主每天有
  一段窗口两边不一致（刚签到的号显示「未签到」）。读侧统一到 `cst.DayKey`。
* **global 的 `X-IDE-Version` 被 CN 版本覆盖**（我上批引入）—— `injectAttribution` 用不带
  realm 的 `clientVersion()` 覆盖了 `ChatHeaders` 刚按 realm 写好的值；`billingUA` 同样。
  两者都改为 `clientVersionFor(a)`。
* **等级闸门分域版把不可选号算进分母** —— `ModelDeniedForAllAccountsInRealm` 没跳过
  `disabled/paused/needAuth`，一个等级未知的禁用号就能让该域无号可服务的模型继续出现。
* **进度回滚到 0 解析不生效** —— `progress.current` 只在 `>0` 时覆盖，上游反作弊把进度
  回滚到 0 时仍保留旧值 → 任务卡在不可领。改用指针区分「键不存在」与「值为 0」。

**P2**

* **整池不可选时 `ModelDeniedForAllAccounts` 返回 true**（我上批引入）—— 加了 `continue`
  却没加 `matched > 0` 守卫，全池暂停时 `modelList` 会把缓存模型整段过滤。
* **6004 无重置时间时清掉其它模型的冷却** —— else 分支调 `clearRoutingModelCooldownsLocked`，
  把该账号上其它模型未到期的 6004 条目一并删除。去掉该清理（账号级冷却已挡住选号）。
* **补签/漏签日期按宿主时区** —— 两处 `AddDate(0,0,-1)` 改用 `cst.Now()`。
* **错误摘要按字节截断** —— `s[:140]` 把中文切成半个字符（非法 UTF-8）。改按 rune。
* **任务码去重大小写口径不一致** —— `seen[t.TaskCode]` 改小写键，与 `EqualFold` 同口径。
* **global 请求体二次解码** —— `ensureConsoleSystem` 用默认 Unmarshal 再解一次，
  超过 2^53 的整数变浮点近似。改 `UseNumber` + `SetEscapeHTML(false)`。

**P3**

* **缓存命中率对「只回 hit」恒 100%** —— miss 与 prompt 都推不出来时应 `ok=false`，
  不参与统计（此前分母只有 hit）。
* **启动预热把「探测在飞」当「上游无模型」** —— 补 `GlobalProbeInFlight()` 分支。
* **备注保存失败的 toast 无样式** —— `'bad'` 改成 `'err'`（CSS 只定义了 ok/err）。
* **登录轮询未清旧 timer** —— 起新 interval 前 `stopPoll()`。
* **企业「不限量」显示巨大负数已用** —— 哨兵相减（`total=-1`、`remain=1<<40`）得 -1e12，
  不限量时不报 Used。

**未修（3 条，均为耗时/统计类）**：`loginPoll` 完成路径串 4 次上游调用、
`packages` 断连后仍把剩余账号查完、重试请求的 tok/s 分母与 TTFB 不同源。

### 十一、CODE-REVIEW（16 条）—— 修 15 条

* **非流式两处 502 分支不处置账号**（报告 #1/#2）—— 上游断流 / 解析失败只写响应就
  `return`：连败降权不累计、粘性不解绑，而流式同形态走 `NoteFailures`。两条路径
  对同一上游故障给出两种账号状态。已补齐 `NoteFailures` + `fail`（解粘性）+ WARN。
* **error 帧收尾不解粘性**（报告 #3）—— 策略零动作时账号既不罚也不记，粘性仍钉在
  刚失败的号上。补 `fail(acct.UID)`（惩罚与否仍由 `applyErrorPolicy` 判）。
* **HTTP 200 + code=12153 判不出会话失效**（报告 #4）—— `businessCodeStatus` 缺
  12153 映射，状态停在 200 被 sessionDead 的 401/403 门槛跳过，最终落 `ErrClient`
  走熔断三振，`NoteSessionDead` 永不触发。补映射到 401。
* **`isChannelRefused` 第二处判定不可达**（报告 #5）—— 同一 body 55 行前已判过。
  删除死代码。
* **`doJSON` 重建 body 丢结构**（报告 #8）—— 业务码非 0 时用 `{"code":…,"msg":…}`
  重建再分类，`error/data` 子对象、`extError`、`displayMsg`、`requestId` 全丢。
  改为直接把原始 body 交给 `Classify`。
* **`max_in_flight_global: 0` 被强制改成 2**（报告 #9）—— `0` 本是有效值（不分档、
  回落 `max_in_flight`），配置里根本表达不出「不分档」。改为仅负数回落默认。
* **审计条目冒充「限流中」**（报告 #10）—— `AuditOnly` 条目只记账、不参与选号，
  却照样列进台账显示「到某时刻解锁」。保留行但新增 `audit_only` 标记，
  前端显示「仅记录（不参与选号）」。
* **日志节流初值与「暂停」撞车**（报告 #12）—— 启动即暂停（interval=0）时
  `cur != logged` 恒假，「暂停中显示 0s」永远打不出来。初值改 -1。
* **连登管家被取消时静默跳过**（报告 #13）—— 加一条日志说明本轮为什么没跑。
* **`packages` 丢弃空 uid 行无提示**（报告 #14）—— 统计并打 WARN。
* **账号行缺 uid 整表崩**（报告 #15）—— `s.uid.length` 抛 TypeError 中断 map，
  整张账号表只剩骨架。加兜底。
* **`credit=0` 显示成「未观测」**（报告 #16）—— `omitempty` 让键消失，
  前端 `Number(undefined)` → NaN → 「—」。去掉 omitempty，存在性由 `credit_known` 表达。
* **上游读错误兜底帧走带 hint 的路径**（报告 #7）—— `writeRaw` 会用 `hintFn` 拼
  上游语义提示，而这是网关本地补写的故障帧。改 `writeSSE`（与空流分支同口径）。
* **`candsAll` 注释与实现不符**（报告 #11）—— 它是成本层过滤后的别名数组，
  不是「全候选」。更正注释并写明「不要对 cands append」。

**未修（1 条）**：SSE 首帧无 `id` 时先写哨兵、后续真 id 不回填（报告 #6）——
需要先定策略（缓冲首帧 vs 干脆不发 id），不适合顺手改。

### 十二、出站标识去自证 + 官方 ID 形态（misakano7545 issue #51 集群）

**这两个是「自报非官方客户端」的直接证据，优先级高于任何功能。**

* **清掉 `wb2api-*` 自证前缀**（`d030e0fd`）—— 我们在**23 处**往上游发的会话/链路 ID 里
  带了自己的品牌前缀（`wb2api-mp-…`、`wb2api-chat5-…`、`wb2api-adopt-…`、`wb2api-night-…`、
  `wb2api-conv-…`、school 的 `wb2api-` + token …），还有两处上报文案直接叫「wb2api 自动化」。
  全部换成官方形态的 ID / 中性文案。**这是最廉价也最致命的指纹**：上游只要看 ID 前缀就知道
  不是官方客户端发的。
* **ID 形态对齐真机**（`edd0dbae`）—— 消息级 ID 改为「前 12 hex = 毫秒时间戳 + 20 hex 随机」
  （官方样本 `01a160b2b722740da9b34be7d909a6ed` 前 48 bit 解出 1792623687458 ms，且同会话
  单调）；会话级改为 **UUID v4 带横线**。此前是纯随机 32 hex，同账号请求按时间排序是乱的 ——
  「批量特征」本身可被聚类。新增 `session.NewConversationID()`。
* **补 OpenAI Node SDK 头族**（`8f7366f2`）—— 官方桌面端是 Electron + `openai` SDK，
  `X-Stainless-Lang/Package-Version/OS/Arch/Runtime/Runtime-Version/Retry-Count` 这批头是
  SDK 自己加的，**缺失本身就是破绽**。按实测值补齐（js / 6.25.0 / Windows / x64 / node /
  v22.21.1 / 0），并补 `X-Agent-Type: main` + `X-Agent-Intent: craft`。

### 十三、思考吃光预算的空回复救援（misakano7545 `b0320cf1`）+ 版本构建时间

* **空截断救援**（`internal/server/starved.go`）—— 上游把 reasoning 与正文字节算在
  **同一个** `max_tokens` 预算里，思考没有独立上限：给一个偏小的额度时思考会独吞整份，
  结束于 `finish_reason=length`、正文零字节、无 `tool_calls`，客户端看到「空回复」。
  实测 `max_tokens=60/100/150/200/300` 全部被吃满，`400` 起才时好时坏；`thinking:{type:disabled}`
  + 同预算则正文正常。救援动作是**同预算、关思考重发一次**：不放大客户端额度（超发是语义
  违约，本身也是个可判别形态），只把预算从思考手里拿回来。
  - 只在「客户端**显式给了**输出限额」且 `finish_reason=length` + 正文空 + 无 tool_calls 时触发；
  - 额度 < 16 不救（官方客户端用 `max_tokens=1` 做探活）；
  - 非 DeepSeek 模型、已关思考、body 不可解析 → 一律不猜；
  - **每请求一次**（`starvedTried`），失败按原路降级，行为与接线前完全一致。
  - 上游 `ThinkingSwitchSupported(model)` 区分能力，兼容 `cn:` / `global:` 前缀。
  - 注：流式侧的救援需要「续写通道」架构（本仓未合入 `continue.go`），本次只接非流式。

* **版本号追加构建时间** —— 展示串与产物名改成 `1.35.1-202610221701`，
  **`VERSION` 文件仍是纯 `x.y.z`**（语义版本不该被构建时间污染，格式不变）。
  打包脚本 注入 `-X main.buildStamp=YYYYMMDDHHMM`，产出
  `WorkBuddy2API-v1.35.1-<stamp>.apk`（同时保留稳定名供增量签名）。

* **推送标题带类型前缀 + 推送日志** —— 发布脚本 接受标题参数，约定
  `(fix)` / `(feat)` / `(doc)` / `(chore)` / `(perf)` / `(refactor)` / `(test)` / `(security)`；
  提交正文自动写入版本、构建时间与变更文件；推送前打印变更文件清单与行数统计。

### 十四、面板资源版本化（qcgzxw `1ab95fad`）

* **问题**：`index.html` 里 `<script src="app.js">` 的 URL 固定不变。面板常挂在
  Cloudflare 这类 CDN 后，`.js` 被边缘缓存数小时；升级二进制**不会**让 CDN 回源。
* **会导致**：用户拿到「新页面 + 旧 app.js」—— 新按钮没有事件绑定，表现为「点了没反应」；
  更糟的是新后端字段前端不认识，页面看着正常但功能静默失效。ETag + `no-cache` 只能保证
  **浏览器**回源校验，管不住被配置成「Cache Everything」的 CDN。
* **做了什么**：`index()` 改为输出带版本串的页面（`app.js?v=1.35.1-202610221657`），
  版本取 `cfg.Version`（每次构建都变）。ETag 改为按**实际输出字节**计算（沿用旧 ETag 会
  让 304 与响应体错配）。`dev` 版本（`go run`）不加版本串，避免本地开发把旧资源钉死。
  新增 2 条测试（含端到端 `GET /panel/`），并把 CSP 外部脚本用例放宽为「引用外部 app.js」
  （带不带查询串都算合规）。

### 十五、Harness 身份句可配置覆盖（qcgzxw `a7f10ad1`）

* **问题**：身份改写写死在代码里（`sanitize.go` 的 `DeepSeekRuntime` 表项），上游换审核
  口径时只能改代码重编译。
* **会导致什么**：客户端在 passthrough 模式带自己的 harness 身份句（`You are
  DeepSeekRuntime, …`），上游据此前缀判「非官方客户端」拒绝通道；而我们没有开关，
  只能整条链路换 `custom` 模式（那会丢掉客户端项目规范）。
* **做了什么**：新增 `prompt.identity_override_enabled` / `prompt.identity_override_text`
  （默认 `You are CodeBuddy Code.`）。只替换开头**连续** system/developer 里以
  `You are ` 开头的**第一句**，其余逐字保留；`v4.1` 这类词内句点不会被当句尾；
  多模态 `content` 数组只改首个文本块；无命中时**不重新序列化**（避免整段 body 重排、
  丢大整数精度）；降级期不生效（整体换 Degraded）；`custom` 模式控件自动禁用。
  面板加了开关与文本框，未选 passthrough/append 时禁用但保留取值。

### 十六、积分历史台账（qcgzxw `826aaded`）

* **问题**：面板只有「当前余额」和「消耗用量」，**没有任何逐账号的余额时间线**。
* **会导致什么**：签到 / 活跃上报 / 旅行 / 保活哪个真的到账了看不出来；积分异常
  （某任务白跑、上游少发）只能靠肉眼比昨天数字。上游又只在少数渠道落金额日志。
* **做了什么**：新增 `internal/credithist`（余额快照 + 变动流水，原子写盘、上限丢最旧、
  `|delta| > 1e6` 判脏数据只更新基线）。挂载点是 **余额查询路径**：`upstream` 加
  `CreditObserver`（atomic 指针 + panic 兜底），企业版与个人版两条 return 都通知，
  **失败不通知**（抖动返回的 0 会造出假变动）。面板 `/panel/api/credit_history`
  （按 uid / limit 过滤）+ 用量页新增「积分变动流水」表。新账号首次只建基线不成流水，
  重启后基线不丢。

### 十七、修复：`request_retention_days` 存成字符串导致网关起不来

* **哪里有问题**：我上批把表单字段 `request_archive_days` 改名成
  `request_retention_days` 对齐 Go 配置 —— 但那个 `<input>` 只写了
  `inputmode="numeric"`，**没有 `type="number"`**。`collectConfig()` 是按控件类型
  决定发数字还是发字符串的，于是面板保存时把 `"7"` 写进了 config.json。
* **会导致什么**：改名前该键是「未知键」（Go 侧忽略），改名后成了真实字段，而
  `logging.request_retention_days` 是 `int` —— 下次启动直接
  `parse config: json: cannot unmarshal string into Go struct field
  Config.logging.request_retention_days of type int`，**整个网关起不来**。
  用户在面板里点一次保存就把自己锁在门外。
* **做了什么**：
  1. 输入框改成 `type="number" min="1"`（根因）；
  2. `app.js` 加 `NUMERIC_CFG` 白名单做第二道保险：控件类型写错也仍然发数字，
     非数字当场报错，绝不把字符串塞进 config.json；
  3. `config.ApplyJSON` 加**容错解码**：解析失败时把「已知数值字段」上像数字的
     字符串改回 JSON 数字再试一次，并打 WARN 说明改了什么 —— 这样**已经在盘上的
     坏文件也能启动**（面板再保存一次即写回数字）。只动白名单里的字段，`api_key`
     这类合法字符串字段不会被误改。
* **测试**：3 条（字符串数字可解析、非数字仍报错、不误改其它字符串）。

### 十八、审查报告（19 条）—— 修 17 条

**我引入的（5 条）**

* **数值容错表挂错段位** —— `idle_weight_per_hour` / `idle_weight_max` 在 **pool** 段，
  我写成了 `upstream` 段 → 表里那两条永远命中不到真实字段，`"0.7"` 依旧解析失败、
  网关起不来。改成 `pool`。
* **`OverrideHarnessIdentity` 静默丢精度** —— 函数自述「不重新序列化，避免丢大整数」，
  实现却是普通 `Unmarshal` + `Marshal`。`seed`、微秒时间戳等 >2^53 的整数被改成近似值，
  且开关打开时**每个请求**都跑。改 `UseNumber` + 不转义 HTML。
* **`starvedRetryBody` 同样丢精度** —— 救援重发等于给上游换了个请求。同上改法，并补
  `outputBudget` 的 `json.Number` 分支（漏了它，「客户端给了限额」会被判成没给，
  救援直接不触发）。
* **`CooldownModelBusy` 不继承 `AuditOnly`** —— 原本「只记账、不参与选号」的 6004 条目，
  被一次 14003 覆盖后变成真正拦路由的模型冷却。
* **`ClaimSweepOnce` 去重口径不一致** —— 查询用原大小写、写入用小写，同一任务码的两种
  写法各自通过 → 同一奖励被重复发起领奖。

**其它（12 条）**

* `modelHidden` 用「含冒号」判前缀（`resolveModel` 对裸名恒返回 cn）→ `qwen:7b` 这种
  裸名被当成 cn 专属，global 侧照样可选；且前缀大小写敏感。改显式解析 + 忽略大小写。
* 503 提示里的 `realm_healthy` 没排除账号级冷却 / needAuth → 提示说「有健康号」却依然
  503。`Status` 新增 `need_auth` 字段。
* `upstreamBaseForRealm` 写死官方域名 → 配了 `cn.chat_base` / `global.chat_base` 的部署，
  报错文案里给的是错地址。改成读配置。
* `/v1/models` 在 global 探测在飞时整段消失（面板侧早有特判）→ 用上一次成功目录兜住。
* `persist` 回退 `.bak` 时解进同一个结构 → 恢复出「两份文件的混合体」。改为各解独立结构。
* `login` 的 `state` 未转义 → 含 `&`/`#` 时请求目标被截断。
* `app.js` 数字分支缺 `Number.isFinite` → `NaN` 经 `JSON.stringify` 变 `null`，
  Go 侧 int 取零值，配置被静默改成 0 还提示「已保存」。
* 「企业版不限量」两套判据（行内只认 `credits_total === -1`）→ 同一账号表里显示 1e12、
  汇总里被排除。统一判据。
* 构建脚本缺临时目录创建（重定向先失败，`go build` 根本不执行，只打印 FAIL）
  与缺 `-X main.buildStamp`（同版本重建不换 app.js URL）。

**未修（2 条）**：端口写死 7863 横跨 APK 壳（`GatewayService`/`MainActivity`）与
`run.sh`/`watchdog.sh` 探针，需要一起改并重新验证 APK 内嵌面板；报告里其余
「残留」项属同一处。

### 十九、BUG-REVIEW-20261022（11 条）—— 修 9 条 + 1 条误报

**P0**

* **refresh 单飞无异常出口** —— `refreshTokenOnce` 之后才收尾，全程没有 `defer`/`recover`。
  任一 panic（含 `a` 为 nil 的防御缺口）都会让 `done` 永不关闭、表项永不清除 → 该 UID
  之后的每次刷新都停在 `<-f.done` 上**永久阻塞**，等待端也没有超时可脱身，handler 的
  在途租约一并钉死。改：`a == nil` 早返 + `defer` 里 `recover` 转成错误、关信号、删表。

**P1**

* **非流式断流不换号** —— 写完 502 就 `return`，位置仍在轮转循环内，`MaxRotate` 整体作废。
  改为 `NoteFailures` + `fail` + backoff 后 `continue`（流式受限于已写出的帧只能 502）。
* **非流式写失败跳过成功入账** —— 客户端断连时 `return`，跳过 `NoteSuccess`/`BlockModelClear`/
  粘性 `Bind`/`toks`；流式对同一事实明确记成功。改为只改请求结局，账号口径照常入账。
* **券码/开学季界面未接线** —— 未修（见下）。

**P2**

* 内容拦截降级重试不调 `fail()` → 粘性仍钉在被拦的号上，降级重试又命中同一个号。
* `autotask` 不可达的重复 `if already` 分支（前面已 return）→ 删除。
* `awaitExit` 用墙钟计截止窗口 → 时间回拨窗口无限拉长、前跳提前结束（旧进程还占 7863）。
  改 `SystemClock.elapsedRealtime()`。
* `onDestroy` 不复位展示态 → 服务被销毁后静态 `status` 仍是 `RUNNING`，界面一直显示
  「启动中」直到 5 分钟后的 alarm。补 `setState(ST_STOPPED, ...)`。
* `proc != me` 兼表「被接管」与「被 `killProc` 置空」→ 用户点停止时日志写成「已被新实例
  接管」。两处改为 `proc != null && proc != me`。

**P3**

* `usStat` / `fmtTokTip` 全文无调用点 → 删除（同时把 4 处测试切片锚点改到 `usKpi` /
  `usageRateWarmAt`）。

**误报（1 条）**：`nextFire` 用 `!t.After(now)` 判过期，报告称「整点相等会丢当天任务」。
`TestNextFire` 显式断言 `exact match should roll to next day` —— 那是**既有设计**：
改成重跑当刻会让「刚跑完立刻重算下一次」在同一时点二次触发，白打一轮上游。回退不改。

### 二十、BUG-REVIEW（13 条）—— 修 11 条 + 1 条误报 + 1 条未修

* **`sanitize` 改写表左右值相同？—— 误报（第四次）**。逐码点核验：左值是
  `"DeepSeekRuntime"`（含 0x20 空格），右值是 `"DeepSeekRuntime"`，**不是**恒等操作。
  终端里两者长得一样，肉眼看必被骗 —— 这类判定只能靠码点/字节比对。
  顺带加了 `TestSanitizeRewritesAreNotNoop`：逐条断言 `rw[0] != rw[1]`，把这类
  误报/真事故一起钉死。
* **等权重洗牌被 uid 兜底抵消** —— 比较器是全序（cost→权重→uid），`SliceStable` 的
  结果与输入顺序无关，排序前那次洗牌对 top5 毫无影响，「等权重按 uid 字典序饿死」
  依然存在。改为**排序后**对每个 (cost1k, w) 并列段洗牌，截断才是随机取样。
* **6004 无重置时间误用账号级冷却** —— 该分支落到 `CooldownSoftRate`，把整个账号冷却，
  客户端换到该账号**其它没被限流的模型**依然 429，与「带重置文案 / 带 Retry-After」
  两条只锁模型的分支直接矛盾。改为 `CooldownSoftForModel`（无 resetAt 时 Until 由
  有界退避算出）；`CooldownSoftForModel` 只要给了模型名就走模型级。
* **`max_tokens` 只看键存在** —— `{"max_tokens": null, "max_completion_tokens": 1000}`
  时别名被删、额度丢失。改判「值有效」（新增 `hasPositiveInt`）。
* **`tool_choice` 被静默放宽** —— 缺 name 的 function 约束降级成 `auto`、未知 type
  整个删掉，等于把「只许调这个」放开成「随便调」。改为**保留原样**交给上游判错。
* **全 reasoning 的消息被整条删** —— 破坏 user/assistant 交替，上游可能 400 且日志无痕。
  改为保留该轮、`content` 置空串。
* **realm 前缀大小写口径不一致** —— `resolveModel` 敏感、`modelHidden` 不敏感 →
  `CN:glm-5.2` 既绕过黑名单又被整串发给上游（11102）。两处统一走
  `splitRealmPrefixFold`；`bareModelName` 同步。
* **看门狗在 `curl` 缺失时杀健康网关** —— 探测恒 `000` → 60s 后 `stop`+`start` 无限循环。
  改为启动时探测 `curl` 可用性，缺失则降级为「仅按进程存活判断」。
* **端口写死 7863** —— `run.sh` 改为从 `config.json` 的 `listen` 推导（复用既有
  `cfg_val`）；`watchdog.sh` 同样推导，探针不再打错端口。
* **`credithist` 固定临时文件名** —— 双进程并发写互相覆盖。改为唯一 tmp 名。
* **`NUMERIC_CFG` 两条死配置** —— `request_archive_max_mb` / `account_spread_seconds`
  既不在 `CFG_MAP` 也没有控件（而页面提示还写着前者）。补齐 `CFG_MAP` 与两个输入框。
* **未修**：APK 壳里的 `GatewayService`（健康探针）与 `MainActivity`（面板 URL）仍写死
  7863 —— 改端口后 App 内面板打不开、看门狗误判。需要 Java 侧读配置，单独一版做。

### 二十一、APK 壳端口跟随配置（补完 7863 那条）

* **哪里有问题**：`GatewayService` 的健康探针（`portUp` / `httpUp`）与 `MainActivity`
  的面板 URL 全部写死 `127.0.0.1:7863`，而面板配置页允许改 `listen`。
* **会导致什么**：改端口后 —— App 内面板**永远打不开**（`panelLoaded` 恒 false，重试
  耗尽停在空白页）；`watchLoop` 每 10s 判 `!httpUp()`，超过 45s 宽限就 `selfHeal`
  → **反复杀进程重启健康网关**，界面上一直显示「自愈中」。用户看到的是「改了端口就废了」。
* **做了什么**：
  - 新增 `apk-src/java/com/dsh/wb2api/GwConfig.java`：从 `<filesDir>/gateway/config.json`
    的 `listen` 解析端口（支持 `:7863` / `127.0.0.1:8080` / `[::1]:9000`），解析失败或
    超出 1..65535 回落默认。**刻意不引 JSON 库**，用最小扫描只取**顶层** `listen`
    键（跳过字符串内部与嵌套同名键）。
  - `GatewayService`：加 `static volatile Context appCtx`（探针是 static 的），
    `portUp`/`httpUp` 改用 `GwConfig.port(...)`；「端口已被占用」「外部实例服务」
    两条提示文案也改成动态端口。
  - `MainActivity`：`PANEL_URL` 常量 → `panelUrl(Context)` 方法，4 处用法同步
    （**注意**：两处在 `WebViewClient` 匿名内部类里，必须写 `MainActivity.this`，
    写 `this` 会编译失败）。
  - 新增 `patches/gwconfig_selftest.java`：13 条断言离线自检（端口形态、超范围、
    嵌套同名键不误取、数组内同名不取、值里含转义引号），已实跑 `ALL PASS`。

### 二十二、BUG-REVIEW（18 条）—— 修 15 条 + 1 条误报 + 2 条未修

* **`sanitize` 左右值相同？—— 误报（第五次）**。用程序把两个字符串取出来比字节：
  左 16 字符（`DeepSeekRuntime`，第 8 位是空格 0x20）、右 15 字符（`DeepSeekRuntime`），
  首个差异 @8。**不是**空操作。`TestSanitizeRewritesAreNotNoop` 已永久钉住这类判定。
* **global 探测失败清空缓存** —— CN 侧失败保留旧缓存，global 侧却 `names=nil; infos=nil`，
  一次抖动就让 global 模型从 `/v1/models` 整体消失到负缓存结束。改为保留上次成功结果。
* **空 `Accounts` 被当成余额归零** —— 上游偶尔回 200 + Accounts 缺失，`notifyCredits`
  照样按 remain=0 记一次真实观测 → 积分台账多一条「余额归零」假流水。改为「无条目 =
  无观测，不通知」。
* **`Cooldown()` 覆盖 `coolKind`** —— 保留更长旧 `until` 时仍无条件改写 kind，一次较短的
  硬冷却能把更长的软冷却标成 hard，`reviveCoolingLocked` 随后一次余额刷新就提前解冻。
  改为「已有更长冷却 → 什么都不改」。
* **`schedule.account_spread_seconds` 无热生效也无重启提示** —— 加进 `restartRequiredFields`。
* **签到 / 保活没走 `accountDelay()`** —— `account_spread_seconds` 对这两类任务不生效
  （旅行/活跃/夜猫子/连登却生效）。统一走 `s.accountDelay(...)`。
* **`credit_history` 的 `limit` 无上限** —— 直接做 `make` 容量，一个 query 参数就能打爆进程。
  封顶 2000。
* **登录/导入签到**成功**分支不记 `NoteCheckinDone`** —— 只有「今天已签到」错误分支记，
  真签成功的号在面板上仍显示「未签到」。两处都补。
* **扫描期补领 / 补领清扫不刷积分** —— 奖励到账但面板积分要等下一轮余额刷新。补
  `refreshCreditsAsync`。
* **跳过名单用原始 code 记账** —— 单任务入口用 `effectiveTaskCode`，按域换码的任务
  （`WorkBuddy_Valorant`）会写出两条不同的跳过记录。统一用生效码。
* **`expDaysLeft` 按浏览器本地时区解析 CST 日期串** —— 非 CST 时区下「N 天后到期」差一天。
  改按 `+08:00` 解析。
* **`a.uid.slice(0, 8)` 无空值兜底**（3 处）—— packages 行缺 uid 时整个「积分构成」渲染抛错。
* **`user_agent` 占位符与实际默认值不符** —— 写着 `CLI/2.63.2 CodeBuddy/2.63.2`，
  实际默认是 `WorkBuddy/5.8.3 WorkBuddy/5.8.3 CLI/2.161.0`。
* **APK 壳还有三处 7863** —— 通知正文、「复制密钥」的 Base URL、状态条（把 `mode`
  当端口拼在 `:端口` 位置）、探测提示。全部改用 `GwConfig.port()`；状态条改成
  「端口 · 模式」分开显示。
* **Go 工具链源码补丁 第三个 heredoc 缺 `import sys`** —— 锚点未命中时抛 `NameError`，
  预期的错误提示打不出来，用户只看到 traceback。

**这两条也修完了（见下）**：
* **`accept_all` / `claim` 不取账号锁** —— 与 `auto`/队列并发时会读到别处留下的中止标记
  （`clearAborted` 只有持锁入口做），`sleepAB` 直接返回 false → 整批 504「客户端已断开」。
  两个入口都补 `tryLockAccount` + `defer unlock`，`accept_all` 另补 `clearAborted` 与
  `watchAbort`（断连即中止，与单任务入口同构）。
* **批量 accept 未按 20 条分片** —— 队列 accept（`taskcenter`）与 `runAutoAll` 的 mp accept
  都是整批下发，任务多时会被上游整批拒收。两处都改成分片，与单任务入口/CN 侧同口径。

**新增测试**（3 条）：`accept_all` / `claim` 在锁被占用时回 409；45 个任务分 3 批、每批 ≤20
（写这条时发现 6 批是**正确行为** —— `accept_all` 会再跑一轮 mp 接受，是测试的假上游
没区分口径，不是重复提交）。

### 二十三、11102 负缓存 UI（kk-cao `b7bcfb9f`）

`model_unavailable` 是确定性负缓存（6h 起、指数退避），重试无意义。此前显示
「预计 X 后重试」既误导又刷屏（一次目录差异能堆二十多行）。改为「该账号无此模型（不重试）」，
多条折叠成一条汇总，模型名放 title。

### 未合并

| kk-cao 提交 | 内容 | 判断 |
|---|---|---|
| `9214bf72` | `rateLimitMeta` 未声明 `detail` 导致账号池表格空白 | **不需要** —— 我们 v1.29.0 起就是 `let detail;`（`app.js:311`） |
| `c515ae1c` / `cbefb1bb` | 面板可改目录探测 UA / 版本字段成对排列 | 纯 UI，按需 |

### 测试

新增 `TestClassifyModelBusy`（14003 在 400 与 200 信封里都判 `ErrModelBusy`、11101 不受影响）、
`TestCooldownModelBusyWindow`（首档 ~10s、连击翻倍、封顶 1m）、
`TestDeepSeekHarnessBrandRewritten`（品牌词必被改写、只带品牌词也进净化、幂等、正文多次出现全改）。
改写 `TestClassifyChannelRefusedVsAccountRestricted`（**真实报文形态** → `ErrChannelRefused`、
渲染形态也命中、11140 不误判成通道、内容审核变体仍归 `ErrContentBlocked`、
带限流文案的 11140 不算账号限制）、新增 `TestNormalizeBusinessCode`；
`TestDesktopUAForGlobalAccount` 改为断言「平台段恒为 WorkBuddy + 版本段按 realm」；
其余指纹断言改用常量构造，避免下次改版本号再红一片。
**768 通过 / 0 失败**（server 97 / upstream 229 / panel 54 / pool 188 / scheduler 65 /
auth 29 / session 21 / reqlog 10 / usage 16 / redisstore 7 / cmd-server 52）。


## v1.35.0

**本版 = 第二十八份审查报告（CODE-REVIEW-bugs.md，23 条）：22 条为真、1 条误报。
真条目里 #1/#4/#5/#7/#12/#13/#15/#16/#17/#18/#19/#20 都与我最近几版的改动直接相关。**

### 误报

* **#2「导入与登录对 global 号的判定依据不一致」** —— 不成立。v1.29.1 起登录侧写的是
  `auth2.ResolveRealm(realmIfExplicit(realm), tok.Domain)`：**未显式给 --realm 时同样按
  domain 推断**，与导入侧 `auth.ResolveRealm("", acc.Domain)` 完全同口径。
  唯一差异是「cockpit 导入无法表达用户显式指定的 realm」，而导出文件里本就没有 realm
  字段 —— 属能力边界，不是缺陷。

### 配置与装配

* **#1 `dns_servers` 永不生效**（我 v1.32.0 引入）—— `up := upstream.New()` 在 149 行已构造
  Dialer，`SetDNSServers` 到 178 行才调。已把注入移到 `New()` 之前，注释与实现一致。

### upstream

* **#3 顶层数组目录被判失败** —— 信封解析先 `Unmarshal` 成 map，数组直接报错，让
  `resolveGlobalModelsArray` 的数组分支不可达。改为先看首字符是否为 `[`，是则跳过信封。
* **#4 `isChannelRefused` 三个字面量完全相同** —— 三行等价于一行，ASCII 变体永远匹配不到。
  去重成「U+2011 + ASCII」两种真实写法。
* **#5 `X-Root-Request-ID` 未过 `HeaderSafe`** —— 与同函数另外两个会话头不同口径，
  原值含 CR/LF 时在写请求阶段才报错。已补。
* **#6 `doJSON` 把「200 + 空 body」判成 parse failed** —— `/v2/report`、`appearance/set`、
  `claim-gift`、`claim-compensation` 成功回空体时被记成失败。空体按成功返回 `nil, nil`。
* **#7 `dropReasoningContentParts` 写出 `"content": []`**（我 v1.30.0 移植）—— 带 `tool_calls`
  的消息被写成空数组。改为**删除 content 键**。
* **#8 `model.json` 每次请求重写** —— `Output == 0` 时仍 `modelCatalogPut`，而该模型永远过不了
  第 3 级（要求 `MaxOutputTokens > 0`）→ `/v1/models` 每次请求落一次盘。只在 `Output > 0` 时回写。
* **#9 `repairFrame` 合成帧失败回落整帧原文** —— 多帧拆分后任一帧 marshal 失败会把原始 payload
  再发一遍（客户端收到重复内容）。合成帧改传空 fallback = 跳过该帧。
* **#10 `sanitizeFeatures` 有 3 条完全重复** —— `x-anthropic-hdr` ×2、`11‑-128` ×2。已去重。

### server

* **#11 `/v1/models` 负缓存对并发失效** —— 锁内二次检查只看新鲜缓存、不看 `lastFail`，
  上游失败后排队在锁上的 N 个请求会逐个再打一次。锁内补负缓存判断。
* **#12 单任务回读失败仍回 `ok:true`**（我 v1.28.5 改动附近）—— `progress_after=""` 与
  `"3/5"` 不等，前端判成「有进展」弹绿色。后端补 `progress_unknown`，前端优先认它。
* **#13 池实况串被 hint 覆盖** —— `hintOf` 整段替换，前面拼好的
  `[pool: total=… healthy=…]` 丢失。改为「具体原因 + 池实况」拼接。

### panel

* **#14 `panelModelEntry` 输出 `"supported_efforts": null`** —— 与 `/v1/models` 的「省略字段」
  不一致。改为空值不写，未命中静态表时用 mi 侧非空值兜底。
* **#15 `taskByCode` 大小写敏感** —— 与 `autoActionFor` 的 `EqualFold` 分叉：上游改大小写时
  单任务入口判「没有此任务」而队列扫描仍能命中。已统一 `EqualFold`。
* **#16 `autoActionIndex` 大小写敏感** —— 同上，导致排序时该码恒落 `1<<20`（排最后）。已统一。
* **#17 备注弹窗不回填**（我 v1.32.0 引入）—— 三元两边都是 `''`，改备注等于盲写。
  按钮加 `data-remark`，初值从它取。
* **#18 前端 `AUTO_TASKS` 精确匹配** —— 与后端忽略大小写分叉，上游改大小写后按钮永远渲染成
  「接受」。新增 `autoTaskLabel()` 做忽略大小写查表。
* **#19 切「自定义」不重置区间**（我 v1.29.1 附近）—— `!st.from || !st.to` 恒假（初始化时已赋值），
  注释承诺的重置从不生效。改为「从非 custom 切到 custom 时重置」。
* **#20 配置页缺 10 个键** —— 补齐 `blackcat_hours/enabled`、`growth_hours/enabled`、
  `streak_hours/enabled`、`request_archive_enabled/days` 的**表单控件 + CFG_MAP**
  （`TestConfigFormMatchesCFGMap` 会强制两者同步）。`request_archive_max_mb`、
  `server.read_timeout`、`upstream.dns_servers` 因是数值上限/时长串/数组，表单无法安全表达，
  保留手工编辑并在页面提示里写清。

### apk-src（Java）

* **#21 `panelLoading` 永不复位** —— 只在 `onPageFinished`/`onReceivedError` 复位，
  渲染进程崩溃或页面被回收时两个回调都不来 → 之后不再自动加载。加 `panelLoadAt` 时间戳，
  超过 30s 视为「在途但已死」。
* **#22 通知把「已停止」显示成「启动中」** —— 改为三态（运行中 / 已停止 / 启动中）。
* **#23 `appLog` 无同步** —— 四处并发调用，`f.length()` 判断与 `renameTo` 之间无互斥会重复翻代
  并丢日志。方法加 `synchronized`。

### 脚本与容器

* **#24 `entrypoint.sh` 无 python3 时 key 随重启变化** —— 进入该分支的前提正是「配置里没有
  非空 api_key」，而 sed 只做替换、键缺失时什么都不改 → 校验失败 → 每次退回 env 注入。
  改为「键存在则替换，不存在则插入」。
* **#25 `run.sh` 两次调用 `running_pid`** —— 两次之间进程退出会打印空 pid。只取一次。

### 测试

`server 96 / upstream 228 / panel 54 / pool 188 / scheduler 65 / auth 29 /
session 21 / reqlog 10 / usage 16 / redisstore 7 / cmd-server 52`，
**766 通过 / 0 失败**；`app.js` 通过 `node --check`；`run.sh` 与 `entrypoint.sh` 通过 `bash -n`。

## v1.34.0

**本版 = 第二十七份审查报告（审查报告.md，8 条）：6 条为真、2 条误报。
真条目里 #4/#5/#8 是我最近几版引入或改了一半的。**

### 误报（附证据）

* **#1「三条指纹改写规则是空操作」** —— 不成立（这是该说法第三次出现）。用编译后的二进制
  打出每条 `sanitizeRewrites` 的**首个不同字节位置**：
  `pair0 lenL=56→lenR=61 firstDiff=46`（`l CLI for Claude` → `l CLI tool for C`）、
  `pair1 firstDiff=0`（`Main branc` → `Default br`）、
  `pair2 firstDiff=47`（`ex CLI, a termin` → `ex CLI tool, a t`）、
  `pair3 firstDiff=3`（`To give feedb` → `To provide fe`）—— 四条都在真改。
  报告把常量（= 被替换的**原文**）读成了「已经改好的形态」，是渲染/阅读错位。
* **#3「非 data 行不计有效帧导致误报空流」** —— 不该改。心跳/注释不是内容；
  整条流只有 `: ping` 时按空流处理（补 error 帧 + 502）是**刻意行为**，
  `TestStreamEmptyFramesCase/只有注释行` 钉住了它。我按报告改过一次，测试当场变红，
  已撤回并把「为什么不计」写进注释。

### 真条目

* **#2 夜猫子 target=0 被当成已达标** —— `0 >= 0` 成立 → `BlackcatNeed` 返回 0 →
  `runBlackCat` 回「进度已达标，无需补足」，一次对话都不发。按 `runMPMiniChatTask`
  的口径补 `target<=0 → 1`，**并且返回值改用归一化后的 target**（第一版只改判据、
  返回值仍用 `t.Target`，等于没修 —— 自己抓到并改正）。
* **#4 非流式缓存命中率恒 100%**（我 v1.31.0 引入）—— `cacheTokensFromUsage` 在
  `okM==false` 时把 `m` 的零值当 miss=0 上报 → `hit/(hit+0)=100%`，缓存告警永不触发。
  改为：miss 缺失时按 `prompt-hit` 推导（与流式侧同口径）；**推不出来就 `ok=false`**
  （不参与命中率统计，宁可不统计也不报假 100%）。
* **#5 `inReqRange` 忽略预设**（我 v1.29.1 引入）—— 预设模式不回写 `st.from/st.to`，
  只读 from/to 会让「近 7 天 / 全部历史」永远按初始的「今天 00:00 → 现在」筛；
  先选过自定义再切预设，旧区间还会继续生效。改为按预设现算窗口，与 `trangeQuery` 同口径。
* **#6 冷却标签只认 `hard_credit`** —— `cool_remaining_sec` 已是三个截止的最大值，
  再拿 `bl`/`dg` 去比恒为假 → 熔断/降权永远显示「限流冷却」。改为按后端
  `cool_kind` 直接映射（hard_credit/breaker/degraded/soft_rate）。
* **#7 日志高亮正则缺 `i`** —— 后端日志前缀是 `WARN:` / `ERR:`（大写），
  两个正则都没有 `i` 标志 → 所有 WARN/ERR 行按普通行渲染。已加 `i`。
* **#8 `credits_ok` 只写不读**（我 v1.28.2 引入）—— 余额查询失败时后端不下发 `credits`
  只给 `credits_ok:false`，前端判 `r.credits >= 0`（undefined >= 0 为 false）→
  「· 积分 N」整段消失，用户分不清「积分 0」与「查询失败」。改为三态：
  查询失败显示「· 积分查询失败」，有值显示积分，未知不显示。

### 测试

新增 `TestCacheTokensFromUsageMissDerivation`（hit+miss / hit+prompt 推导 /
推不出时 ok=false / miss 反推 hit 四态）。
`server 97 / upstream 228 / panel 54 / pool 188 / scheduler 65 / auth 29 /
session 21 / reqlog 10 / usage 16 / redisstore 7 / cmd-server 52`，
**767 通过 / 0 失败**（42 秒）；`app.js` 通过 `node --check`。

## v1.33.0

**本版 = 合并上游 `#196 补偿先查后领` + `#205 任务补领清扫`（同一族，一起改省得动两次状态机）。**

### #196 补偿「先查后领」

* 新增 `upstream.CompensationStatus(a)`：`POST /billing/meter/compensation-status`，
  解析 `active` / `claimed` / `credit_num` / `end_time`（`end_time` 缺失回落 `validity_period`）。
  `active=false` 是「当前无补偿活动」的正常 200，**不算错误**。
* 连登管家改为「查 → 判 → 领」三态：
  - 查询失败 → **显式 WARN**（旧实现把「没有 / 已领 / 领取失败」压成同一个静默错误，
    带截止日的补偿会**静默过期**）；
  - 有活动且未领 → 领取，日志带上截止时间与可领积分；
  - 已领 / 无活动 → 静默跳过（正常态）。

### #205 任务补领清扫

* 新增 `Panel.ClaimSweepOnce(ctx)`：并发 3 扫全池，同时拉**默认任务列表 + 小程序任务列表**，
  对每个「已达标未领」（`Claimable && !Claimed`）的任务按口径补领
  （mp 码走 `ClaimRewardMP`，其余走 `ClaimReward`），按 code 去重。
* 门控：`global` 与企业上下文（`IsEnterpriseSession`）直接跳过 —— 上游对这两类没有成长体系。
* 新增接口 `POST /panel/api/tasks/claim_sweep`，返回 `{accounts, claimed, failed}`；
  任务族互斥复用调度器的锁（`TryBeginTask("claim_sweep")`），重复触发回 409。
* 与 #204 的分工：#204 是「执行动作前先补领一次」，#205 是**独立清扫** ——
  任务进度异步计分，达标那一刻往往没人点按钮，奖励会挂到下次执行同一任务（可能几天后）。

### 本轮仍未合并

| 上游 PR | 内容 | 说明 |
|---|---|---|
| **#158** | 按地区独立配置轮询/顺序耗尽调度 | ~300 行调度器 + 池策略重构 |
| **#213** | 联网搜索端点 `POST /v1/search/messages` | 新客户端 + 新路由 + 记账 |

### 测试

`server 96 / upstream 228 / panel 54 / pool 188 / scheduler 65 / auth 29 /
session 21 / reqlog 10 / usage 16 / redisstore 7 / cmd-server 52`，
**766 通过 / 0 失败**（44 秒）。

## v1.32.0

**本版 = 继续合并上游能力（2 条）：`#144 dns_servers`、`#178 账号备注`。**
每条都先加判据/字段、再接行为、最后全量测试。

### #144 出站 DNS 可指定

* 新增 `upstream.dns_servers` 配置（`["1.1.1.1", "223.5.5.5"]`，空 = 系统默认）。
* 实现：`upstream.SetDNSServers()` 注入 → `newDialer()` 挂自定义 `net.Resolver`
  （`PreferGo: true`）。解析用的拨号器与出站拨号器**分开**：`Resolver.Dial` 若复用
  出站 dialer 会形成递归（解析目标地址本身又要解析）；DNS 服务器按 IP 给，只建 UDP 连接。
* 多个服务器按序尝试，全部失败才报错（错误里保留最后一个）。
* 已进重启清单（Dialer 在启动时构造）。

### #178 账号备注

* `pool.entry` 新增 `remark` 字段：**纯本地标注**，不参与选号/路由/上游请求；
  持久化在 `state.json`（`stateAccount.remark`，omitempty），跨重启保留。
* `Pool.SetRemark(uid, text)` + `Status.Remark` 透出（面板/状态接口可见）。
* 面板 API：`POST /panel/api/accounts/{uid}/remark`（body `{"remark":"…"}`，空串=清除）。
* 面板 UI：账号行显示「备注：…」（强调色），行内新增「备注」按钮 —— 用
  `data-uid` + **委托监听**实现（严格 CSP 禁内联 `onclick`，用属性绑定会被拦）。
  点击弹 `prompt` 输入，保存后刷新账号列表。

### 本轮仍未合并

| 上游 PR | 内容 | 说明 |
|---|---|---|
| **#196** | 补偿先查后领 + 倒计时 | 需要新增补偿状态查询端点封装与面板入口 |
| **#205** | 任务补领清扫 | 周期幂等清扫链路（与 #204 的单次补领不同） |
| **#158** | 按地区独立配置轮询/顺序耗尽调度 | ~300 行调度器 + 池策略重构 |
| **#213** | 联网搜索端点 `POST /v1/search/messages` | 新客户端 + 新路由 + 记账 |

### 测试

`server 96 / upstream 228 / panel 54 / pool 188 / scheduler 65 / auth 29 /
session 21 / reqlog 10 / usage 16 / redisstore 7 / cmd-server 52`，
**766 通过 / 0 失败**（46 秒）；`app.js` 通过 `node --check` 语法校验。

## v1.31.0

**本版 = 继续合并上游能力（P1 全部 + P2/P3 的一部分，共 6 条），每条都带判据与测试。**
上游已于 2026-10-21 停止维护，此后无上游更新。

### P1（正确性，防误罚号）

* **#233 `11‑-128` 通道校验分流** —— 新增 `ErrChannelRefused`：`11‑-128` +
  `request illegal` 是「上游认为请求不是官方客户端发出的」，**账号本身健康**
  （官方客户端用同一账号正常），此前会落 `ErrAccountFault` 并把**健康账号硬禁用**。
  判据必须 **code + 文案双条件**：`11‑-128` 还承载内容审核变体
  （`blocked by security policy`，归 `ErrContentBlocked`），按 code 一刀切会误判。
  同时把 `11140` 的判定从「只看 `request illegal` 文案」收紧成 `IsAccountRestricted`
  （code 11140 + 文案），并在 `applyErrorPolicy` 里对「有文案但 code 不是 11140」直接
  不罚账号。末端映射 400 `channel_refused`。
* **#162 企业切换会话门控** —— 新增 `auth.IsEnterpriseSession()`：账号是企业版，或
  AccessToken 的 JWT payload 带 `token_source=enterprise_switch`（浏览器在企业空间下
  完成 OAuth 时签发）。这类会话的上游行为是「**读得见、记不上账**」：任务列表/额度查询
  正常，但 `/v2/report` 返回 200 却被**静默丢弃**，任务进度永不跳动、连登/签到无效。
  已门控调度器的行为类任务（活跃上报 / 连登 / 旅行 / 夜猫子）与面板「一键完成全部」；
  **保活、余额刷新、签到、任务列表扫描不门控**（它们有显式错误或读端点可用）。

### P2

* **#225 `models.hidden` 模型黑名单** —— 新增 `models.hidden` 配置：裸名=两域都藏，
  `"cn:x"`/`"global:x"`=只藏该域。生效点：`/v1/models` 列表过滤 + chat **点名拒绝**
  （400 `model_unavailable`，不换号不罚号）。改动需重启（Handler 构造时快照）。
* **#220 `cn.chat_base` / `cn.billing_base`** —— 国内版上游 base 可覆盖（此前只有 global 段），
  空则回落内置默认；已加入重启清单。

### P3

* **#223 出站代理走环境变量** —— `newTransport` 加 `Proxy: http.ProxyFromEnvironment`
  （`HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY`）；未设时返回 nil = 直连，行为零变化。
* **#230 Dockerfile 构建源** —— 加 `ENV GOPROXY=https://goproxy.cn,direct`。

### 本轮未合并（下一批）

| 上游 PR | 内容 | 状态 |
|---|---|---|
| **#196** | 补偿**先查后领** + 倒计时 | 未做（我们有裸 `ClaimCompensation`） |
| **#205** | 任务补领清扫（周期幂等补「已达标未领」） | 未做 |
| **#178** | 账号备注 + 到期卡片折叠 | 未做（要加 pool entry 字段 + 持久化 + 面板） |
| **#144** | `dns_servers` 可指定 | 未做 |
| **#158** | 按地区独立配置轮询/顺序耗尽调度 | 未做（~300 行，调度器重构） |
| **#213** | 联网搜索端点 `POST /v1/search/messages` | 未做（新功能） |
| **#232** | 裸模型名跨域回退 | **不做**（与我们 `400 realm_required` 方案冲突，会双重解释） |

### 测试

新增 `TestClassifyChannelRefusedVsAccountRestricted`：`11‑-128` → `ErrChannelRefused`、
`11140` 不误判成通道、`11‑-128` 的内容审核变体仍归 `ErrContentBlocked`、
只有文案缺 code 时不算账号限制。
全量 **766 通过 / 0 失败**（server 96 / upstream 228 / panel 54 / pool 188 /
scheduler 65 / auth 29 / session 21 / reqlog 10 / usage 16 / redisstore 7 / cmd-server 52）。

## v1.30.0

**本版 = 合并上游能力（6 条）+ 协议改为「保留所有权利」+ 上游免责声明全部搬入 NOTICE.md。**
上游已于 2026-10-21 声明停止维护，此后不再有上游更新；本次按优先级挑「不修就会掉号/必失败」
的条目先合，其余在下方「未合并」里列明。

### 一、合并的上游能力

| 上游 PR | 内容 | 落地位置 |
|---|---|---|
| **#202** | 软冷却到期后不再透出过期 `reason` | `pool/state.go`：只有 `Cooling` 或 `Disabled` 时才回填 reason。此前面板会出现「可用」与历史「429 rate limit」并排 |
| **#203** | 模型级 6004 **双时钟** | `panel/app.js` `rateLimitMeta`：`until < resetAt` 时主文字同时明示「网关 X 起重试」与「上游称 Y 恢复」，倒计时跟随 until（与实际掉框一致） |
| **#199** | 缓存命中率**对称推导** | 流式 `CacheTokens` 与非流式新增 `cacheTokensFromUsage`：hit 为 0/缺失但 miss 可信时按 `prompt-miss` 反推（上游「接近全命中时回 hit=0 + miss=3」不再被误判成整段未命中）；新增 `upstream.UsagePromptTokens` |
| **#159** | 剥离 `reasoning_text` 片段 | `upstream/payload.go` 新增 `dropReasoningContentParts`，接在主改写管线里。Codex 经 responses→chat 转换会把思考片段透传进来，上游 content 白名单不含它 → 400 11101 |
| **#185** | `6021 queue.full` 渠道级满载 | 新增 `ErrUpstreamBusy`：`Classify` 在 429 兜底**之前**判 `queue.full`；末端映射 503 `upstream_busy`；`applyErrorPolicy` 零动作（不冷却/不熔断）。此前按限流处置会逐号软冷却，实测 2 秒绞杀整池 |
| **#217** | 同账号 refresh **单飞** | `Client.RefreshToken` 按 UID 分桶单飞，并发调用共享首个结果。上游对 refreshToken 反重放，并发第二发会带已消费的 RT 撞 12153 并整链作废（账号从此恒 401，只能人工重登）—— 这条是**保号手段**，不只是省流量 |

### 二、协议变更

* **`LICENSE` 改为「保留所有权利（All Rights Reserved）」** —— 未经书面许可不得复制、分发、
  修改、商用、二次打包或以「公益服/低价中转/卡密」名义对外服务，也不得移除声明。
  例外：`workbuddy2api-panel/` 属第三方，仍依其原始 MIT 授权（MIT 全文保留在 `NOTICE.md`）。
* **上游免责声明全部搬入 `NOTICE.md`（必读）**：
  - 上游来源与 MIT 授权原文
  - **使用声明（必读）**（反对批量注册/售卖/加壳卡密分发，5 条）
  - **免责声明**（仅供学习研究，风险自担）
  - **停止维护声明（2026-10-21）**（上游禁反代/精力有限/非法转卖 + AI 辅助维护披露）
  - 本项目额外声明（保留所有权利、不含敏感数据、风险自担、不提供担保与支持）
* `README.md` 的许可段落同步改写。

### 三、未合并（明确列出，避免"看起来全合了"）

| 上游 PR | 内容 | 为什么没合 |
|---|---|---|
| **#225** | `models.hidden` 模型黑名单 | 需要新增 livecfg 快照字段 + 列表过滤 + chat 点名拒绝三处联动，属响应契约变更 |
| **#178** | 账号备注 + 到期卡片折叠 | 需要 pool entry 新字段 + 持久化 + 面板交互 |
| **#196** | 补偿状态可观测化（先查后领 + 倒计时） | 1475 行、10 个文件，涉及任务补偿状态机 |
| **#205** | 任务补领清扫 | 719 行，新增周期清扫链路（与 #204 的「先补领再跳过」不同，后者我们 v1.28.9 已自研） |
| **#213** | 联网搜索端点 `POST /v1/search/messages` | 新客户端 + 新路由 + 记账，是**新功能**而非缺陷修复 |

### 四、测试

新增 `TestDropReasoningContentParts`（思考片段剔除 + 只剩思考的消息整条丢弃）、
`TestClassifyQueueFull`（429+queue.full → ErrUpstreamBusy；普通 429 仍 ErrSoftRate）。
`upstream 227 / server 96 / panel 54 / pool 188`，**全部 0 失败**（19 秒）。

## v1.29.1

**本版 = 第二十六份审查报告（BUG-REVIEW.md，22 条）。21 条为真、1 条误报（#1）。
真条目里 #2/#4/#10/#17/#22 是我最近三版引入或改了一半的。**

### 误报（附证据）

* **#1「四条 sanitizeRewrites 左右值相同、改写层空转」** —— 不成立。用编译后的二进制打出每组 hex：
  `pair0 L=…"CLI for Claude"` → `R=…"CLI tool for Claude"`、`pair1 Main→Default`、
  `pair2 Codex CLI→Codex CLI tool`、`pair3 give→provide`，四条都真的在改；
  `TestSanitizeRewritesAllFire`（断言左右不同 + 写了必须生效）也一直绿。
  报告读到的应是渲染弄花的视图 —— 这个坑我自己也踩过一次（v1.28.9）。

### 功能错误

* **#2 `inReqRange` 未定义**（我 v1.29.0 引入）—— 归档关闭时 `loadLogs` 调它抛
  ReferenceError，整页固定显示「日志读取失败」。补上定义（用 `trangeState('reqRange')` 的
  from/to 筛内存记录），删掉从未使用的 `reqRangeState` 声明，并加「调用了但没定义」的守卫用例。
* **#3 `#view-models` 的标题栏整段丢失** —— 只剩孤立的 `</span></h3>`，该页没有标题、
  `.box > header` 样式不生效。补回 `<header><h3>模型与档位…</h3>`。
* **#4 `session_sticky.enabled` 不在重启清单** —— 它只在启动时决定是否创建 Router，
  面板保存后提示「已保存并立即生效」，实际要重启。补进清单。
* **#5 `cmd/login` 的 realm 恒为 cn，domain 推断分支不可达** —— 不传 `--realm` 登录国际版账号
  会被写成 `realm=cn`，网关按 CN 域路由。改为：显式 `--realm` 优先，否则交给 `ResolveRealm`
  按 domain 推断（新增 `realmExplicit` 标记与 `realmIfExplicit`）。
* **#8 登录/导入自动签到后不记「今日已签」** —— 账号行一直显示「签到」。补 `NoteCheckinDone`
  （含「今天已签到」形态）。
* **#9 11158 的 hint 被通用文案覆盖** —— `GatewayHint(ErrModelBlocked)` 是「后端没有这个模型」，
  与「等级不支持」相反。已定性为 `model_not_allowed_for_account_type` 时不再覆盖 hint。
* **#10 `cmd/credit` 非周期分支仍缺 `used` 钳制** —— v1.28.9 只钳了 `remain`，
  补 `used > size` 与 `remain = size - used` 回算。

### 逻辑与一致性

* **#11 一键完成整批 accept** —— 面板单任务入口早按 20 条分片，一键完成整批发；
  任务多时第一步整批被拒。改为 20 条分片。
* **#14 队列扫描 panic 时返回空文案** —— 命名返回值保持零值，前端弹空 toast。
  在 recover 里回填 msg/level。
* **#15 `apiEnvelope.Code` 是 int** —— 上游把业务码写成 `"11102"` 时整个 Unmarshal 失败，
  按 code 分类的策略全失效。新增 `flexInt`（数字/字符串都吃，非数字按 0）。
* **#17 `hasBusinessEnvelope` 只认紧凑 `"code":`** —— `"code" :` 会被判成 WAF 拦截页，
  走 IP 级 fail-fast。改为只认字段名。
* **#19 `loginPoll` 不校验 TTL** —— 超过 15 分钟的 state 仍可被轮询完成。补校验。
* **#22 `covered` 只在回读成功时登记**（我 v1.28.9 改的）—— 回读失败时 Buddy_App 与
  Buddy_App_QQ 共用的那次上报不被标记，紧接着的会再报一遍。改为动作跑过就登记。

### 已知限制（本轮记录未改）

* **#7** `parseGlobalModelNames` 不支持顶层数组（要动两处解析入口）
* **#12** `/v1/models` 在 global 探测中静默少一半（要给接口加 `probing` 字段）
* **#13** promo 时区解析后未使用（需整条链路带 zone）
* **#16** `upstreamBaseForRealm` 硬编码 base（配置要透到 hint 层）
* **#18** 服务端 requestId 只认紧凑 `"id":"`（改动落在 SSE 扫描热路径）
* **#20** `skipBlocked` 每条过期记录落一次盘（写放大族）
* **#21** 非流式先记账再写响应（调整顺序会影响成功路径的统计时机）

### 测试

新增 `TestAppJSInReqRangeDefined`（app.js 里「调用了但没定义」的守卫）。
`upstream 225 / server 96 / panel 54 / pool 188`，**全部 0 失败**（20 秒）。

## v1.29.0

**本版 = 第二十五份审查报告（代码审查报告.md，22 条）。22 条全部为真，
其中 4 条（#1/#4/#17/#22）是我最近三版引入的。**

### 高

* **#1 特征表被注释吞掉一行** —— 我上一版补 `cc_version` 时那行少了换行，注释把
  `"cc_entrypoint",` 整行吞进同一行 → 特征表里没有它。只带 `cc_entrypoint` 的正文
  `hasFingerprint()` 返回 false，整条净化被跳过、指纹原样出站。已拆成两行并补测试。
* **#2 导入把「已过期超过 24h」的 token 改写成 now+1h** —— `NeedsRefresh(10m)` 判据是
  `now+10m >= ExpiresAt`，伪造成未来时间后前 50 分钟**恒不刷新**，每次 chat 都拿过期
  access token 打上游（401/12153，三振还禁用账号）。改为写 0（未知），与登录路径同口径。
* **#3 看门狗两条 continue 绕过 `armAlarm`** —— 一次性 `setExactAndAllowWhileIdle` 只有
  每轮重臂才维持「每 5 分钟一次」；停在「外部实例复用」或反复自愈态时第 3 层自启失效。
  把重臂提到两条分支之前。
* **#4 队列绑了 HTTP 请求 ctx**（我 v1.28.4 改的）—— `startGrowthQueue` 是 `go` 之后立即
  返回，handler 一写完响应 net/http 就 cancel ctx；派发循环里 `select` 两分支同时就绪时
  **随机**命中 `ctx.Done()`，剩下的账号全被标成 skipped。表现为「点一次只跑前几个账号」。
  改为 `context.Background()`（定时任务入口本来就传 Background）。
* **#5 单域失败时把原因丢掉** —— `fetchErrs` 只在 `out` 为空时才用；CN 失败 / global 成功
  时列表少一半却没有任何提示。响应里补 `errors` 与 `note`。

### 中

* **#6 异步派发后跨过的下一个时点被整天跳过** —— 批次改后台跑后主循环立刻重算
  `nextWake`，若本批跑过了下一个时点（如 10:00 活跃上报），`nextFire` 直接返回次日。
  记入 changelog 作为已知限制（补跑需要引入「已过未执行槽位」队列，属结构性改动）。
* **#7 `model.json` 每条一次全量落盘** —— 冷缓存 + 30 个模型 = 30 次全量写。
  已知限制：与 #11/#12 同属「写放大」，统一改成「置脏 + 定时落盘」需要接 pool 的 flusher
  或新起一个 debounce 定时器，本轮未做（改动面比收益大）。
* **#8 progress 覆盖把 target 写成 0** —— `progress:{current:3,target:0}` 时整对覆盖，
  `Claimable` 判据恒 false → 永远不可领、队列反复重跑并累计跳过名单。改为逐字段覆盖。
* **#9 择新恢复用 `SavedAt` 与 mtime 比较** —— 同秒/时钟回拨会选中旧快照，覆盖本地更新的
  冷却/熔断/成本台账。已知限制：需要引入单调 revision，属 schema 变更。
* **#10 签到日界用本地时区、硬冷却用固定 +08:00** —— 主机时区非 CST 时面板「已签」与
  「何时解冻」互相矛盾。已知限制（统一口径需改配置语义）。
* **#11 跳过名单过期清理在扫描热路径落盘** / **#12 11158 每命中一次落一次盘** ——
  同 #7 的写放大族，本轮只记录。
* **#13 超时文案说「任务仍在后台继续」但实际被中止标记掐掉** —— 文案改成「流水线已中止」。
* **#14 登录轮询任何一次错误就永久停止** —— `api()` 现在把 `status` 挂在 Error 上，
  轮询只在 4xx（state 真失效）时终止，网络抖动/5xx 继续重试。

### 低

* **#15 `/v1/models` 在 global 探测进行中静默少一半名单** —— 面板侧有
  `GlobalProbeInFlight()` 区分，接口侧没有；记录（需要给接口加 `probing` 字段）。
* **#16 注释说 max_body_mb 已移除、实现仍在生效** —— 注释更正（`MaxBytesReader` 默认 64MB）。
* **#17 注释说 `Error.Status` 是真实 HTTP 状态、实现是语义状态**（我 v1.28.9 改的）——
  注释更正，并说明真实状态在 `Error.HTTPStatus`。
* **#18 `CooldownUntilTomorrow4AM` 名不副实** —— 注释写明实际是「当天 09:00 / 次日 04:00 /
  次日 09:00」三选一（不改函数名，避免动调用点）。
* **#19 日志环按单次 Write 切行** —— 多 goroutine 并发时行序会交错（内容不坏）。记录。
* **#20 `loginTimer` 覆盖前未 clearInterval** —— 起新轮询前先 `stopPoll()`。
* **#21 `checkAuthGate` 吞掉所有非密钥错误** —— 其余错误改为 toast 提示。
* **#22 `recentInOrderLocked` 用长度判「未写满」** —— 目前正确但脆弱；记录。

### 测试

新增 `TestSanitizeCcEntrypointFeature`（只带 cc_entrypoint 也必须进净化并剥离）、
`TestParseGrowthTasksProgressKeepsFlatTarget`（progress target=0 不许覆盖平铺 10）。
`upstream 225 / server 96 / panel 53 / pool 188`，**全部 0 失败**（16 秒）。

## v1.28.9

**本版 = 第二十四份审查报告（BUG-REVIEW.md，25 条）。25 条全部为真（其中 3 条是我上一版引入的
#5/#12/#20）。另发现并修掉一处**由本轮 UseNumber 改动引发的连带回归**。**

### 高优先级

* **#1 `hasImagePart` 对混合会话永远 false** —— 结构体要求**每条**消息的 `content` 都是数组，
  而真实请求里 system 与历史轮次是字符串 → `json.Unmarshal` 整体报错 → 直接 return false。
  于是只要会话里有一条纯文本消息（几乎全部带图请求都这样），`reqHasImage` 恒 false，
  11133「模型不支持图片」的 hint 永远不触发。改为 `Content any` 逐条判断。
* **#2 主改写管线没用 UseNumber** —— `prepareBody` 是**每个** chat 请求都走的主路径，
  默认解码把 >2^53 的 `seed`/微秒时间戳静默改写；而同仓 `rewriteModel`/`clampNToOne`/
  `prompt.Rewrite`/`InjectPromptCacheKey` 都刻意用了 UseNumber —— 口径自相矛盾。
  改用 UseNumber 后**连带修掉两处数字分支**：`translateMaxCompletionTokens` 与
  `clampGPTMinMaxTokens` 只认 `float64`，不补 `json.Number` 会让「别名翻译」和
  「GPT 系 max_tokens 抬到下限」静默失效（Claude Code 切模型的极小探针又会被 11133 拒）。
  这两个用例当场把回归抓出来了。
* **#3 `12153` 用整段 body 子串匹配且无状态码门槛** —— token 数/requestId 片段里出现
  12153 就被判 `ErrSessionDead`，连续 3 次**永久禁用账号**。裸数字标记加 401/403 门槛，
  文本标记（Offline user session not found）不设门槛。
* **#4 业务码错误的 `Error.Status` 仍是真实 HTTP 状态（常 200）** —— 下游按 Status 分支的
  逻辑全部失效：`ClaimRewardMP` 的 400 降级不触发、`IsBuddyTaskIncomplete` 判不出门槛未达标
  → 每轮巡检重打一次。`Status` 改为语义状态（`businessCodeStatus` 合成值），
  另加 `HTTPStatus` 保留真实状态供日志/排障。

### 中优先级

* **#5 硬冷却保护分支只置脏不改状态**（我 v1.28.6 改的）—— 每次并发软冷却都 `dirty.Store(true)`，
  `startFlusher` 每 5 秒全量重写 state.json。去掉这三处置脏。
* **#6 `SetCredits` 全仓无调用且不钳负值** —— 补 `<0 钳 0` 并注明仅测试/扩展使用。
* **#7 小时校验无视「任务已禁用」** —— `checkin_enabled=false` + `checkin_hours=[-1]`
  （用户照错误文案去关闭任务后的残留）启动直接失败。改为按各任务的 enabled 开关跳过校验。
* **#9 手动全量刷新余额用无 ctx 版本** —— 46 号最坏 ≈ 7 分钟。改用 Ctx 版并加 10 分钟上界
  （进程级可取消 ctx 需要更大改造，见下）。
* **#10 归档关闭时时间范围筛选被忽略** —— `metrics.recent` 没经过 `reqRange` 过滤，
  用户选「今天/自定义区间」仍看到区间外旧记录。补过滤。
* **#11 `login.sh` 编译时没把 Go 加进 PATH** —— `signin.sh`/`credit.sh` 早补了，login.sh 漏了，
  在 `set -euo pipefail` 下直接 `go: command not found` 退出。
* **#12 `covered` 只在 `snap != nil` 时登记**（我 v1.28.8 改的）—— `loadTaskMap` 失败退化为
  逐次查询时，共用一次上报的两个码会各跑一遍动作链。登记移出 snap 判断。
* **#13 任务码大小写口径不一致** —— `autoActionFor` 用 `==`，`taskMapByCode` 用 ToLower；
  上游一改大小写，队列扫描判「没有该动作」而 runAutoAll 仍命中。改 `EqualFold`。
* **#14 全冷却兜底不校验 `modelCooled`** —— 对该模型处于 6004/11102 冷却的号照样被选中，
  `ModelBlockedForRealm` 的结论被兜底绕过，还顺带推进该号 `lastUsed` 把 LRU 带偏。补判据。
* **#15 `normalizeFrame` 每帧补 `usage: null`** —— 与 OpenAI chunk 形态不一致，
  严格校验存在性的客户端会拿到 null。改为上游没带就**不写该键**（相关 6 条用例已更新）。
* **#16 队列信号量抢占不可取消** —— 裸 `sem <- struct{}{}`，并发槽被长任务占满时派发循环卡住、
  断连也不退出。改 `select + ctx`（`runQueueItems` 增加 ctx 参数）。
* **#18 `loadExpiry` 在途时静默吞掉点击** —— 补一句「上一轮查询还在进行中」的反馈。
* **#20 末端 tier 分支没有 code/status 守卫**（我 v1.28.4 那段之后的邻居）——
  会把 `upstream_unreachable(502)`/`upstream_timeout(503)`/`waf_ip_blocked` 改写成
  `model_not_allowed_for_account_type(400)`，把「上游挂了」说成「换模型」。补守卫。

### 低优先级

* **#21 `expiresIn` 上限两处各写一份字面量** —— 导出 `upstream.RefreshTokenExpiresInMax`，
  login.go 改为引用，避免改一处忘另一处。
* **#23 `if a != nil` 恒真** —— `a` 由 `accountByUID` 保证非 nil，去掉死条件。
* **#25 日志频道前缀表漏项** —— `autotask ` / `panel: 领取任务奖励` / `panel: 全部接受` /
  `panel: 跳过名单更新` 全落到 sys 频道，面板按「任务」筛选时任务日志消失。补齐。
* **#17 / #19 / #22 / #24 死代码与文档口径**：`resolveModel` 永不返回空串（相关 `realm == ""`
  退化分支是死代码）、若干导出 API 仅单测使用、`chatPaths` 恒单元素 —— 记录在案，
  本轮只做最小改动（不删导出 API，避免破坏测试与外部调用）。

### 测试

新增 `TestHasImagePartMixedMessages`（字符串+图片混合、纯文本不误判）、
`TestClassify12153NeedsStatusGate`（401 判死号 / 400 不判 / 文本标记不设门槛）、
`TestAutoActionForCaseInsensitive`。
`server 96 / upstream 223 / panel 53 / pool 188`，**全部 0 失败**（15 秒）。

## v1.28.8

**本版 = 第二十三份审查报告（审查报告-应用缺陷.md，20 条）。20 条全部为真，
其中 4 条（BUG-01/03/15/19）是我最近两版改动引入的。**

### 我引入的四条

* **BUG-01 n 钳制只在「带 realm 前缀」时执行** —— v1.28.7 我把 `clampNToOne` 放进了
  `if bareModel != peek.Model` 分支里，而 OpenAI 兼容客户端默认发**裸名**（两者相等），
  那条分支根本不进 —— 最需要钳制的常规请求反而漏掉。移到分支外。
* **BUG-03 反探测改写按子串替换任意数字串** —— v1.28.7 我用 `strings.ReplaceAll` 改写
  `11-128`，正文里任意位置的同形子串（base64 片段、ID、时间戳、代码常量）都会被改，
  长度 +1、内容被篡改。改为边界正则 `(^|[^0-9A-Za-z_-])11-?128([^0-9A-Za-z_-]|$)`
  只命中独立出现的 token，并从改写表里移除这两条。
* **BUG-15 `Covers` 把 A 的任务对象写进 B 的快照键** —— v1.28.7 我为了防重复上报加的
  `snap[lower(c)] = after`，而 `after` 是 A 的 `*upstream.Task`（TaskCode/Current/Target
  都是 A 的）：A 已达标就误判 B 已完成，A 没推进就让 B 再跑一遍（正是我想防的重复上报）。
  改为只记「已覆盖」标记，B 命中标记直接跳过。
* **BUG-19 同一次 JobScheduler 任务调了两次 `jobFinished`** —— v1.28.7 我在用户已停止分支
  写了 `jobFinished(); return;`，而 `return` 会走 `finally` 再调一次。删掉显式调用。

### P1

* **BUG-02 脱敏删掉正文首尾空白** —— `sanitizeText` 结尾无条件 `strings.TrimSpace`：只要
  命中任一指纹，整段正文的缩进/行首空格/行尾空白全被删，代码块结构被静默破坏，
  而且 `sanitizeContent` 因 `s != c` 判成「已改写」，没有任何日志。去掉 TrimSpace。

### P2

* **BUG-04 显式空 `stream_options: {}` 不补 include_usage** —— 只判「键是否存在」，
  部分 SDK 默认发空对象 → 上游末帧不回 usage → token/credit/速率全缺。改为看内容。
* **BUG-05 `fetchV3ConfigModelMap` 先解引用后判空** —— 1794 行调 `a.AccessTokenValue()`，
  1795 行才判 `a != nil`，真传 nil 就是 panic。判空提前。
* **BUG-06 `mergeGlobalCatalog` 只在 primaryInfos 非 nil 时初始化 outInfos** —— 改任一侧非 nil。
* **BUG-07 非 Cycle 分支只钳 remain 不钳 used** —— 上游 `CapacityUsed > Size` 时出现
  「剩余 50 / 已用 150 / 面额 100」。补 used 钳制并保持 remain+used ≤ size。
* **BUG-08 `ReportMPEvent` 写死 `BillingBaseCN`** —— 同族的 ClaimReward / ReportWebEvent
  都按 realm 取 base，只有它硬编码。改 `c.billingBase(a)`。
* **BUG-09 `time.Time` + `omitempty` 输出 0001 年** —— `encoding/json` 对结构体的 omitempty
  不生效。前端新增 `hasRealTime()`（拒绝 year<1970），`ago()` 与到期排序统一用它，
  不再逐处特判。
* **BUG-10 无到期账号被排到最前** —— 零值时间能解析成巨大负时间戳，`!isNaN` 判成"有值"，
  排序排到所有真实到期时间之前。同上用 `hasRealTime`。
* **BUG-11 `modelExempt` 死代码但注释仍当判据** —— 生产代码零调用（可服务性只看
  `healthy()`），只有单测在用。函数保留（测试依赖），注释补明「不要据此推断探活语义」。
* **BUG-12 登录/导入后到期快照被清空不重建** —— `ReenableIfCredits` 会把
  `creditsExpiring/creditsEarliestExpiry/creditsEarliestRemaining` 全部清零。两条路径改用
  `UserResourceDetailedWithExpiry` + `SetCreditsDetailed` 重建（与面板单号签到路径同口径）。
* **BUG-13 `snapshotAt` 死代码且无边界检查** —— 全仓零调用，直接删除。
* **BUG-14 `Ring` 零值 panic** —— `&Ring{}`（cap==0）时越界 + 除零。`Write`/`Snapshot` 各补设防。
* **BUG-16 断连后队列项永久 pending** —— `runQueueItems` 收尾只复位 `running`，未执行项
  永远停在 pending。收尾时把 pending 标成 skipped（带 seq 守卫防写脏新一轮）。
* **BUG-17 队列结束后 `started` 恒 true** —— 只在「无可执行待办」分支清 `startedAt`。
  收尾统一清。
* **BUG-18 排序选择器存了废弃值时显示空白** —— 赋不存在的 option 值让 `value` 变空串，
  回落分支只改了 JS 变量没回写 select。补一行回写。

### P3

* **BUG-20 watchdog 把 fail 清零导致恢复日志丢失** —— 外部实例接管分支 `fail=0` 不留痕，
  「本实例失败 → 外部接管 → 本实例恢复」这条真实路径在 watchdog.log 里没有恢复记录。
  清零前先打一行说明。

### 测试

新增 `TestSanitizeKeepsLeadingTrailingWhitespace`、`TestSanitizeCodeOnlyStandalone`
（独立出现改写 / 长 token 内子串不动）、`TestPrepareBodyFillsEmptyStreamOptions`、
`TestRingZeroValueDoesNotPanic`。
`upstream 222 / server 95 / panel 52 / pool 188`，**全部 0 失败**（21 秒）。

## v1.28.7

**本版 = 第二十二份审查报告（CODE-REVIEW-BUGS.md，8 条）。8 条全部为真，其中 3 条
（BUG-01 / BUG-06 / BUG-08）直接指向我最近三版的改动。**

### 高危

* **BUG-01 导入的「后台化」被同步信号量抵消** —— 这是 **v1.28.6 我加 `importSem` 时的错**：
  抢槽写在了 `go func` **外面**，从第 4 个账号起 handler 会卡在 channel 上等前 3 个后台
  动作跑完。100 个账号的导入接口要几分钟才回包 → 浏览器/反代先超时 → 用户重试 →
  账号被重复导入。抢槽挪进 goroutine（并发上限仍是 3）。
  教训：同仓其它「先抢槽再起 goroutine」的写法都对，是因为它们后面有 `wg.Wait()`；
  这里没有等待点，同一个模式就变成了阻塞。
* **BUG-02 global 登录的 realm 回填失败漏了终态** —— 同文件另外四个失败分支都在 v1.28.2
  被我改成终态（completed=true + delete），唯独这一处漏了。`auth/token` 已成功即上游
  已消费 state，不置终态前端会空转到 15 分钟 TTL。
* **BUG-03 非流式 `n>1` 把多条候选拼成一条** —— `Aggregate` 把所有 choice 的 delta 追加进
  同一个 builder，只输出 `choices[0]`，客户端拿到两条候选首尾粘连的正文。
  采用报告的兜底方案：非流式把 `n` 钳到 1 并打 WARN（流式逐帧透传不受影响）。

### 中危

* **BUG-04 排程跨日靠 `+24h`** —— `Add(24h)` 是绝对时长，夏令时切换日会偏一小时
  （春季次日 09:00 变 10:00、秋季变 08:00；夜猫子 23:00 窗口会提前到 22:00 白跑一轮）。
  改为重建日期 `time.Date(..., Day()+1, ...)`。本机时区是 Asia/Shanghai 无 DST，
  但容器/别的部署时区会中招。
* **BUG-05 `prompt_cache_miss_tokens: 0` 被当权威值** —— 上游会同时下发真实命中数与 0 值
  兼容别名（本文件头已记录同形态的 `cache_read_input_tokens:0`）。采信 0 → 命中率显示
  100% → 「大前缀整段重算」的告警永不触发。改为 0 值时回落 `prompt-hit` 推导。
* **BUG-06 JobScheduler 兜底不检查「用户已停止」** —— 这是 **v1.28.6 我补 `user_stop` 时
  只改了 BootReceiver**，JobScheduler 这条复活路径没判：`cancel()` 抛异常被吞或系统已重排时，
  网关仍会被拉起。补同一门控。

### 低危

* **BUG-07 三个任务入口缺 global 门控** —— `accountTasks` / `accountTaskAuto` 都返回 501，
  而 accept / accept_all / claim 直接打上游 growth 端点 → 403 → 被包成 `502 accept: ...`，
  用户以为网关坏了。抽出 `rejectNoGrowth` 三个入口复用。
* **BUG-08 `realm_required` 覆盖掉真实原因** —— 这是 **v1.28.4 我加的那段**：`status` 的默认值
  就是 503，而上游超时/5xx/WAF/传输抖动这些分支只改 code/msg 不改 status，于是**任何** 503
  都被改写成「请给模型名加 global: 前缀」，真实原因（上游挂了 / IP 被拦）被抹掉，
  两者排查方向完全相反。补 `code == "no_healthy_account"` 守卫。

### 测试

新增 `TestClampNToOne`（钳制生效 + 无 n/n<=1/非法 body 一律原样）、
`TestUsageCacheMissTokensIgnoresZeroAlias`（0 值别名 → 按 prompt-hit 推导 800；非 0 显式值仍优先）。
改动涉及的 4 个包：`server 95 / upstream 219 / panel 51 / scheduler 65`，**全部 0 失败**。

## v1.28.6

**本版 = 第二十一份审查报告（CODE-REVIEW.md，22 条）。21 条为真、1 条部分属实。
#1「脱敏层整体失效」结论对、成因错 —— 我逐字节验过：那 5 组改写左右值确实不同、
而且都真的 fire，真正的坏点是 header 正则写成全拼、`11-128` 只覆盖一种拼写。**

### P0

* **#1 出站脱敏层** —— 报告说「4 组左右值逐字节相同、是空操作」。**实测不成立**：
  用 Go 打出每组左右值的 hex 与 `sanitizeText(rw[0])` 的结果，5 组都是 `eq=false / fire=true`。
  但脱敏确实基本没在工作，真实原因是四处：
  1. `sanitizeBareHdrRe` 写成 `x-anthropic-billing-hdr`（**全拼 header**），而真实键名与
     特征表都是 `billing-hdr` —— 差一个单词，整个裸键名兜底永远匹配不到；
  2. `sanitizeHdrRe` 的正则丢了键名，只剩 `(?i)\n]*;?\s*` —— 不删 header，反而会吃掉正文里的
     换行与右括号（数据损坏）；
  3. 裸键名替换成 `x-anthropic-billing-hdr` 它自己 —— 等于没改；
  4. `11-128` 只覆盖一种拼写（表里是 5 字节形态），另一种原样出站。
  修法：两种 header 拼写都用 `billing-(?:hdr|header)` 覆盖；剥离层要求「键:值」形态；
  裸键名缩写为 `x-anthropic-hdr`；`11-128` 两种拼写都改写成 U+2011 形态；
  并把**改写右值一律由左值 `strings.Replace` 派生**（结构上杜绝「左右相同 / 左右写反」）。
  另外补了 `cc_version` / `cc_entrypoint` 到特征表 —— 只有 cc_ kv 的文本此前连净化入口都进不去。
* **#2 全冷却兜底选中「无凭证占位号」** —— `pickEarliestExpiryLocked` 只判了 disabled/paused，
  漏了 `needAuth`。占位号带着从 state.json 恢复的冷却截止时 `expiry` 非零，会被兜底选中 →
  handler 拿到 `AccessToken==""` 的号 → `no refreshToken` 熔断+轮转 → 整池 503。
* **#3 队列把「已达标未领奖」的任务整条重跑** —— `growthPending` 只排除 `Claimed`，
  而单任务入口与 `runAutoAll` 用的都是 `taskDone()`（Claimed||Claimable）。
  `expert_5` 是 5 次真实对话 + 5 组召唤事件，白烧一遍。补 `Claimable` 过滤 +
  `runGrowthQueued` 里「已达标直接领奖」分支。
* **#4 `runAutoAll` 用启动快照判完成** —— 快照只拉一次、动作后不回写，任何「前一个动作顺手
  推进了后一个任务」的组合都按旧状态再跑一遍（`Buddy_App`/`Buddy_App_QQ` 共用一次上报最典型）。
  回读结果写回快照，并给 `autoAction` 加 `Covers` 标注「一次上报覆盖多个码」。

### P1

* **#5 `runSequentialEventTask` accept 后不回读 target** —— target 兜底成 1，上报 1 条就误判达标
  → `ClaimRewardMP` 撞 400 → 队列记一次无效，3 次进跳过名单。accept 后回读真实 target。
* **#6 单任务入口的 mp 回读不等待** —— 用 `taskByCodeMP` 只读一次，而上游计分异步（3–8s），
  几乎总是 `claimable=false`；「一键完成全部」用的是 `taskByCodeWaitingMP`。两入口对齐。
* **#7 keepalive 没有账号间节流** —— 签到/旅行/活跃/夜猫子都有 800ms 级延迟，唯独它是裸循环：
  46 个号在 22:00 连发 46 个 refresh（仓库多处注释列为 WAF 频控形态）。补 `keepaliveAccountDelay`
  + `RunKeepaliveNowCtx`（停机可打断），`runBatch` 改调 Ctx 版。
* **#8 `RunNightChatsCtx` 的 ctx 没传进对话** —— 用的是 `ChatStream`（内部 Background），
  ctx 只在两轮间的睡眠生效，一条长回复无法被打断。改 `ChatStreamContext`。
* **#9 两个会话头没做 header 安全清洗** —— `X-Conversation-Request-ID` / `X-Trace-ID` 直接取客户端
  原值，含 `\r\n` 时 net/http 在写请求阶段报 invalid header value → 传输层错误 → 轮转全失败 → 503。
* **#10 非流式缺 `total_tokens` 时整笔 credit 被丢** —— 上游只回 credit+prompt+completion 时
  `ok=false`，账本/reqlog/NoteModelCost 全当没观测到。缺 total 时用 prompt+completion 兜底。
* **#11 硬冷却分支顺手清掉其它模型的 6004 冷却** —— 一个号余额耗尽硬冷却到次日 04:00，期间另一条
  在途请求撞了模型 A 的 6004，就把模型 B/C 未到期的冷却一起抹了。硬冷却守卫改为「只判断不清理」。
* **#12 `Aggregate` 用 `%v` 包装读错误** —— 链断了，`net.Error.Timeout` / `DeadlineExceeded`
  全部判否 → 超时报成 502 stream_error，而不是 503 upstream_timeout，也走不到「超时不罚号」。
* **#13 Dockerfile 没注入版本号** —— 镜像里 `main.appVersion` 恒为 `dev`，面板左上角显示 vdev。
  改为 `APP_VERSION` 构建参数 → `VERSION` → `git describe` 三级回落。

### P2

* **#14 `cmd/credit` 的 global 域只试一条路径** —— 主程序是「无 /v2 → 404 再 /v2」双候选，
  CLI 只取第一条，上游只认 /v2 时全部 global 号报 404。补齐 fallback。
* **#15 `growth` 参数被强制改成 true** —— `if !body.Growth { body.Growth = true }` 让调用方
  永远关不掉。改 `*bool` 区分「未传」与「显式 false」。
* **#16 `writeAuthSnapshot` 不清扁平形遗留键** —— 升级成嵌套形后顶层 `accessToken` 等原样留着，
  按扁平键读的外部工具会拿到过期凭证。写嵌套形时删已知扁平键（未知手写键保留）。
* **#17 `exploreLast` 只增不减** —— 客户端可传任意模型名，map 随历史单调增长，`/status` 还整体
  序列化输出。超过 512 条时清理 24 小时前的条目。
* **#18 cockpit 导入的后置动作没有并发上限** —— 导入几百个号同时发起几百组上游请求。
  补 `sem=3` + panic 兜底。
* **#19 脱敏测试的断言自相矛盾** —— 同一条断言里既要求「包含」又要求「不包含」，两条不可能
  同时成立；实际上两条查的是**两个只差一个连字符的不同字符串**（这也是它一直没抓到 #1 的原因）。
  重写为「改写后不再含被拦原文」，并新增 `TestSanitizeRewritesAllFire`（左右不许相同、写了必须生效）
  与 header 指纹用例。
* **#20 券码批量抢槽不可取消** —— 裸 `sem <- struct{}{}`，关页面后仍把剩余账号查完。改 select+ctx。
* **#21 `model.json` 落盘用固定临时名** —— 多实例/并行测试会互相覆盖。复用 `auth.ReplaceAtomic`。
* **#22 用户点「停止」后重启手机仍会自启** —— `stop()` 只写了 `service_up=false`，没持久化
  「用户主动停止」；`BootReceiver` 无条件拉起。补 `user_stop` 标记：停止时置位、开机时判、
  用户打开 App 时清除。

### 测试

`upstream 218 / pool 188 / panel 51 / server 94 / scheduler 65 / auth 29 / session 21`，
本轮改动涉及的 7 个包 **全部 0 失败**。

## v1.28.5

**本版 = 第二十份审查报告（审查报告-应用bug.md，13 条）。13 条全部为真，其中 #6 是
v1.28.4 我修 #7 时引入的新问题（提前 break 留下零值行）。**

### 高危

* **#1 账号级冷却连带删掉 (账号,模型) 负缓存及退避计数** —— `clearRoutingModelCooldownsLocked`
  无条件删掉全部非 AuditOnly 条目，而这些条目同时承载两种语义：6004 模型级限流 与
  11102/11158 的**上游事实**。一次 60s 的账号级软冷却就把「这个号用不了这个模型」连同
  `Hits` 一起清空 → 下次再去撞同一个必败模型、退避从 6h 重头学（与 v1.28.4 里
  `pruneExpiredModelCooldowns` 刻意保留 Hits 的设计直接冲突）。改为按 reason 前缀保留
  11102/11158 条目。
* **#2 6004 + `Retry-After` 把整号冷却** —— 同一分支里「带重置文案的 6004」走
  `CooldownSoftForModel`（只锁模型），「只有 Retry-After 头」却走 `CooldownSoftRate`
  （整号），同一份上游错误两种行为：换个模型本可继续用，现在全被 429 挡掉。
  改为 `modelRateLimited` 时走模型级冷却。

### 中危

* **#3 `cmd/credit` 非周期包不钳制** —— `CapacityRemain > CapacitySize` 或为负时，
  `-pretty` 打印「剩余 150 / 面额 100」，汇总与依赖这份 JSON 的脚本一起偏大。
  照搬 `internal/upstream` 的钳制口径。
* **#4 三个工具的 auth 扫描口径与网关不一致** —— 网关 `workbuddy*.json`，工具只认
  `workbuddy-*.json`：手工维护的 `workbuddy.json` 会被网关加载却被工具静默跳过
  （signin/trial 还会直接报 "no auth files"）。三处统一。
* **#5 任务码兜底解析遍历 map（随机序）** —— 账号下有两个 valorant/perler 相关码时，
  同一任务点两次可能解析成不同 code，表现为「一次成功一次报没有此任务」，无法稳定复现。
  改为固定关键词优先级 + key 字典序。
* **#6 `packages` 断连时输出空账号行** —— 这是 **v1.28.4 我加 `break dispatch` 时引入的**：
  `out` 是预分配切片，未派发的下标保持零值，最后无条件回出去就是一堆 `{"uid":""}`。
  按 `schoolVouchers` 的同口径过滤。`schoolVouchers` 早就防了这个形态，我漏了。
* **#7 队列 `queueSet` 没有 seq 守卫** —— 上一轮 goroutine 还没退出、下一轮已替换
  `q.items` 时，晚到的 skipped 标记会写脏**新一轮**队列（用户看到「刚点执行就全部跳过」）。
  `queueMarkAt` 早就有守卫，同一文件的 `queueSet` 漏了。
* **#8 扫描槽位不可取消 + 分组顺序不定** —— 裸 `scanSem <- struct{}{}` 让断连后仍要等满
  4 个槽位；各 goroutine 各自 `append` 使完成顺序成为入队顺序（注释承诺的是「保持顺序」）。
  改成 `select` + ctx，并按 `states` 下标原位写入、`wg.Wait` 后顺序拼接。
* **#9 过期绑定压制「优先空闲号」** —— `bound` 统计没过滤过期条目，过期绑定 5 分钟内仍把
  uid 当成「非空闲」，`idle` 集合被低估 → 新会话总撞在同一批号上。读路径跳过过期。

### 低危

* **#10 缓存命中率告警阈值与实现不符** —— 注释承诺 <10%，实现只有 `hit==0` 才判断，
  1%~9%（正是费用异常最该提示的形态）永不出 WARN。改按 `hit/(hit+miss)` 判定，
  阈值抽常量 `cacheHitWarnFloor`，告警文案带上具体命中率。
* **#11 出站 body 经 map 往返丢数字精度** —— `json.Unmarshal` 把整数落成 float64，
  >2^53 的 seed/微秒时间戳回写成 `9007199254740992`，还可能出现科学计数法。
  `rewriteModel` / `prompt.Rewrite` / `prompt.Append` / `InjectPromptCacheKey` 四处
  统一改 `UseNumber`（数字原文进出）。
* **#12 `cmd/credit` 空 auth 目录被当成成功** —— `Glob` 的返回值被 `_` 丢弃、也不校验空数组，
  输出 `{"accounts":[]}` 且 `exit 0`，脚本分不清「没登账号」与「查完了没数据」。
* **#13 `login.sh` 丢掉 cmd/login 返回的 realm** —— 写文件时按 domain 里有没有
  `workbuddy.ai` 反推，global 号 domain 为空时会被写成 `cn`（网关随后把它路由到 CN 上游，
  chat/签到全挂）；脚本也从不给 `--realm` 传参，国际版账号根本登不上。
  改为优先用返回的权威 `realm`，并支持 `bash login.sh [cn|global]` 透传。

### 测试

新增 4 组：`TestClearRoutingKeepsModelNegativeCache`（11102/11158 保留、6004 清除）、
`TestCacheMissWarnsAtLowHitRate`（2% 告警 / 80% 不告警 / 从未命中不告警）、
`TestRewriteModelKeepsBigInt`（`9007199254740993` 原文保留且不出现科学计数法）、
`TestEffectiveTaskCodeDeterministic`（100 次解析同结果）。
全量 **770 通过 / 0 失败**。

## v1.28.4

**本版 = 第十九份审查报告（CODE-REVIEW-2026-10-21.md，14 条）。13 条为真、1 条半真
（#7 里 `syncNicknames` 那半条不成立：它在回完 200 之后的后台 goroutine 里跑，没有活连接可断）。**

### P0

* **#1 `StartBalanceRefresh` 任务族锁无 defer、整条链无 panic 兜底** —— `RunBalanceRefreshNowCtx`
  只要 panic 一次（上游响应形状变化、索引越界），`TaskBalance` 永久不释放：面板「刷新余额」
  此后恒 409、后台周期刷新彻底停摆，且没有任何日志。内层那个每号一个的 goroutine 同样没有
  recover —— 子 goroutine panic 无人接 = 整进程退出（同仓 panel 的各条后台路径都加了兜底）。
  EndTask 改 `defer`，两层各加 recover。
* **#2 自愈退避 2s 短于优雅停机 5s → 新进程 `bind: address already in use`** —— `selfHeal`
  只发 SIGTERM、`backoffMs(1)=2s` 后立刻拉起，而 Go 侧 `srv.Shutdown` 预算是 5s（有在途 SSE
  时必然跑满）→ 旧进程还占着 7863。把 `restartGateway` 里那段「轮询等旧进程退出至多 8s」
  抽成 `awaitExit(old, 8000)`，两处共用；`selfHeal` 先捕获旧句柄再杀（`killProc` 会置 null）。
* **#3 裸模型名恒判 `realm=cn`：纯 global 池被硬过滤成 503** —— OpenAI 兼容客户端 / Claude Code
  / Codex 默认发裸名，而 503 是「可重试」语义，它们会就着同一个裸名无限重试，
  「加前缀 / 换模型」这条正确处置永远不触发。保留 D6 的裸名=cn 语义（改成跨域会把握手
  归一给别的域，风险更大），把「本域无可服务号、但另一域有号」这个确切场景改成
  **400 + `realm_required`**，message 写清要加 `global:` 前缀。
* **#4 降级开关是进程级全局** —— 任意一个客户端被内容策略误拦，全站当天都改走中性提示词
  （`append` 还会退化成 replace），Codex/Claude Code 的项目规范被整段替换。
  改成按客户端隔离：key = 会话键，没有会话头时用「UA + 模型」指纹；键数上限 256（超限先清过期，
  再超就重置并告警）。重置时刻仍是次日 00:00。

### P1

* **#5 非流式聚合断流仍报 `finish_reason:"stop"`** —— 半截答案被客户端当完整结果落库。
  判据**刻意收紧**：只有「既没 `[DONE]` 也没给过任何非空 finish_reason」才改判 `length`。
  只看 `!sawDone` 会把 WorkBuddy「完整结束但不发 [DONE]」的大量正常回复误标成截断
  （工具调用分支早就有同款注释说明这是常态）。
* **#6 `ModelBlockedForRealm` 用写锁做纯只读聚合** —— 它在「每次选号失败」的出口被调用，
  写锁会让模型限流风暴把并发的 pick / `/status` / `/healthz` 一起串行堵住。改 `RLock`。
* **#7 批量接口不响应断连** —— `packages` 抢槽是裸 `sem <- struct{}{}`，关页面后仍会把
  剩余账号全部查完（46 号 ≈ 7 分钟）。改 `select` + ctx。**`syncNicknames` 那半条不成立**：
  它由「手动刷新」在回完 200 之后的后台 goroutine 调用，没有活连接可断，按断连取消
  只会把刷新做一半 —— 已还原并写明缘由。
* **#8 `session.Router.touch` 不校验身份** —— 并发换号后迟到的续期会把会话写回刚失败的号
  （连 Redis 绑定一起写错，重启后恢复的还是错绑定）。写锁内 re-check `cur.uid == uid`。
* **#9 11102 负缓存的指数退避形同虚设** —— `prune` 过期即整条删除，`Hits` 跟着丢，
  下次又从 0 起算 → TTL 永远 6h，注释承诺的 6h→12h→24h 不可达。改为只清冷却、保留 `Hits`。
* **#10 mp 合并任务的 `seen` 只由已入队项构建** —— 被判成 skipped 的任务会被重判一遍，
  「跳过 N 个」双计。`seen` 改由**全量**任务码构建（与 `loadTaskMap` 同口径）。

### P2

* **#11 `NewHandler` 的 `PromptMode` 缺省 `custom` 与 config 层 `passthrough` 相反** ——
  裸用 `NewHandler` 拿到的是 custom，而 custom 在 `PromptText==""` 时什么都不做；
  哪天给 PromptText 赋值就会静默替换所有客户端的 system。缺省对齐，并对「custom 但文本为空」告警。
* **#12 `chatStatsReader.Read` 丢尾巴** —— 这是 **v1.28.3 我自己引入的回归**：为了「数据与错误
  一起返回」而漏了 pend 的存在，`(n, io.EOF)` 一返回调用方就结束，pend 里的字节永远读不出去。
  新增 `pendErr`：EOF 寄存到尾巴吐完之后。
* **#13 日志环每次写入都切片搬家** —— `append` 后 `entries[overflow:]`：容量每写一行少 1，
  容量耗尽整块重分配并拷贝 cap 条（= 每几百条日志一次 500 元素拷贝 + 一次分配）。
  改真环：固定数组 + `head/size`，写 O(1) 零分配，`Snapshot` 按环序展开。
* **#14 `accountRevive` 忽略 `Revive` 的返回值、`Revive` 不清 `needAuth`** ——
  Redis 快照恢复的占位条目只有 UID 没凭证，`healthy()` 因 needAuth 恒 false，
  面板「解冻」后显示已恢复、请求还是 503。`Revive` 一并清 `needAuth`，handler 改用返回值判存在。

### 测试

新增 5 组：`TestRingWrapKeepsOrderAndEvictsOldest`、`TestRingSnapshotBeforeFull`、
`TestTouchDoesNotOverwriteRebind`、`TestAggregateMarksTruncationWithoutDoneOrFinish`、
`TestAggregateKeepsExplicitFinishWithoutDone`（最后这条是反向用例：上游给过 finish_reason
只是没发 `[DONE]` 时**不许**误标截断）。降级门的两条既有用例改成按 key 断言，并补了
「别的客户端不受影响」。全量 **766 通过 / 0 失败**。

## v1.28.3

**本版 = 第十八份审查报告（CODE-REVIEW-BUGS-20261021.md，14 条）。13 条为真、1 条部分属实
（#10 的空 buffer 分支按 `io.Reader` 约定本就合法），全部落实。**

### 高危

* **#1 缺 `uid` 的 auth 文件进池** —— `pool` 以 UID 作 map key，空 key 会让 `auths/` 下所有
  缺 uid 的文件互相顶替（只有第一个能进，其余被 `seenUID` 当重复丢弃），而面板路由
  `/accounts/{uid}/...` 匹配不到空路径段 —— 那个号**能发请求，但复活/禁用/签到/删除全点不动**。
  改为 `LoadDir` 直接跳过并打含路径的 WARN（与 `missing accessToken` 同口径）。
  没有采用「按文件名派生 uid」：那会把假 UID 写进 auth 文件、还会作为 `X-User-Id` 上行。
* **#2 OAuth 登录落盘失败不置终态** —— `MkdirAll` / `SaveAtomic` 两个失败分支只 `return`，
  而 `auth/token` 已成功（上游已消费该 state），defer 又把 `consumed` 复位 → 前端 3 秒一次
  poll 空转到 15 分钟 TTL。与同函数里已有的两个终态分支同构：`completed=true` + `delete`。
* **#3 429 重置时间已成过去 → 冷却 1ms** —— 上游重置时刻落后本机时钟（手机时间偏移、
  容器时区漂移、上游重放旧正文）时，`cappedSoftUntilLocked` 返回 `now+1ms`：被限流的号
  立刻回池，`rotateBackoff` 只等 0.5~1s，同一个号马上又被选中，限流保护形同虚设，
  而且该分支不推进 `softStreak`、连退避都不触发。改为回落到调用方给的退避基数（再按
  `softRateMax` 封顶）。
* **#4 空对象 `{}` 补 `api_key` 写出非法 JSON** —— 注入时无条件拼前导逗号，对 `{}` 得到
  `, "api_key": …`，网关 `Load()` 报 parse config 后 `log.Fatalf` 退出，看门狗按退避无限
  重拉，界面永久「启动中」。分隔符改为按前缀末字符决定（空对象/已含 `{` 时不加逗号）。
* **#5 日志翻代失败后本次运行不再落盘** —— `renameTo` 返回值没看，而 `pump` 起始处
  `writeOn = logFile.length() <= 上限`；翻代失败时原文件仍超限 → 整条流只读不写。
  翻代失败时原地截断（与 `appLog` 的兜底同口径）。

### 中危

* **#6 11115 大小写兜底是死条件** —— 判据 `(m != ToLower(m) && …)` 对全小写的 markers 恒假，
  上游回 `Prompt is too long` / `PROMPT IS TOO LONG` 时判不出来，落成 `ErrNotFound`
  （白冷却账号 60s）或 `ErrClient`（白换一次号）。改为双向比对。
* **#7 归档单文件读失败整页 500** —— `return out, err` 把已读到的记录一起丢掉；并发 prune
  刚删、目录被手工清理、单文件权限丢失都会命中。改为跳过该文件（目录级失败仍在上面上抛）。
* **#8 保留期按 mtime 判断** —— 目录被整体拷贝/从备份恢复/容器换卷后 mtime 全是"现在"，
  `RetentionDays` 永不生效；`MaxBytes` 淘汰同样按 mtime 优先删错文件。改为按文件名日期
  （`requests-<day>[.<idx>].jsonl`，read 侧早已按它排序），日期不可解析时退回 mtime。
* **#9 `maxBuckets` 兜不住内存** —— 折叠只动「早于 90 天」的小时桶，异常流量产生的都是
  「现在」的桶，超限后一个也删不掉。补一条硬上限：超限时按时间淘汰最旧的小时桶（直接丢，
  不折成日桶 —— 它们本就是同一小时里基数爆炸的异常键）。
* **#10 `chatStatsReader.Read`** —— 空 buffer 返回 `(0,nil)` 按 `io.Reader` 约定**本就合法**
  （这条只算部分属实）；但「有数据却把 err 吞到下一轮」确实多余。改为显式短路空 buffer +
  数据与错误一起返回（`n>0` 带 err 是契约允许的）。

### 低危

* **#11 归档读取整文件扫描** —— 注释承诺的「凑够 limit 即停」只在文件之间生效，单文件
  （上限 16MB ≈ 10 万行）仍全量解析。新增 `readFileTail`：64KiB 分块从尾部倒读、凑够即停、
  跨块半行拼接，结果与全量读的最后 N 条逐条一致（有单测钉住）。
* **#12 `load` 对桶数无上限** —— 文件被写坏或合入超大历史后，进程启动即吃满内存，第一次
  flush 还会原样写回。补 `2*maxBuckets` 封顶（按时间保留最新）+ `Scope` 合法性校验。
* **#13 `credits: -1` 哨兵** —— 余额未知时不下发该字段（并给 `credits_ok:false`），
  契约从"靠前端 `>= 0` 判断"改成"缺字段即未知"。
* **#14 环形写仍是 O(n) copy** —— 每请求持锁搬 99 个 `Event`（20 多字段）。改成下标覆盖
  的真环写：写 O(1)，`Snapshot` 时按环序展开一次。

### 测试

新增 9 组：`TestLoadDirSkipsEmptyUID`、`TestCappedSoftUntilExpiredResetFallsBackToBase`、
`TestClassifyPromptTooLongCaseInsensitive`、`TestReadFileTailMatchesFullRead`、
`TestRecentRingOrderAfterWrap`、`TestPruneUsesFilenameDate`、
`TestRollupDropsOldestHourBucketsOverCap`、`TestLoadCapsBucketCountAndSkipsBadScope`
（后两条把 `maxBuckets` 临时压到 5，否则要造 40 万个桶）。
全量 **761 通过 / 0 失败**。

## v1.28.2

**本版 = 第十七份审查报告（BUG-REVIEW-2026-10-21.md，A1-A4 / B1 / C1-C2 / D1-D4 共 11 条）。
逐条复核后**11 条全部为真**，无一条误报。其中 A4 是唯一会造成用户可感知损失的：上游抖一次就吃 1/3 次跳过额度。**

### 高优先级

* **A4 回读失败被当成「进度未变化」→ 好账号+可做任务被砍 7 天** —— `runGrowthQueued`
  与 `accountTaskAutoAll` 两处 `after, _ = p.taskByCode*` 把回读错误丢掉，`after==nil`
  于是 `progressed` 恒 false，调用方 `skipNote` 记一笔「连续无效」；上游每 5xx/超时一次
  吃 1/3 次机会，三次抖动后该 (账号, 任务) 被跳过 7 天 —— 而它什么都没做错。
  新增哨兵 `errTaskReadback` + 判据抽成纯函数 `queueVerdictOf(err, progressed)`，
  三档分流：有进展 → 清零；动作失败/确实没进展 → 计入跳过；**回读失败 → 两样都不做**。
  面板侧另标 `progress_error`，不再把「不知道」显示成「没动」。
* **A1/A2 CI 发布链** —— 版本号回落成 `dev` 导致 `-X main.appVersion=dev` 等于没注入、
  断言 `grep "dev"` 恒真（假绿）、publish 阶段 `TAG != SRC` 任何 tag 都发不出 Release；
  断言/打包/上传三步缺 `working-directory`，产物写进模块目录而校验在仓库根执行。
  改成三级回落（根 VERSION → 子目录 VERSION → `git describe`）+ **取不到就 exit 1**，
  并给三步补齐同一 `working-directory`（`uses` 步骤用显式路径）。
  说明：该 workflow 位于 `workbuddy2api-panel/.github/`，在本仓（根目录不放 .github）
  不会被执行；修的是它自己声明的上游布局。

### 中优先级

* **A3 队列接口吞掉 JSON 解析错误** —— `_ = json.NewDecoder(...).Decode(&body)` 失败后
  仍按默认值真的启动一轮扫描与执行，前端只看到「已启动」。改为解析失败回 400
  （`io.EOF` 仍按默认值跑），把诊断线索还回来。
* **B1 `redisstore.Close()` 的 10s 超时形同虚设** —— 超时只约束第一段等待，
  紧接着无界 `workerWG.Wait()` 又把耗时放开，单个 worker 卡在慢写就能拖穿
  `run.sh` 的 8s 停机预算 → `kill -9` 把最后一次 Flush 夺走。第二段同样套
  `select` + 超时，`Close()` 保证有界返回；两段时长提成变量供测试压到毫秒级。
* **C2 升级后浏览器可能继续跑旧 `app.js`** —— 资源与二进制同体但 URL 没版本串，
  启发式缓存会给出「新后端 + 旧前端」。加 `Cache-Control: no-cache` + 内容 ETag，
  命中 `If-None-Match` 回 304 空体（启动时算一次指纹，不逐请求重算）。
* **C1 到期卡片文案与判据各说一套** —— 过滤条件是「未来有批次」（无 7 天上限），
  空态却写「7 天内无到期积分」。文案改成「无未到期积分」，与判据对齐。

### 低优先级（潜伏雷区）

* **D1** `for _, st := range` 遮蔽外层 `*chatStat st` → 循环变量改名 `as`。
* **D2** `names, infos := ...` 遮蔽命名返回值 → 改赋值，避免日后改裸 return 退化成零值。
* **D3** 构造期 `loadTierLocked()` 无锁调用（注释要求持锁）→ 显式 `p.mu.Lock()`。
* **D4** `model_tier.json.tmp` 固定名 → 复用 `auth.ReplaceAtomic`（唯一 tmp + 原子替换）。

### 测试

* 新增 `TestQueueVerdictOf`（5 条分流，含「回读失败但已确认有进展」）、
  `TestTasksRunQueueRejectsBadJSON`、`TestStaticAssetCacheValidation`（200 + ETag + 304 空体 +
  两个资源指纹不许撞）、`TestCloseBoundedWhenWorkerStuck`（卡死 worker 下 Close 0.06s 返回）。
  全量 **753 通过 / 0 失败**（panel 45→48，redisstore 6→7）。

## v1.28.1

**本版 = 面板「模型与档位」新增 `1017` 版本徽标：WorkBuddy 目录里的 DeepSeek 4.1 Flash
（`cn:` / `global:` / `-sg` 三条线）跟官方直连的 `deepseek-flash` 用同一套判据，一眼看出是哪个版本。**

### 功能

* **1017 版本徽标** —— `mdRowHtml` 的能力徽标行新增一枚 `1017`（新样式 `.tag.info`，中性蓝，
  跟能力徽标的绿/黄分开）。判据 `is1017Model(m)`：先用 `mdModelKey` 归一化
  （去 `cn:` / `global:` 前缀、转小写、空格下划线统一成连字符），再比对
  `deepseek-flash` / `deepseek-v4.1-flash` / `deepseek-v4.1-flash-sg`，id 或 name 命中即标。
  归一化是必须的：上游目录里 id 带 realm 前缀（`cn:deepseek-v4.1-flash`）、
  name 带厂商前缀（`CN:Deepseek-V4.1-Flash`），直接比对一条都命中不了。
  `deepseek-v4-flash`（v4，不是 v4.1）、`glm`、`auto` 一律不标。

### 测试

* 新增 `TestAppJSModel1017Badge`：8 条正反用例（含空对象）+ 归一化脏输入
  （`'  CN: Deepseek V4.1 Flash '` → `deepseek-v4.1-flash`）+ 纯谓词断言。
  全量 **749 通过 / 0 失败**（panel 44 → 45）。

## v1.28.0

**本版 = 第十六份审查报告（BUG-REVIEW-2026-10-20.md，16 条）的落地修复。
逐条复核：14 条为真、2 条误报（#5、#9）。其中 #4 / #10 / #11 / #13 直接指向我最近两版的改动。**

### 高优先级

* **#1 tool 结果重排有缺口：插入物在结果之前时不重排** —— `repackToolResultBlocks` 里
  `if len(results) == 0 { break }` 让「assistant(tool_calls) → developer/system 通知 →
  tool(结果)」这种形态一条都不挪：结果集为空就退出，插入物留在原位，出站载荷仍是
  assistant → system → tool，上游判 **11148（tool_call_sequence_broken）**，客户端每次
  重放同一条历史都失败、换号无效。
  改成「中间消息一律先缓冲」，只在**确实一条结果都没有**时保持原序（零回归）。
  新增两条子用例：`结果未到就先插入的非 tool 消息也要后移`（修复前必挂）、
  `一条结果都没有时保持原序`。【复核】真。

### 中优先级

* **#2「一键完成全部」对每个账号放大 38~57 次任务列表请求** —— 19 个动作各调一次
  `effectiveTaskCode`（内部先 `taskByCode` 1 次、再 `ListTasks` 1 次），主流程又
  `taskByCode` 一次。新增 `loadTaskMap`（默认口径 + mp 合并去重，**每账号一次**）、
  `taskMapByCode`、`effectiveTaskCodeIn`（纯函数），`runAutoAll` 改为一次拉齐后查本地
  map；拉取失败时自动退回逐次查询（行为与旧版一致，只是慢）。【复核】真。
* **#3 `cmd/credit` 的余额口径与网关分叉** —— 它自带一份 `packageRemainUsed` 副本，
  缺 `used > size` 钳制与 `remain = size - used` 反算（v1.27.8 我只修了 upstream 那份）
  → 上游脏数据时 CLI 输出「剩余 50 / 已用 150 / 面额 100」。按 upstream 逐行对齐补齐。
  【复核】真。
* **#4 重复 UID 的告警文案与实际行为相反** —— v1.27.9 我只把日志改成「保留 prev，
  丢弃 f」，但代码仍把两条都 `append`，而 `pool.upsertLocked` 是"后写覆盖" →
  实际保留的是 **f**，日志在说谎。
  改成**真去重**：保留先出现的文件（`files` 已排序，结果确定），日志如实说明丢弃了谁。
  同步更新 `TestLoadDirDuplicateUIDWarning`（它原本断言"两条都返回"）。【复核】真。
* **#6 Android 壳：自愈退避被误判成「系统冻结」** —— `lastTickAt` 在自愈前已更新，
  而 `selfHeal` 里的 `sleep(backoffMs(n))` 退避到 ≥32s（第 5 次起）后，下一轮
  `now-lastTickAt > 3*TICK_MS` 成立 → `freezes++` 并打「系统冻了我 N 秒」，
  把「自己在退避」误报成「被系统冻结」。自愈（进程退出 / 僵死两处）返回后复位心跳基准。
  【复核】真。
* **#7 `ensureConfig`：配置里没有 `api_key` 键时不会补** —— v1.27.8 我只处理了
  「键存在但值是占位/空」，`!m.find()` 时直接 `return`。用户手改删掉该键（`listen` 仍是
  `:7863`）→ 网关 `checkListenKey` 判「非回环 + 空密钥」`log.Fatalf` 退出，看门狗无限重拉，
  界面永远「启动中」。改成在最后一个 `}` 前插入该键（其余内容一个字不动）。【复核】真。
* **#8 积分构成页排序比较器 O(n²·log n)** —— 比较器内部对每个候选重跑 `pkBySource`
  （每次遍历全部账号的全部包），账号 20+ / 包 100+ 时手机打开「积分构成」明显卡顿。
  先建一次「来源 → 最大面额」索引再排序。【复核】真。

### 低优先级

* **#10 全冷却兜底日志的节流标记永不复位** —— v1.27.9 我加的 `lastFallbackLog` 只在
  账号变化时更新，账号恢复后再次进入兜底就不再打日志。新增 `resetFallbackLog`，
  在 `NoteSuccess` 与 `ReenableIfCredits`（解冻 = 恢复）里清标记。【复核】真。
* **#11 `schoolVouchers` 的并发闸门失效** —— v1.27.9 我修了 `packages` 与
  `runQueueItems`，**这是第三处**漏改。同样把 `sem <- struct{}{}` 提到 `go func` 之前。
  【复核】真。
* **#12 `enterpriseResourceCtx` 的 ctx 只作用于重试间隔** —— `retryBillingTransientCtx`
  能被打断，但单次 `billingJSON` 用的是无 ctx 的 `http.NewRequest` + client 120s 超时，
  SIGTERM 时最坏仍等满一次请求，挤压 `run.sh` 的 8s 停机预算。
  新增 `billingJSONCtx` / `billingMeterJSONCtx`（`http.NewRequestWithContext`），
  并把 `enterpriseResourceCtx` / `UserResourceDetailedWithExpiryCtx` / `DailyCheckinCtx`
  三处接上。【复核】真。
* **#13 注释与函数错位** —— v1.27.8 我把 `IsAvailableForModel` 插在
  `AvailableUIDsForRealm` 的文档注释与函数之间，godoc 会读成「IsAvailableForModel 按 realm
  过滤」。注释归位，两个函数各写各的。【复核】真。
* **#14 前端死代码** —— `+ (s.in_flight ? '' : '')` 两个分支都返回空串，删掉。【复核】真。
* **#15 Android 壳：只重写了废弃的 `onReceivedError`** —— 旧签名在部分 ROM/WebView 上对
  **子资源**失败也回调 → `pageHadError=true` → `panelLoaded=false` → tick 反复自动重载
  面板（界面自己闪）。新增 `onReceivedError(WebView, WebResourceRequest, WebResourceError)`
  并只在 `req.isForMainFrame()` 时置标记；旧签名保留给 API < 23（新回调不触发）。
  【复核】真。
* **#16 `watchdog.sh` 自愈后未复位外部实例提示标记** —— 「进程在但不通 → 杀掉重拉」分支
  里 `fail=0` 但 `noted` 不复位，之后切回本进程实例不再提示「已恢复正常」。补 `noted=0`。
  【复核】真。

### 误报（未改，附理由）

* **#5「WAF 分支：请求日志状态码与真实响应码不一致」** —— 报告称日志记 403、客户端收 503。
  实际 `status` 在轮转循环内是**循环局部变量**（`rc, status, respBody, terr := …`），
  而末端 `status := http.StatusServiceUnavailable` 是**另一个变量**：末端
  `writeOpenAIErrorFull(w, status, …)` 之后紧跟 `st.status = status`，写的就是实际发出的
  503。日志与客户端一致，不存在错位。
* **#9「到期卡片『检查』按钮可能永久卡死」** —— `expFetching = false` 位于 `try/catch`
  **之后**、函数末尾：`renderExpiry(d)` 抛的异常会被 `catch` 接住，控制流继续走到那行，
  标志不会卡死。这条与之前某份报告的第 3 条是同一个误判，结论不变。

### 测试

`upstream 213 / server 92 / pool 186 / panel 44 / session 20 / redisstore 6 / reqlog 7 /
auth 28 / usage 14 / scheduler 65 / cmd-server 52`，**727 通过 0 失败**；`gofmt -l` 为 0。

新增 2 条子用例（#1），更新 1 条旧断言（#4：`LoadDir` 现在真去重）。

## v1.27.9

**本版 = 第十五份审查报告（CODE-REVIEW-2026-10-20.md，12 条）的落地修复。
逐条复核：12 条全部为真、0 误报。其中 BUG-01 是我 v1.27.6 的性能优化引入的回归，
BUG-04 / BUG-06 / BUG-09 是「同一类门控/写法只改了一处」的老毛病。**

### 严重

* **BUG-01 凭证文件可能被并发写坏，重启后账号静默消失** —— `ReplaceAtomic` 用**固定**
  临时名 `path+".tmp"`，而 v1.27.6 我把 `SaveAtomic` 的磁盘 I/O 挪出 `a.mu`（性能修复）
  之后，同一账号的并发落盘不再有串行化：A 截断并写完后、B 截断只写了一半，此时 A 的
  `rename` 会把**半截内容**换成正式文件（长度正常、JSON 已坏）→ 下次启动 `LoadDir`
  `Parse` 失败后静默跳过，面板上少一个号且日志无任何提示。
  改成唯一临时名 `path.tmp.<pid>.<seq>`（原子序号）：rename 依然原子，最后一次完整内容胜出，
  不可能交错。【复核】真，且是我上一版引入的回归。
* **BUG-02 构建脚本注入的版本号永远是 `dev`** —— 服务端重编 先 `cd` 到 panel 子目录，
  再用 `dirname "$0"` 找 `VERSION` —— 按文档的 `bash rebuild.sh`（相对路径）执行时
  `dirname` 就是 `.`，指向 panel 目录，`VERSION` 打不开 → 兜底成 `dev` →
  `-X main.appVersion=dev`，面板 `/status` 的 version 恒为 dev。
  改成在 `cd` 之前算 `SELF_DIR="$(cd "$(dirname "$0")" && pwd)"`，并加一条找不到时的告警。
  实测：`VER=1.27.8`（修复前是 `dev`）。【复核】真。
* **BUG-03 `credit.sh` / `signin.sh` 指向不存在的二进制** —— 服务端重编把产物写到
  安装前缀下的 `lib/workbuddy2api/{server,signin,login,credit,trial}`，而 `credit.sh`
  执行仓库内的 `./credit`（不存在）；`signin.sh` 现场 `go build`，但 `go` 不在 `PATH`
  里，`set -e` 下直接退出。
  两个脚本都改成「先找当前目录（Docker 镜像里的形态）→ 再找安装前缀下的 lib 目录」，
  都找不到才报错；`signin.sh` 的 `go build` 兜底路径补上 `PATH`。
  实测：`bash credit.sh -json` 正常输出 JSON、`bash signin.sh /tmp/x` 正常打印
  `no auth files`。【复核】真。
* **BUG-04「一键完成全部任务」缺国际版门控** —— v1.27.8 我给 `accountTaskAuto`（单任务）
  加了 `IsGlobal()` 门控，**`accountTaskAutoAll` 漏了**：对 global 号点「一键完成全部」
  会跑满 19 个动作、每个打一次上游全是 403，还长期占着 per-account 锁。
  补同一段门控（与 `accountTasks` 同口径）。【复核】真。

### 中等

* **BUG-05 `taskDone` 漏判「已完成未领」** —— 上游解析侧早已把「进度达标」与
  `accept_status=completed` 统一成 `Claimable`，而 `taskDone` 仍自己判
  `Target>0 && Current>=Target`：一次性任务（`target=0`、完成状态只在 accept_status 上）
  已达标未领时被判"没做完" → 整条动作链重跑（`expert_5` 是 5 次真实对话 + 5 组召唤事件）。
  改成 `t.Claimed || t.Claimable`（已确认全仓只有一处构造 `Task`，必带 Claimable）。
  【复核】真。
* **BUG-06 单任务入口查跳过名单用固定任务码** —— 跳过名单的 key 是 `uid|实际任务码`，
  `runAutoAll` 与队列路径都用 `effectiveTaskCode`，只有 `accountTaskAuto` 在算出
  `effCode` **之前**用 `act.TaskCode` 查了一次 → 按域换码的任务（`WorkBuddy_Valorant`）
  永远命中不了，"做不了"的任务照样白跑一遍。
  把 `effCode` 提前到 `skipBlocked` 之前（顺带避免"拿着账号锁打上游"）。【复核】真。
* **BUG-07 会话分配慢路径持会话写锁扫全池** —— 慢路径在 `r.mu.Lock()` 内部调用
  `usable()`（→ pool RLock）和 `availableSlice(model)`（全池扫描 + 排序），
  于是所有其他会话的命中 / `Bind` / `Unbind`（handler 每请求一次）都要排队；
  而 `pool.Flush`（每 5s 持池写锁做磁盘 IO）一拿住池锁，整张会话表就跟着被堵在磁盘 IO 后面
  —— 表现为面板「偶发整秒卡顿」。
  改成**锁外取可用集合**、锁内只读本地 `avail` map。【复核】真。
* **BUG-08 抢在途名额失败仍记为「本轮已试」** —— `tried[uid]=true` / `st.uid` / `st.nick`
  写在 `Acquire` **之前**：抢失败时该号既没被使用、又被排除出本轮后续轮转（可用号被浪费），
  流水行还会把这次请求记到没服务成功的号头上。三行移到 `Acquire` 成功之后。【复核】真。

### 轻微

* **BUG-09 信号量在 goroutine 内部获取** —— `packages` 与 `runQueueItems` 仍是
  "先起 N 个 goroutine、N-3 个阻塞在 sem 上"（`syncNicknames` 在 v1.27.8 已修过）。
  两处都改成**先抢槽再起 goroutine**。【复核】真。
* **BUG-10 全池冷却兜底每次选号都打一条 WARN** —— 这是**每请求**路径，整池软冷却时
  几秒就能刷满面板 500 行环形缓冲，把任务/错误日志全挤掉。
  改成只在「兜底账号变了」时打印（`p.mu` 已由调用方持有，字段读写安全）。【复核】真。
* **BUG-11 权威余额写入不清扣费余数** —— `SetCredits` / `SetCreditsDetailed` /
  `ReenableIfCredits` 只覆盖 `credits`，`creditFrac`（内插扣费的不足 1 分余数）仍留着，
  后续 `NoteModelCost` 从旧余数继续累加 → `credits` 与真实余额长期差不到 1 分，
  `credit_floor` 触底判定略早/略晚。三处都补 `e.creditFrac = 0`。【复核】真。
* **BUG-12 `LoadDir` 重复 UID 告警直读昵称、且看不出保留谁** —— 改用
  `NicknameValue()`，并把日志改成「保留 X，丢弃 Y」，事后可追溯。【复核】真。

### 测试

`upstream 213 / server 91（+1 skip）/ pool 186 / panel 44 / session 20 / redisstore 6 /
reqlog 7 / auth 28 / usage 14 / scheduler 65 / cmd-server 52`，
**726 通过 + 1 跳过（`TestModelsEndpoint`：上游目录不可达，v1.27.8 起按设计跳过）+ 0 失败**；
`gofmt -l` 为 0。

实测验证：`VER=1.27.8`（BUG-02 修复前为 `dev`）、`bash credit.sh -json` 正常输出、
`bash signin.sh` 正常定位到安装前缀下的 `signin`。

## v1.27.8

**本版 = 第十四份审查报告（REVIEW-BUGS.md，13 条）的落地修复。逐条复核：
12 条为真、1 条（BUG-12）机制不成立。其中 BUG-08 是我上一版（v1.27.6）修复的漏洞。**

### P0

* **BUG-01 国际版（global）账号在面板仍显示「签到」「任务」，点了必然报错** ——
  调度器侧一直有 D4 门控（`if a.IsGlobal() { continue }`），但面板的单号入口
  （`accountCheckin` / `accountTasks` / `accountTaskAuto`）只判了 `IsEnterprise`，
  前端按钮也只看 `s.enterprise`。于是 global 号点签到 → 上游 404、点任务 → 403，
  toast 里一串上游错误，看起来像网关坏了。
  后端三处补 `IsGlobal()` 门控（签到退化为「只刷新额度」并带 `checkin_skipped`），
  前端按 `s.realm === 'global'` 一并隐藏签到/任务按钮（余额按钮保留）。
  【复核】真。
* **BUG-02 快过期分桶用 `CycleEndTime`，与 `CreditPackages` 的 `DeductionEndTime` 冲突** ——
  `UserResourceDetailedWithExpiryCtx` 的 Accounts 结构**根本没有 `DeductionEndTime` 字段**，
  `earliestAt`/`expiring` 全由 `CycleEndTime` 决定；而 `CreditPackages` 的注释明确写着
  「`DeductionEndTime` 才是真失效时刻，`CycleEndTime` 只是周期边界」。
  结果：真快失效的包拿不到 ×3 加权（到期作废），周期重置点近的包反而被优先消耗。
  结构体补 `DeductionEndTime`/`ExpiredTime`/`PackageEndTime`，解析按
  `DeductionEndTime > ExpiredTime > PackageEndTime > CycleEndTime` 兜底，两条链路统一。
  【复核】真。
* **BUG-03 APK：已有 config.json 时不检查占位 api_key，网关起不来且看门狗无限重拉** ——
  `ensureConfig` 见文件非空就早退。若首次生成被打断、或用户手改留下 `CHANGE_ME`/`test_key`/空串，
  网关的 `checkListenKey` 直接 `log.Fatalf`（rc=1），看门狗按退避无限重拉也永远起不来，
  界面只有「启动中」。
  改成：文件存在时解析出 `api_key`，**仅当它仍是占位/空**才原地替换（其它配置一个字不动），
  并写一条 app.log。【复核】真。
* **BUG-04 APK：`injected` 先置真再注入，失败后永不重试 → 面板永久 401** ——
  `if (!injected) { injected = true; injectKey(); }`：读不到 key（首次启动 `ensureConfig`
  还没落盘 / 文件被清）时只弹一次 toast，此后 `onPageFinished` 不再注入，
  所有 `/panel/api/*` 一直 401，只能手点「重载面板」再赌一次同样的时序。
  改成**成功才置位**（`onReceiveValue` 里 `ok` 分支），失败分支保持 false 以便下次重试。
  【复核】真。

### P1

* **BUG-05 定时余额刷新丢掉了 ctx** —— 定时分支调 `RunBalanceRefreshNow()`（内部
  `context.Background()`），而我 v1.27.6 刚加的 `RunBalanceRefreshNowCtx(ctx)` 没人用。
  SIGTERM 后若正赶上一轮刷新，`sem` 抢占与账号间请求都不被打断（最多 46×30s），
  把最后一次 `Flush` 挤进强杀窗口。改成调 Ctx 版本。【复核】真（又是我"只接了一半"）。
* **BUG-06 面板「全部接受」：mp 任务不分片、成功后无条件白睡 1.05s** ——
  Web 侧按 20 条分片，mp 侧一次全量提交（任务变多时上游可能整批拒收），
  且成功后无论后面还有没有事都 `sleepAB(1.05s)`。改成与 Web 分支对齐：
  分片 + 只有还有下一批才节流。【复核】真。
* **BUG-07 夜猫子对话：不可取消的 `time.Sleep(4s)`，且最后一轮白等** ——
  每轮结束固定睡 4s（最后一轮也睡 → 3 次对话固定多耗 4s），且不可取消
  （`RunNightChats` 无 ctx）。新增 `RunNightChatsCtx`，最后一轮不睡、等待可被 ctx 打断；
  scheduler 改调 Ctx 版本。【复核】真。
* **BUG-08 `NoteModelCost` 在余额不足时把扣费余数吞掉** —— **我 v1.27.6 的修复有漏洞**：
  `credits=1` 而本次消费 `3.5` 时，先按未钳制的 `d=3` 扣了余数、再把 `d` 钳成 1 扣余额 ——
  另外 2 分**既没扣余额也没留在余数里**，插值余额凭空高估 2 分 → `credit_floor` 延后触发，
  正是保底要防的"打穿"。
  改成 `d > e.credits` 时余数清零、只扣现有余额（欠的部分已无从抵扣）。【复核】真。
* **BUG-09 服务端重编 编译失败仍以 0 退出** —— 循环里只打印 FAIL 就继续，末尾没有 exit，
  接在 CI/发版流水线里就是"构建失败但流水线绿"。加 `rc` 累计 + 末尾 `exit "$rc"`。【复核】真。

### P2

* **BUG-10 桌面事件 `X-Request-ID` 同微秒可能重复** —— `deriveID(a,"req")` 对同账号恒定，
  后缀只有 `UnixNano()%1e6`（6 位微秒尾数），同账号同微秒两次上报会撞 ID。
  加进程内 `atomic.Uint64` 序号。【复核】真。
* **BUG-11 `syncNicknames` 为每个账号起 goroutine，sem 在 goroutine 内抢** ——
  46 个号 = 46 个 goroutine、43 个阻塞在 `sem` 上，"并发上限"形同虚设。
  改成派发循环里先抢信号量再起 goroutine。【复核】真。

### 误报（未按报告改，附理由）

* **BUG-12 三个脚本 shebang 指向不存在的解释器** —— 机制不成立：脚本所在卷是 **noexec**
  挂载、文件也没有 +x，`./signin.sh` 在读到 shebang 之前就 `Permission denied`。
  所谓 `bad interpreter` **根本走不到**。
  而且这三个脚本是 **Docker 镜像里要用的**（`COPY login.sh signin.sh credit.sh /app/` +
  `chmod 755`，镜像内 `apk add bash`），把 shebang 改成 Android 绝对路径会**直接破坏容器部署**。
  处理：shebang 统一成可移植的 `#!/usr/bin/env bash`（原 `signin.sh` 是 `#!/bin/bash`），
  并在三个文件头加一行使用说明（容器内 `./x.sh`；无法直接执行时 `bash x.sh`）。

### 附带：把一条依赖外网的 flaky 测试修成"不通就跳过"

`TestModelsEndpoint` 之前用 `upstream.New()` 真打外网（`/v1/models` 是**纯动态、无静态兜底**
的目录），网络抖动时会卡满 10s 超时再变红 —— 我这轮就撞到一次（10.01s FAIL，重跑 0.65s 通过）。
改成「拿不到目录就 `t.Skip` 并说明是环境问题」，不再伪装成回归。

### 测试

`upstream 213 / server 92 / pool 186 / panel 44 / session 20 / redisstore 6 / reqlog 7 /
auth 28 / usage 14 / scheduler 65 / cmd-server 52`，**727 通过 0 失败**；`gofmt -l` 为 0。

## v1.27.7

**本版 = 第十三份审查报告（17 条）的落地修复。逐条复核：17 条全部为真、0 误报。
#1 是上一版（v1.27.6）我自己引入的；另外顺手修了一个更严重的问题 ——
14 个前端测试**一直在静默跳过**，这类 bug 就是这么漏出去的。**

### P0

* **1 前端「运行日志」空列表时抛 ReferenceError** —— `renderRequestTable()` 里引用 `reqErr`，
  但它只是 `loadLogs` 的局部变量（我上一版为修 #7 引入的形参）。空列表（归档关闭 / 无请求 /
  筛选无命中，**最常见场景**）时直接 `ReferenceError`，`tb.innerHTML` 不清空、`reqCount` 不更新，
  异常冒泡到 catch 后页面显示「日志读取失败：reqErr is not defined」。
  改成模块级 `reqErrText`（`loadLogs` 赋值、`renderRequestTable` 读取），去掉那个形参。
  【复核】真，且是我上一版引入的。
* **2 客户端断连被记成 503 / http_error** —— 断连分支设了 `OutcomeInterrupted` 后 `break`，
  却直接落进末端错误路径：既向已断开的连接写一次 503 JSON，又把 `OutcomeInterrupted`
  覆盖成 `OutcomeHTTPError`、`st.status` 改成 503 —— 流水行与 reqlog 把「用户主动取消」
  记成「服务端 503」，中断率统计与排障全部失真。
  在末端写响应前加 `if r.Context().Err() != nil { 保留 Interrupted; return }`
  （兜住所有 break 出口，含 `rotateBackoff` 判定的那处）。【复核】真。
* **3 非流式「上游中途断流」分支永远不可达** —— `errUpstreamRead` 只在 `StreamHint` 里包装，
  `Aggregate` 从不包装；于是 `IsUpstreamReadError(err)` 恒假，非流式断流一律落到
  `upstream_parse` 502，错误码与流式路径不一致。`Aggregate` 读循环里包装该错误。
  【复核】真（这条也是我上一版加分支时没配套）。
* **4 安卓壳杀进程只发 SIGTERM，无强杀兜底** —— `killProc()` 只 `destroy()`。Go 侧若卡在
  优雅停机（在途 SSE 排空 / 锁竞争）就会留下一个**占着 7863 的旧进程**：新进程 bind 失败
  立刻退出，看门狗反复自愈也救不回来，只有系统杀掉 App 才恢复。
  `killProc` 后起 3s 延时强杀线程（API 26+ 用 `destroyForcibly`，更低版本退回 `destroy`），
  `restartGateway` 的 8s 等待窗口结束时再补一次。【复核】真。

### P1

* **5 任务队列执行时无锁遍历 `q.items`** —— `for i := range q.items` 读 slice header 未持锁，
  与 `queueMarkAt` 的元素写、以及下一轮 `startGrowthQueue` 对 `q.items` 的整体替换构成
  数据竞争。改成遍历**入参快照**，并给按下标写入加 `seq` 守卫（队列已被新一轮替换时丢弃）。
  【复核】真。
* **6 一键完成里 mp 任务不做异步计分等待** —— 非 mp 走 `taskByCodeWaiting`（4×3s 轮询等
  上游异步计分），mp 只读一次；上游计分延迟 3~8s，于是 mp 任务在「一键完成」里几乎总是
  `claimable=false`、奖励不自动领，而单任务入口能领到。抽出
  `taskByCodeWaitingWith`，新增 `taskByCodeWaitingMP` 复用同一套轮询。【复核】真。
* **7 清理孤儿 tool_call 后可能留下 `content:null` 的空 assistant** —— 整批 `tool_calls`
  被裁掉时只 `delete(msg,"tool_calls")`，消息可能变成 `{"role":"assistant","content":null}`，
  这类空 assistant 在部分上游被判参数非法，而清理本身就是为了让请求能过。
  改为把 null/缺失的 `content` 补成空串。
  （**没有删整条消息**：那会改变对话结构、可能变成连续两条 user；既有测试也明确断言
  「assistant 保留」。报告给了两个选项，这里取更保守的那个。）【复核】真。
* **8 `run.sh stop` 无论是否杀成功都删 pid 文件** —— `kill -9` 之后进程仍可能活着
  （僵尸/无权限），`rm -f "$PIDF"` 照样执行，之后 `status/stop` 再也定位不到它。
  改成只有 `kill -0` 失败（确认已退出）才删，否则保留并提示。【复核】真。
* **9 `run.sh restart` 用相对路径递归调用自身** —— `bash "$0" stop`，从别的目录执行时
  找不到脚本，restart 静默只跑一半。开头算 `SELF` 绝对路径，restart 改用 `$SELF`。
  【复核】真。

### P2

* **10 `doJSON` 在 HTTP 200 上无法识别 11102/11115/11135** —— 这三类判定都带 400/404/413
  状态门槛，而 doJSON 拿到的常是 200 + 业务 code → 全部退化成 `ErrClient`（上一版 B8 的修复
  实际只有 14018/11101 受益）。新增 `businessCodeStatus()` 合成**语义状态码**只用于分类，
  `Error.Status` 仍报真实 HTTP 状态（避免影响调用方按 Status 的分支）。【复核】真。
* **11 `ChatStreamContext` 用 `panic` 做不可达兜底** —— HTTP 路径有 net/http recover，但
  `RunNightChats` / `runModelChat` 这些后台 goroutine 没有 → 一次 panic 打死整个网关。
  改成返回错误。【复核】真。
* **12 面板导入的 32MB 上限与 multipart 解析撞边界** —— 外层 `MaxBytesReader` 是 32MB，
  而 multipart 有 boundary 与头开销，一个正好 32MB 的导出文件会在 `ParseMultipartForm`
  处被截断，报 `unexpected EOF`（语法错误而非「文件太大」）。阈值留 1MB 余量。
  【复核】真。
* **13 会话粘性每条请求做两次全池扫描 + 排序** —— 快路径命中也要先 `availableSet(model)`
  （池 RLock + 全池遍历 + 排序），慢路径再来一次。新增 `pool.IsAvailableForModel(uid, model)`
  与 `session.Config.IsAvailableForModel`，快路径改单点校验（O(1)），慢路径才建全集。
  【复核】真。
* **14 `cost_explore_interval` 负值钳 0 后未回写字符串** —— 与 `expiring_soon` 的处理不一致：
  配置里仍留 `"-5m"`，面板保存后写盘还是负值、重启再钳一次。补回写 `"0"`。【复核】真。
* **15 `WriteDefault` 落盘缺 `Sync`** —— 这是 O_EXCL 生成的「唯一一份密钥」，掉电/强杀时
  可能留下 0 字节或半截 config.json，下次启动 `Load` 报 parse config 且密钥无处可寻。
  `Write` 后补 `Sync()`。【复核】真。
* **16 面板 `models` 与 `mdTier` 开关参数无效** —— `loadModels(true)` 而 `loadModels()` 没有
  形参。面板 models 端点每次直连上游、没有客户端缓存，`force` 无意义 —— 删掉实参并注明。
  【复核】真。
* **17 `taskAcceptAll` 失败批次不节流** —— 成功批次间 `sleepAB(1.05s)`，失败分支 `continue`
  直接跳下一批，可对上游连发多次 accept（与「防风控」意图相反）。改成无论成败都在
  「还有下一批」时等。【复核】真。

### 附带修复：14 个前端测试长期静默跳过

`nodeBin()` 探针发现 node 不可直接 exec 就 `t.Skip` —— 而在禁止直接 exec 的环境里
**所有** JS 测试从来没跑过（`TestAppJSSyntax` / `TestAppJSTopLevelSmoke` /
`TestAppJSRequestLogFormatting` 等 14 个）。v1.27.6 引入的 #1 就是这么漏出去的。

- 新增 `nodeCmd()`：必要时自动改走 linker 代跑；17 处调用点统一。
- 钉 `TZ=Asia/Shanghai`（面板按浏览器本地时区渲染，不钉的话 epoch 断言随宿主时区漂 8 小时）。
- 新增 `TestRenderRequestTableWithEmptyEntries`：显式调 `renderRequestTable()`（空列表 +
  有错误文案两种），顶层 smoke 抓不到这类「函数被别处调用才炸」的问题。

结果：panel 从「28 通过 + 14 跳过」变成 **44 通过 + 0 跳过**。

### 测试

`upstream 213 / server 92 / pool 186 / panel 44 / session 20 / redisstore 6 / reqlog 7 /
auth 28 / usage 14 / scheduler 65 / cmd-server 52`，**727 通过 0 失败 0 跳过**；`gofmt -l` 为 0。

## v1.27.6

**本版 = 第十二份审查报告（13 条）的落地修复。逐条对当前代码复核：13 条全部为真、0 误报。
其中 #3/#4/#5/#6/#9 与本会话前几轮改动同源 —— 我把机制加了一半。**

### P1

* **1 非流式请求把上游超时误报成 502 `upstream_parse`** —— 客户端发 `stream:false` 时网关
  内部仍强制 `stream:true` 打上游、再用 `Aggregate` 读完；上游卡住被空闲看门狗 cancel 或
  首字节超时时拿到的是 `context canceled` / `i/o timeout`，而这里直接回 502
  `upstream_parse` —— 既不叫 `upstream_timeout`，也没走「超时不换号、不罚号」的止损
  （那套只写在流式/传输层分支）。补 `isUpstreamTimeout` 判定 → 走末端统一映射
  （503 `upstream_timeout`）；顺带把 `IsUpstreamReadError` 归到 502 `stream_error`，
  与流式路径一致。【复核】真。
* **2 usage.json 落盘没有 bind mount 兜底** —— `flush()` 用裸 `WriteFile`+`Rename`，
  而 pool/auth/config 都处理了「单文件 bind mount 上 rename 恒 EBUSY」，usage 一直漏着。
  用 `-v ./data/usage.json:...` 部署时每 30 秒落盘都失败，用量只活在内存、重启即清零。
  改用 `auth.ReplaceAtomic`。【复核】真。
* **3 登录：UID 非法分支不清理 state** —— v1.27.5 我修了 `acct.UID == ""` 分支（视作终态），
  但**紧挨着的 `!validUID(acct.UID)` 分支漏了**：同样在 `auth/token` 已成功之后，
  同样复位 `consumed`，前端 3 秒一次空转到 15 分钟 TTL。改成同构终态处理。
  【复核】真（我上一轮只修了一半）。
* **4 套餐聚合 `used > size` 时 remain 不回算** —— `if size >= used { remain = size - used }`
  只在 size 足够时回算，上游对账延迟给出 `CycleCapacityUsed > CycleCapacitySize` 时
  remain 保持旧值 → `remain+used > size`，面板出现「剩余 50 / 已用 150 / 面额 100」这种
  自相矛盾的行，`credit_floor` 与选号权重也跟着高估余额。改成先把 used 钳到 size、
  再由 used 反算 remain（恒等式成立）。【复核】真。
* **5 `expiresIn` 先乘后判导致溢出** —— `time.Duration(tok.ExpiresIn)*time.Second < 上限`
  是"乘完再判"，`ExpiresIn > 9.22e9`（约 292 年）时乘法 int64 溢出成负数 → 负数恒小于
  上限 → 校验通过 → `ExpiresAt` 落在过去 → `NeedsRefresh` 恒真 → **每个 chat 请求前都先打
  一次 refresh**，把 refresh 端点打爆，还可能触发 12153 三振禁用。
  改成先按秒比较再乘；`login.go` 侧原本连上限都没有，一并补上（10 年同口径）。
  【复核】真。

### P2

* **6 归档关闭时也在累加 `dropped_writes`** —— `enqueue` 里 `if !w.enabled() { dropped.Add(1) }`，
  而归档配置上没开时 `enabled()` 恒假 → **每条请求都算一次丢弃**；`stats()` 又在
  `if !Enabled { return }` 之前写 `DroppedWrites`。面板显示"JSONL 归档已关闭"而指标一直涨，
  接监控的人会以为归档在丢数据。改成区分 `configured()`（没开 = 不计数）与
  `closed`（停机窗口 = 计数），并把 `DroppedWrites` 移到启用判断之后。【复核】真。
* **7 请求记录接口失败被吞成「空表」** —— `api('request_logs?…').catch(() => ({entries: []}))`
  把 500/超时/密钥失效静默换成空数组，表格显示「暂无请求记录」、计数 0 条。
  改成收集错误并透出：空表文案变「请求记录读取失败：<msg>」。【复核】真。
* **8 模型列表顺序每次刷新随机** —— `fetchV3Models` 直接 `for _, mi := range byID`（map 迭代序
  随机），于是 `/v1/models` 与面板「模型与档位」每 10 分钟缓存过期就重排一次，
  `mergeModelInfos` 承诺的「输出顺序 = primary 原序在前」不成立。改成按 id 排序后输出。
  【复核】真。
* **9 `monitorBody` 在禁用空闲监控时丢 `cancel`** —— `if idle <= 0 { return rc }` 把
  `ChatStreamContext` 派生 ctx 的 cancel 直接丢掉，reqCtx 只能等父 ctx 结束才释放
  （长连接场景每请求留一个 ctx 节点，`go vet` 的 lostcancel 也会报）。
  改成包一层 `cancelOnCloseBody`（Close 时 cancel）。
  【复核】真。同步更新了断言"返回原对象"的旧测试 —— 新契约是"不启动监控 + Close 释放 cancel"。
* **10 跳过名单保存失败被静默吞掉** —— `_ = os.MkdirAll(...)`、`_ = os.Rename(...)` 全吞错，
  目录不可写/磁盘满/EBUSY 时「反复无效 → 跳过 7 天」只留内存，重启后名单回退，
  被判"做不了"的任务又被重新执行（每次都是真实上游调用）。
  改用 `auth.ReplaceAtomic` + 失败打 WARN。【复核】真。
* **11 锁外直读 `a.Nickname` 与 `SetNickname` 数据竞争** —— `auth` 包为此专门加了
  `NicknameValue()`（注释写明"这是真实数据竞争"），但 upstream（日志/请求体）与
  panel（队列行/诊断）共 13 处仍直读字段。全部改为 `NicknameValue()`，
  请求体构造处先取一次快照。顺带新增 `ExpiresAtValue()`（同类锁外读）。【复核】真。
* **12 活跃上报的 conversation id 同毫秒撞车** —— `fmt.Sprintf("wb2api-%d", time.Now().UnixMilli())`
  在逐号循环里，同毫秒处理 2 个以上账号就拿到同一个 conversation id；上游按 conversation
  聚合活跃事件，重复 id 可能被去重 → 「报了 N 个号，连登只涨了一部分」。拼上 `logfmt.UID8`。
  【复核】真。
* **13 `SaveAtomic` 持锁做磁盘 I/O** —— 全程 `a.mu.Lock()` 内做 ReadFile + Marshal + 写文件 +
  rename，而 `pool.pick` 持池写锁调用 `e.a.Realm()`（要 `a.mu.RLock`）→ 一次 token 落盘就把
  全池选号堵住；22:00 全量保活 46 个号依次落盘时 chat 出现周期性卡顿。
  改成**锁内只取快照**（`authFileSnapshot`）、`writeAuthSnapshot` 在锁外做全部 I/O。
  【复核】真。

### 测试（+4 个回归，改 1 个旧断言）

- `TestPackageRemainUsedKeepsIdentityWhenUsedExceedsSize`（#4：三种形态都断言
  `remain+used == size`，含脏数据 used>size）
- `TestRefreshTokenIgnoresOverflowingExpiresIn` + `TestRefreshTokenAppliesReasonableExpiresIn`
  （#5：9.3e9 秒必须被忽略、正常 3600 秒仍生效）
- `TestMonitorBodyDisabledWhenIdleZero` 改写（#9：不启动监控 + Close 必须调 cancel）

`upstream 213 / server 92 / pool 186 / panel 28 / session 20 / redisstore 6 / reqlog 7 /
auth 28 / usage 14 / scheduler 65 / cmd-server 52`，**711 通过 0 失败**；`gofmt -l` 为 0。

## v1.27.5

**本版 = 第十一份审查报告（18 条 + 1 条"待确认"）的落地修复。逐条对当前代码复核：
19 条全部成立，0 误报。其中 #3/#4/#5/#6/#18 与本会话前几轮的改动直接相关
（我加了机制却没在所有消费点同步）。**

### P1

* **1 `max_completion_tokens` 非整数形态被静默丢弃** —— 函数第一行就 `delete` 别名，
  之后才做类型判断：小数（1000.5）与字符串（"1000"）既没翻译也没保留 →
  上游回落自己的默认上限（长任务被截），而注释承诺"非数值别名原样透传由上游报 11101"。
  改成「能翻成正整数就翻（小数四舍五入），翻不了就保留别名交给上游判定」。
  【复核】真。
* **2 `reasoning_content` 为空串时没补齐** —— 客户端普遍会发 `reasoning_content: ""`，
  原实现走 `hasRC` 分支什么都不做，只把 `reasoning` 写成 `" "` → `reasoning_content`
  仍是空串。而本文件顶部注释明确写着「上游 len>0 不 trim：空白串过闸、**空串不过**」，
  这类请求在该账号上照样 400。改成空串也补 `" "`。
  同步更新了两个把旧行为固化的测试（它们断言的是"字段存在即可"，而非"非空"）。
  【复核】真。
* **3 签到/余额的"可取消重试"从未接线** —— v1.27.1 我加了 `retryBillingTransientCtx`，
  但三个调用点全走 `retryBillingTransient`（内部固定 `context.Background()`），
  可取消版本是死代码。新增 `DailyCheckinCtx` / `UserResourceDetailedWithExpiryCtx` /
  `enterpriseResourceCtx`，并把 **scheduler** 的签到与余额刷新（ctx 在手）接到 Ctx 版本 ——
  SIGTERM 时不再把 2s+4s 睡满，与 `srv.Shutdown(5s)` 抢时间的问题解决。
  【复核】真（这正是我上一轮"修了机制没接线"）。
* **4 占位号给"模型可服务"作证** —— v1.27.4 我加了 `needAuth` 标记，但
  `ModelBlockedForRealm` 只跳过 disabled/paused：一个永远选不到的占位号会让
  `!modelCooled` 命中并直接返回空状态 → 全池号都被模型级冷却挡住时被误报成
  "池子没号"（503 `no_healthy_account`，客户端无限重试），正确语义是
  400 `model_unavailable`（换模型才有用）。补 `|| e.needAuth`。【复核】真。
* **5 模型锁池视图把占位号算进分母** —— `routable[realm]++` 无条件统计，
  而 `Servable` 用 `healthyForModel`（排除 needAuth）→ `Locked < Total` 恒成立 →
  状态被判 `starved`（"等一下就好"），实际是 `locked`（换模型才有用）。
  两处都跳过 needAuth。【复核】真。
* **6 占位号在 /status 与面板概览里被算成"冷却中"** —— `countsDetailedForRealm`
  只有 disabled/paused/!healthy/healthy 四档，占位号落到 `cooling`。运维看到
  "有 N 个号在冷却"，真实原因是"凭证还没加载"，排查方向完全不同。占位号改计 disabled 档。
  【复核】真。
* **7「一键完成全部任务」用固定任务码** —— `runAutoAll` 全程 `act.TaskCode`，
  而单任务入口用 `effectiveTaskCode`。国际服 Valorant 在"一键完成全部"里
  `before == nil` → 记"该账号无此任务"，同一任务用单任务按钮却能跑通。
  循环内解析一次 `effCode` 并贯穿查询/回读/领奖/跳过名单门控。
  【复核】真（与 v1.27.2 修的 B6 是同一个病灶的另一半）。
* **8 登录轮询：token 成功但取 uid 失败被当成"可重试"** —— `auth/token` 成功即意味着
  上游已消费该 state；随后 `auth/account` 失败时若按可重试处理（复位 `consumed`），
  下次轮询再打 token 端点只会拿到 pending/报错，前端 `{done:false}` 一直循环到 15 分钟
  TTL，用户拿不到"重新发起"的提示。改成终态：`completed = true` + 删除会话 + 明确文案。
  【复核】真。
* **9 风控闸门头两种拼写出站** —— `h.Set("x-codebuddy-request","1")` 被 Go 规范化成
  `X-Codebuddy-Request`，而 headers.go 是 `X-CodeBuddy-Request`。统一成后者。
  【复核】真。
* **10 连登兑换日志用全量 UID** —— 全仓其它日志一律 `logfmt.Label(...)`（uid8），
  这一行直接打完整 UID。改齐。【复核】真。

### P2

* **11 `SaveAtomic` 只保留顶层未知键** —— 注释承诺"保留用户/插件手写的未知键"，
  实现却是 `doc["auth"] = map{...}` 整组替换，子对象里手写的扩展键一次 refresh 就没了。
  改成「已知键覆盖、未知键保留」的子 map 合并。【复核】真。
* **12「需重启字段」比对口径不一致** —— `prev` 是**原始文件**、`merged` 是**规范化后**
  的结构；配置文件缺省某键时规范化会补默认值，`DeepEqual(nil,"120")` 直接不等 →
  手写的最小配置（只写 listen/api_key/auth_dir）**什么都没改也会被告知需重启**。
  新增 `normalizeForCompare` 让两侧同口径。【复核】真。
* **13 非流式成功路径不看写客户端失败** —— `_, _ = w.Write(raw)` 忽略错误后无条件记
  200 success；客户端写一半断开（Agent 点停止）时流水行/reqlog/usage 全记成功。
  流式路径早有 `errClientWrite` 判定，非流式漏了。补 `OutcomeInterrupted`。
  【复核】真。
* **14 面板多处 goroutine 没有 panic 兜底** —— `syncNicknames`、`packages`、
  `tasksScanAll`、`startGrowthQueue` 扫描、`schoolVouchers` 五处由 handler 起但不是
  net/http 的 goroutine，recover 管不到 → 一次 panic 打死整个网关。逐处补 `defer recover`。
  【复核】真（上一轮修了批量端点，这五处漏了）。
* **15 面板"小时"非法项变 `null` → 后端当 0 点** —— `9, 2x` → `[9, NaN]` →
  `JSON.stringify` 变 `null` → Go `[]int` 反序列化保持零值 → 任务被悄悄排到 00:00，
  前端零提示。改成提交前校验并 `throw`（调用点在 try 内，会走 toast）。
  【复核】真。
* **16 `watchdog.sh` 单实例锁只看 `kill -0`** —— v1.27.3 我加锁时没校验命令行，
  pid 被复用就会认定"已在运行"直接 exit 0，实际没有看门狗在跑。
  补 `/proc/<pid>/cmdline` 校验（与 run.sh 的 B18 修复同口径）。【复核】真。
* **17 脚本只认嵌套形 auth 文件** —— Go 的 `auth.Parse` 同时支持嵌套形与扁平形，
  但 `task_common.py` / `probe_active.py` 写死 `d["auth"]`，手写扁平文件直接 KeyError
  中断整批任务。改成 `d.get("auth") or d`。【复核】真。
* **18 并发刷新模型页时 global 域被误报"上游未返回模型"** —— v1.27.1 我加的 in-flight
  去重对后来者返回 `nil,nil`，而 panel 把"infos 为空"一律写成"上游未返回可用模型"。
  新增 `Client.GlobalProbeInFlight()`，panel 区分"探测进行中"与"真的空"。【复核】真。

### 待确认项（已采纳）

* **19 `max_tokens <= 0` 被抬到 16** —— 报告标为"可能刻意取舍"。我判断应改：
  `0`/负值在客户端语义里常表示"用模型默认上限"，抬到 16 会把响应**静默截断**；
  而让它原样出站、由上游回 11133 更可诊断。改成只钳 `0 < v < 16`
  （Claude Code 的 1..15 探针仍被修好）。【复核】成立。

### 测试（+5 个回归）

- `TestTranslateMaxCompletionTokensKeepsAliasWhenNotTranslatable`（#1：小数四舍五入、
  字符串保留、显式 max_tokens 优先）
- `TestClampGPTMinMaxTokensLeavesZeroAndNegative`（#19）
- `TestPlaceholderDoesNotVouchForModel`（#4/#5：真号冷却 + 占位号时必须是 Blocked，
  且分母不含占位号）
- `TestSaveAtomicPreservesUnknownSubKeys`（#11：auth/account 子对象与顶层未知键都要留）
- `TestNormalizeForCompareAvoidsFalseRestartHint`（#12：最小配置零改动不误报，真改了仍报）

`upstream 210 / server 92 / pool 186 / panel 28 / session 20 / redisstore 6 / reqlog 7 /
auth 28 / usage 14 / scheduler 65 / cmd-server 52`，**708 通过 0 失败**；`gofmt -l` 为 0。

## v1.27.4

**本版 = 第十份审查报告（13 条）的落地修复。逐条对当前代码复核：13 条全部为真、0 误报。
其中 P0-1、P0-2、P1-2 与本会话前几轮的改动直接相关 —— 上一轮我只修了一半。**

### 与前几轮同源的三条（又一次"修了入口没修根"）

* **P0-1 四个批量端点的 goroutine 没有 recover** —— v1.27.2 我给 checkinAll/travelAll/
  activityAll/keepaliveAll 加了 `TryBeginTask` + `EndTask`，**只加了锁、没加 recover**
  （而 balanceAll 有）。Go 不会替非 net/http 起的 goroutine recover：任务链里全是弱类型
  解析上游响应，一次 panic 死的是整个网关进程。四个入口各补 `defer recover`
  （LIFO 下先 recover 再 EndTask）。
* **P0-2 requestId 扫描命中空 id 后重新阻塞 Read** —— v1.26.x 我修了"空 id 让偏移原地不动"
  的死循环，但搜索仍写在 `Read` 之后：推进偏移后 `continue` → 下一轮开头先阻塞 Read，
  **缓冲区里后面的合法 id 永远不看**。流恰好结束就误报"未找到"，流没结束就卡到 120s 超时。
  改成「先把缓冲里能判定的全试一遍，再决定 Read」。
* **P1-2 handler/main 取目录账号固定 `uids[0]`** —— v1.27.3 我只给 **panel** 加了
  `pickExistingAuth`，server 与 main 没同步（`/v1/models` 偶发返回空、预热静默跳过，
  日志零线索）。这版把它收敛成 `pool.PickExistingAuth` 一处实现，panel/server/main 三处共用。

### P0

* **P0-3 global_models 降级丢「窄表」名单** —— 企业端点（或某路 v3）只回 id 名单、
  `infos=nil` 时，`extractEfforts(nil)` 得空名字集 → 调用方按 `len(names)==0` 判失败并写
  5min 负缓存 → 整个 global 域在 /v1/models 与面板模型页**静默消失**，日志只有一句
  "degraded to enterprise endpoint"。抽出 `degradedCatalog()` 给两条降级分支共用
  （两路皆成功的主路径本来就有这个兜底）。【复核】真。
* **P0-4 用量图把 Invalid Date 当跨天** —— `new Date("2026-09-16T13")` 是 Invalid Date，
  `getDate()` 得 `NaN`，而 `NaN !== NaN` 恒真 → 从第 2 个点起每根柱子后都画一条日界线。
  改用已有的 `parsePointTime`（内部补 `:00:00`）并换成 `YYYYMMDD` 整数键
  （原来只比 `getDate()`，跨月 31→1 会漏画）。【复核】真。

### P1

* **P1-1 Claimable 忽略 `accept_status=completed`** —— 一次性任务常 `target=0`/`progress=null`，
  完成状态只在 accept_status 上。`Claimable: !claimed && (tgt>0 && cur>=tgt)` 让它们永远
  不可领取（面板不渲染「领取」按钮），而 autotask 各处却按 `AcceptStatus=="completed"`
  判完成 —— 两侧口径不一致。补 `done` 条件。【复核】真。
* **P1-3 空 auths + Redis 快照 → 幽灵账号** —— 快照恢复先塞「只有 UID」的占位 `auth.Auth`，
  靠 `SyncToDir` 用真实凭证覆盖；但 `SyncToDir` 扫到 0 个账号时直接 return（防清空状态），
  占位对象永久留在池里：healthy 为真 → 被 pick 选中 → `NeedsRefresh` 因 `ExpiresAt=0` 恒真 →
  `RefreshToken` 报 no refreshToken → 熔断+轮转。表现为「面板显示 20 个号、每次请求全 503，
  日志全是 no refreshToken」。
  采用报告方案 A：entry 加 `needAuth` 标记（快照恢复的占位置位、`upsertLocked` 拿到真实
  凭证后清位），`healthy()` 对占位返回 false —— 一处收敛，覆盖 pick / 可用集 / 探活 / 计数。
  【复核】真。**没用「凭证为空就判不健康」那种写法**：空凭证在其它路径（手工构造、
  刷新中）有合法含义，实测会把 28 个 pool 测试打挂，且语义上过宽。
* **P1-4 CN 侧 reasoning_effort 缺静态兜底** —— `prepareBody` 只对 global 用
  `globalEffortMap`（静态表 ∪ 远端桶），CN 只用运行时桶；该桶仅在 `FetchModels` 成功时填充，
  于是启动预热失败期间 CN 档位**完全不降级**：给 `hy3` 发 `max` 这类非法值原样出站 →
  上游 400+11101 → 网关当 `ErrBadParams` 终结请求，用户看到"模型解析参数失败"。
  新增 `cnEffortMap`（与 global 对称）并接到 `prepareBody`。【复核】真。
* **P1-5 `modelExempt()` 恒为假 / `||` 分支是死代码** —— `modelExempt` 要求
  `until/breakerUntil/degradeUntil` 三个截止**都为零**，而 `healthy()` 为假的唯一原因正是
  「其中某个仍在未来」，两者互斥 → `healthy || modelExempt` 恒等于 `healthy`。
  删掉死分支并改写注释（模型级冷却本就不影响账号级健康，注释宣称的语义已由 healthy 满足）。
  【复核】真。

### P2

* **P2-1 `UserTypeFromError` 用小写串的下标切原串** —— `i` 来自 `low`，却用它切 `body`；
  `strings.ToLower` 对非 ASCII 可能改变字节长度（如 `İ`）→ 下标错位 → 取出的"账号等级"是
  乱码 → 被 `NoteModelTierDenied` 写进 `model_tier.json`，等级闸门静默失效。
  改成在同一串（`low`）上切片。【复核】真。
* **P2-2 三处中文按字节截断** —— `cmd/signin` 的 `short()`（60B）、`panel` 的
  `truncateStr`（n B）、`scheduler/streak` 的 `compactJSON`（220B）都直接 `s[:n]`，
  中文被切成半个 UTF-8（终端乱码 / JSON 里 `\ufffd`）。统一改用 `logfmt.Truncate`。
  【复核】真。
* **P2-3 空模型列表吞掉后端说明** —— 后端在「所有模型被等级闸门 11158 隐藏」时返回
  `200 + models:[] + hidden_tier + note`，前端却写死"上游未返回模型"并 return，
  把「你这批号等级不够」误报成「上游没给目录」。改用 `d.note` / `d.hidden_tier`。
  【复核】真。

### 测试（+5 个回归，其中一条抓出了我自己新引入的 bug）

- `TestDesktopChatWithExpertFindsIDAfterEmptyIDInSameChunk`（P0-2：同一 chunk 里空 id 在前、
  合法 id 在后必须能取到）+ 对照用例 `NoValidID`（只有空/不匹配 id 时如实报错）
- `TestDegradedCatalogKeepsNarrowNames`（P0-3：窄表降级不能丢名单）
- `TestParseGrowthTasksClaimableForCompletedSingleTask`（P1-1：completed + target=0 应可领）
- `TestSnapshotPlaceholderNotRoutableUntilCredsArrive`（P1-3：占位不可选、拿到凭证后立即可选）

**P0-2 的回归测试抓到我自己写的新 bug**：`Read` 允许同时返回数据与 `io.EOF`，我第一版
在 `break` 之前没有再扫一遍，于是「id 帧和流结束一起到达」这种最常见的短流形态仍会误报
未找到（该测试在 5 次连跑里挂了 2 次）。已改成退出前补扫一次。

`upstream 208 / pool 185 / server 92 / panel 28 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 51`，**703 通过 0 失败**；`gofmt -l` 为 0。

## v1.27.3

**本版 = 第九份审查报告（20 条）的落地修复。主人问「怎么感觉这些 bug 之前修过」——
我把 20 条逐条拿当前代码核对，并标出与本会话前几轮的渊源：19 条为真、1 条机制误报。
其中 3 条确实与之前修过的病灶同源（我改了调用方没改根、或我重构时把行为带偏了）。**

### 与之前修复同源的三条（主人的直觉来源）

* **B4「`already` 关键词过宽」** —— v1.26.x 我修的是 `cmd/signin` 的宽匹配（去掉
  `code=400`/`checkin`），但**没动共享的 marker 列表**，它仍是 `["已签到","already"]`。
  所以那条只是"堵了一个入口"，根没动。这版收窄成明确幂等文案
  （`已签到/今日已签到/今天已签到/already checked in/...`），并加反向词过滤
  （`already used/exists/claimed/exhausted` 一律不算）。
* **B7「保存配置写未规范化数据」** —— v1.27.2 我重构 `saveConfig` 修 P0-1 时，
  只改了"用什么校验"，落盘仍写 `merged`。这版改成落盘用**规范化后的值**（用不叠 env
  的副本，避免把环境变量里的密钥写进文件），并用 `fillUnknownKeys` 把用户手写的
  未知键补回。
* **B13「回读被中止仍回 200」** —— 这段正是我前几轮反复重构的 `accountTaskAuto`
  回读区。这版补 `errors.Is(aerr, errTaskAborted) → 504`。

### P1

* **B1 流水日志的 rid/out/try/credit 段永不输出** —— 全仓没有任何一处给
  `st.requestID` 赋值，而 logging 的扩展段条件是 `requestID != ""`，恒假。
  handler 里补 `st.requestID = tr.id`。【复核】真（`grep 'requestID ='` 零命中）。
* **B2 面板加载失败被记成成功** —— WebView 顺序是 `onReceivedError(failingUrl)` →
  `onPageFinished(failingUrl)`，只判 `url.startsWith(PANEL_URL)` 会把失败记成成功，
  `tick` 的 `!panelLoaded` 从此不成立 → 网关恢复后也不自动重载。加一次性 `pageHadError`
  与之取与；`tick` 发起加载、「重载面板」、`restart()` 三处都清标记。
  【复核】真（我 v1.26.8 修的 `panelLoading` 只解决了"重复打断"，没覆盖这条竞态）。
* **B3 点「停止」后状态不复位** —— 停止路径没有一处 `setState(ST_STOPPED, ...)`，
  静态 `status` 停在 `ST_RUNNING`，而 `tick` 把 `ST_RUNNING` 读成「启动中」。
  `ACTION_STOP` 分支与静态 `stop(Context)` 都补上（并清 `appRestarts`）。
* **B5 缺 index 的 tool_call 被删工具名** —— `stripToolCallNames` 把缺 `index` 的分片
  一律归 0 号槽，第一个之后所有调用首片的 `function.name` 被删。改成缺 index 时
  **不收敛、原样透传**（宁可不收敛，也不能删名字）。【复核】真。
* **B6 小额扣费被抹零** —— `int64(credit+0.5)` 对 0.02~0.34 量级的扣费全部得 0，
  余额只增不减，而 `credit_floor` 用的就是这个插值 → 保底迟迟不触发。
  改成余数累加（`creditFrac`），攒够 1 分才扣。【复核】真。

### P2

* **B8 业务错误分类丢 code** —— `Classify(status, env.Msg)` 只传 message，
  而 `badParamsMarkerCode("\"code\":11101")` / `hasBusinessCode` / `IsModelBlocked`
  都依赖原始 JSON。改成把 `code` 一起拼进可判定形态（新增 `mustJSONString`）。
  【复核】真：14018/11102/11101 在 doJSON 路径上全部退化成 `ErrClient`。
* **B9 空会话 `prompt_cache_key` 恒定** —— `buildCacheKey` 对空会话仍 `sha256(uid+"|")`，
  同账号所有无会话客户端共用一个缓存槽、互相踩踏，与注释「空会话不复用」相反。
  改成空会话返回 `""` 且**不注入**；同步更新了那个把 bug 固化的测试。
  【复核】真。
* **B10 `req[len(req)-8:]` 无长度守卫（5 处）** —— 新增 `upstream.Tail8`，
  替换 `panel/autotask.go` 4 处 + `upstream/desktop.go` 2 处（报告只列了 1 处 desktop，
  我核对到 `desktop.go:363` 也有同一个写法）。`runValorantExpert` 原本就有守卫。
  【复核】真。
* **B11 导入后置动作对企业号也签到** —— `postImportActivate` 只判了 global，
  没判 `IsEnterprise()`；企业号 `daily-checkin` 上游必回 400 code 10001。
  补 `else if !a.IsEnterprise()`。【复核】真。
* **B12「全部接受」末批后仍等待** —— 末批（`end == len(codes)`）之后照样 sleep 1.05s，
  期间客户端断开就回 504「已中止」，而任务其实全部接受完了。改成只有还有下一批才等。
  【复核】真。
* **B14 重置筛选未清防抖定时器** —— `resetModelFilter` 缺 `clearTimeout(mdQTimer)`，
  120ms 后旧关键字被写回，列表「重置了又自己过滤回去」。【复核】真。
* **B15 常驻图层失败覆盖 reason** —— `reason` 是界面第三行「为什么不可用」，
  被这条次要提示盖掉（例如「启动被系统拒」这类关键原因）。改用独立字段
  `overlayErr` + `overlayError()`，由状态条单独拼接显示。【复核】真。
* **B20 模型目录取号失败静默 503** —— `AvailableUIDsForRealm` 与 `AuthByUID` 是
  两次独立加锁查询，取不到就静默跳过该域。改成 `pickExistingAuth` 依次回退，
  全都不在时把真实原因写进 `fetchErrs`（CN/global 两处）。【复核】真。

### P3

* **B16 清单声明 `QUICKBOOT_POWERON` 但接收器忽略** —— 采取报告的第二方案：
  **从清单删掉该 action**，保持「只认受保护广播」的既有设计（加代码分支会让这个
  exported 接收器接受任意应用可发的非受保护广播）。
  注意：无-aapt2 打包路径复用上一版 APK 的**二进制清单**，所以已装的 APK 里这个
  action 仍在（运行时本来就被忽略，行为无变化）；源码层面从此一致。
* **B17 `watchdog.sh` 无单实例锁** —— 启动前检查 `watchdog.pid` 里的进程是否存活，
  在跑就退出，避免两条看门狗互相对同一个网关 stop/start。【复核】真。
* **B18 `run.sh` 残留 pid 误判** —— `running_pid` 的 pid 文件分支只 `kill -0`，
  pid 被系统复用就会把无关进程当成网关。补 `/proc/<pid>/cmdline` 校验。
  【复核】真。
* **B19 发布脚本 取版本号失败** —— **报告机制不成立**：脚本是 `set -eu`
  且**没有** `pipefail`，管道退出码取 `sed`，grep 找不到**不会**让脚本退出。
  我实测复现：脚本继续跑到 `版本: v`，exit 0。但由此暴露的真问题是
  **空版本号一路跑下去、用空 tag 建 Release** —— 已补显式判空。

### 误报

* **B19 的机制**（"grep 失败在 set -e 下静默退出"）—— 实测不成立（见上）。

### 测试

`upstream 204 / server 92 / pool 184 / panel 28 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 51`，**698 通过 0 失败**；`gofmt -l` 为 0。

B9 的语义变更同步更新了 `TestInjectPromptCacheKey_EmptyConversation`（原测试断言的
正是"空会话也要生成非空恒定键"，等于把 bug 固化了）。

## v1.27.2

**本版 = 第八份审查报告（9 条）的落地修复。按主人要求先逐条复核：9 条全部为真，0 误报。
其中 P0-1 让我上一版的修复失效、P0-3 是我上一版写了个假注释 —— 两条都在这版纠正。**

### P0

* **P0-1 环境变量在校验之后才生效：非回环 listen + `WB2A_API_KEY` 起不来** ——
  `Load` 调 `ParseConfigInto`，而它内部就 `normalize()`（含 `checkListenKey`，用的是**文件里的
  空 key**），`applyEnv` 在这之后才跑。于是「config.json 只写 listen、密钥走环境变量」这种最常见
  的容器/自托管形态直接 `fatal: 必须配置非空 api_key`，起不来。
  修法：新增 `ApplyJSON`（只 unmarshal、不校验），把 `Load` 与面板 `saveConfig` 都改成
  固定顺序 **解析 → 叠 env → normalize（只跑一次）**。
  【复核】真。并且我上一版给 `saveConfig` 补的 `applyEnv` **救不了** —— `ParseConfig` 那一步
  就先报错了，面板连保存都做不了。
* **P0-2 余额后台刷新在「启动时关闭」之后永远开不起来** —— `StartBalanceRefresh` 在
  `interval <= 0` 时直接 return，循环 goroutine 根本没创建；之后面板打开开关保存，
  `SetBalanceInterval` 只写 atomic + `poke(rearmBalance)`，而那个 channel **没有任何监听者**
  → 余额永不后台刷新，只能重启进程。循环体本身已经能处理 `cur<=0`（等 rearm），
  所以删掉提前 return、永远建循环即可。
  【复核】真。
* **P0-3 调度任务族没有互斥，批次会重叠** —— `runBatch` 每族一个 goroutine、**零互斥**
  （全包只有 `mu` 记领养日、`schedMu` 保护配置快照）。签到一轮在慢上游下可达几十分钟，
  跨过下一个时点就两批并发跑同一批账号；面板 5 个「全部xxx」按钮每点一次 `go RunXxxNow()`
  可以叠出任意多轮。
  修法：新增 `taskLocks sync.Map` + `TryBeginTask/EndTask`（按字符串任务族键，面板包也能用），
  `runBatch` 拿不到锁就打日志跳过本轮，面板 5 个手动入口拿不到锁回 **409**，余额定时循环与
  「刷新余额」共用 `TaskBalance` 锁。顺手给 runBatch 的 goroutine 补 `recover`
  （同类问题：非 http 起的 goroutine 一次 panic 打死整个进程）。
  【复核】真 —— 而且 **v1.27.1 我把 `runBatch` 改成异步时还写了句「同族重入由任务族互斥承担」，
  那是假话**：异步反而让重叠更容易发生。这版把互斥真正做出来了。

### P1

* **P1-1 APK 重启只等 4s，短于网关 5s 停机预算 → 高概率撞端口** —— `restartGateway` 里
  `old.waitFor(4s)`，而 Go 侧 `srv.Shutdown` 预算 5s（有在途 SSE 时必然跑满）→ 新进程
  `bind: address already in use` 立刻退出 → 看门狗退避 2s 再拉一次，用户看到「重启了两次」、
  自愈计数 +1。改成轮询 `isAlive(old)`、截止 8s（旧进程提前退出就不干等）。
  【复核】真：`alive()` 只看静态 `proc`，而 `killProc()` 已把它置 null，等不到旧进程退出。
* **P1-2 配置空值回落不对称：删掉一个值就起不来** —— `breaker_cooldown` /
  `degrade_cooldown` / `soft_rate_max` 都有「空串 → 回落默认」，但
  `cooldown.soft_rate`、`session_sticky.ttl`、`session_sticky.gc_interval` 没有 ——
  写 `""`（用户以为「删掉 = 用默认」）→ `time.ParseDuration("")` 失败 → 启动直接失败。
  三处补齐，位置都在 `ParseDuration` 之前。
  【复核】真：全文件 grep 不到这三处的 `== ""` 判断。

### P2

* **P2-1 `normalize` 里的重复死代码** —— `Pool.DegradeCooldown == ""` 出现两次
  （前一处已兜底并 `ParseDuration` 过），第二处永远命中不了，删掉。
  【复核】真（删的是后一处，前一处仍在 `ParseDuration` 之前，行为不变）。
* **P2-2 空池时容器永远 unhealthy** —— `HEALTHCHECK` 打 `/healthz`，而它在池里没有可用账号时
  返回 503 → 新容器（还没加账号）一直 `unhealthy`，用 `depends_on: service_healthy` 的下游
  永久卡住。新增恒 200 的 `GET /livez`（带 `X-Service` 头与 `service` 字段），
  `HEALTHCHECK` 指过去；`/healthz` 保留「可服务」语义不变。
  【复核】真。
* **P2-3 面板保存配置时请求体被静默截断** —— `io.LimitReader(r.Body, 1<<20)` 把 1MB 之外
  静默丢掉，随后报 `unexpected end of JSON input` —— 用户看到语法错误，不知道是体积超了。
  改成多读 1 字节判断超长并回 **413**。
  【复核】真。
* **P2-4 模型页加载失败后不再自动重载** —— 视图切换判据是 `!$('mdBody').children.length`，
  而 `loadModels` 失败时会往 `mdBody` 写一行错误 → children 非 0 → 之后每次切回来都不再请求，
  一直显示旧错误。改用「成功加载」标记 `mdLoaded`（失败保持 false，切回重试；上游确实没返回
  模型时算成功）。
  【复核】真。

### 测试

新增 5 个回归：
- `TestLoadEnvKeySatisfiesNonLoopbackListen`（env 密钥必须满足非回环守卫）
- `TestLoadNonLoopbackWithoutKeyStillFails`（守卫不能被削弱）
- `TestNormalizeEmptyDurationFieldsFallBack`（空时长回落默认）
- `TestLivezAlwaysOKWithEmptyPool` / `TestHealthzStill503WhenEmpty`（两个端点的语义边界）

`upstream 204 / server 92 / pool 184 / panel 28 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 51`，**698 通过 0 失败**；`gofmt -l` 为 0。

## v1.27.1

**本版 = 第七份审查报告（18 条）的落地修复。按主人要求先逐条复核：17 条为真、1 条误报。**

### 会让进程挂掉 / 功能永久失效

* **1 任务队列 goroutine 没有 recover，一次 panic 打死整个网关** —— `runQueueItems`（按账号那层）、
  `accountTaskAutoAll` 的流水线 goroutine、`refreshCreditsAsync` 三处都不是 net/http 起的，
  Go 不会替它们 recover。任务链里大量对上游响应的弱类型解析，上游换个返回形状就可能 panic ——
  死的是**整个网关进程**，而不是"这次任务失败"。三处都补 `defer recover`（队列那层还顺手把该项
  标成 error，不卡状态）。
  【复核】真：三处 goroutine 原文只有复位/解锁 defer，没有 recover。
* **2 refresh 已 rotate 的 refreshToken 不落盘 → 重启后该账号永久无法刷新** ——
  `tok.AccessToken == ""` 分支把新 refreshToken 写进内存后返回 error，而三个调用点
  （handler / scheduler / signin）在 error 分支都直接放弃、不 `SaveAtomic`。进程重启后从磁盘
  读回的是**已被上游作废**的旧 refreshToken，账号从此刷新不了，只能重登。
  改成在该分支内自己落盘（改的是内存里唯一的真值，最安全）。
  【复核】真且后果严重。
* **4 `state.json` / auth 文件用 rename 落盘，单文件 bind mount 时持久化静默失效** ——
  `main.go` 早已为 config.json 处理了「rename 到挂载点返回 EBUSY」，但 state/auth 没同步。
  抽 `auth.ReplaceAtomic()`（tmp 写 → rename → EBUSY 时原地 O_TRUNC 覆写）三处共用。
  【复核】真：Docker `-v ./data/state.json:/app/data/state.json` 这种单文件挂载下 rename 恒失败。

### 状态机 / 调度逻辑

* **5 21:00 之后撞 402 的账号被冷却到次日 04:00，比下次签到早 5 小时** —— 签到时点是
  09:00/21:00，21:00 后的 402 下一次签到是次日 09:00，而 04:00 回池时余额仍是 0 → 必然再撞
  一次 402。`nextHardCooldownDeadline` 补 `h >= 21 → 次日 09:00`。
  【复核】真。
* **6 单任务入口对「已达标未领」不领奖** —— `taskDone(before)` 对该状态返回 true → 直接回
  "无需再跑"，而 `runAutoAll` 会走 claim。改成先领一次再返回（带 `already` 区分文案）。
  【复核】真：口径不一致，用户白丢奖励。
* **7「执行全部待办」的扫描阶段没有并发上限** —— 每账号一个 goroutine、每个打 2 次上游，
  46 号 = 92 并发；同文件 `tasksScanAll` 用 `sem=4`。补 `scanSem`（cap 4）。
  【复核】真。
* **8 global 模型目录探测没有 single-flight** —— 缓存判断在锁内、探测在锁外且无 in-flight
  标记，TTL 一到 N 个并发各探一遍（每次 4 路请求）。补 `probing` 标记。
  【复核】真：CN 侧 `fetchDynamicModels` 有 `modelsFetchMu`，global 侧漏了。
* **9 会话粘性 `Bind` 每个成功请求都写一次 Redis** —— 会把异步队列（1024 条/8 worker）打满，
  丢的不只是绑定，`SaveState` 快照也走同一队列。按 `minTouchInterval` 节流（与 `touch` 对齐）。
  【复核】真。
* **10 余额刷新在 ctx 取消时直接 return，不等在途 goroutine** —— 已起飞的还在跑并占着 `sem`，
  下一轮再建新 sem → 并发闸门失效。改成 `break dispatch` + 末尾统一 `wg.Wait()`。
  【复核】真。
* **11 扫描接口 ctx 取消后空转整个账号列表** —— `continue` 只跳过当前账号，for 会跑完剩余
  （每次立刻再命中 `ctx.Done`）。改 `break scanLoop`。【复核】真。
* **12 `watchAbort` 的「已停止」判断有竞态** —— `atomic.Bool` 的 check-then-act 仍有窗口：
  stop 清完标记后 goroutine 又写回来，该账号下次任务在第一个 `sleepAB` 就提前退出
  （表现为"点了没反应 / 秒失败"）。改用一把 mutex 把两组操作串起来。
  【复核】真：上一版只加了二次确认，没有互斥。
* **13 调度主循环在 `runBatch` 期间不看时点** —— `runBatch` 末尾 `wg.Wait()` 阻塞主循环，
  主循环随后用 `time.Now()` 重算下一次唤醒；若这批任务跨过下一个时点，那次直接被跳过
  （checkin 末尾串跑 streak 管家 + 800ms/号节流，46 号就是数分钟）。改成 `go s.runBatch(...)`。
  【复核】真。

### 次要

* **14 `listen` 只有主机名时被补成非法地址** —— `"localhost"` 被补成 `":localhost"`，
  `ListenAndServe` 报 `unknown port`，错误指不到 `listen`。改成「纯数字才补冒号，
  否则明确报错」。【复核】真。
* **15 运行日志拉取失败被完全吞掉** —— `catch (e) { /* 概览已提示 */ }` 让页面保持旧内容，
  用户以为"日志没更新"。改成写 `logNote`。【复核】真。
* **16 MainActivity 首帧重复 tick** —— `onCreate` 里 `tick()` + `onStart` 又 `tick()+scheduleTick()`
  → 首屏两次端口探测、两次渲染。删掉 `onCreate` 那次。【复核】真。
* **17 `removeOverlay` 与 `installOverlay` 不共用一把锁** —— 前者 `static` 无同步、后者
  `synchronized`（锁 Service 实例），交错时可能泄漏一个悬浮窗（系统仍认为进程有可见窗口）。
  改用显式 `static final Object OVERLAY_LOCK`。【复核】真。
* **18 专家批量执行里的失败计数被丢弃** —— `_ = fail`，用户看到"已对 5 位完成"却不知道其中
  3 个失败。写进返回值。【复核】真。

### 误报（未改）

* **3「面板『检查』点一次异常后永久失灵」** —— 报告称 `expFetching` 永不复位。实际
  `renderExpiry(d)` 在 `try` 内，抛异常会被 `catch` 捕获，随后 `expFetching = false` 照常执行
  （它不在 try 里，但在 catch 之后、函数末尾）。**不会永久失灵**。
  不过报告顺带指出的 `a.uid.slice(0, 8)` 隐患成立（`nickname` 为空且 `uid` 缺失时 TypeError），
  已顺手改成 `String(a.uid || '').slice(0, 8)`，与 `renderExpirySnapshot` 口径一致。

### 测试

新增 2 个回归：`TestRefreshRotatePersistsEvenWithoutAccessToken`（rotate 结果必须落盘）、
`TestRefreshCreditsAsyncRecoversPanic`（观测性 goroutine 自己 recover）。

`upstream 204 / server 90 / pool 184 / panel 28 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 48`，**693 通过 0 失败**；`gofmt -l` 为 0。

`nextHardCooldownDeadline` 的边界用例同步更新（21:00 后 → 次日 09:00），并补了
21:00 / 22:30 / 年末三个用例。

## v1.27.0

**本版 = 第六份审查清单（18 条）的落地修复。按主人要求先逐条复核再改，结论见每条【复核】。**

### P0

* **B1 面板保存配置会丢掉 `WB2A_*` 环境变量覆盖（含 `api_key`）** —— 保存链路用
  `ParseConfig(mergedJSON(merged))` 校验，而它只做 `Default()+JSON+normalize`、**不读环境变量**；
  随后这个 newCfg 被直接灌进 `livecfg` 与 upstream 的热生效字段。用 `WB2A_API_KEY=sk-xxx`
  起服务时，面板随便改一项保存就把鉴权密钥覆盖成文件值（常为空），日志还说「已立即生效」。
  修法：保存路径补 `applyEnv(newCfg)` + `normalize()`，与启动路径（`Load`）同口径。
  【复核】真：`ParseConfig` 的文档注释自己写着「不读环境变量」，而 `Load` 在 330 行调了 `applyEnv`。
* **B2 「需重启字段」清单缺项，面板谎报「已立即生效」** —— `global.enabled/chat_base/billing_base`、
  `upstream.client_version/cli_version/client_name/device_token/device_token_file/passthrough_ip`、
  `prompt.mode/file`、`server.max_body_mb` 都在启动期被装配进 `upstream.Client` /
  `server.Handler` / `auth` 包级开关，保存路径完全不碰、清单也没列。补齐清单（重启生效语义明确）。
  【复核】真：对照 `main.go:169-181` 与 `330-331`，这些字段确实只在装配期写入。

### P1

* **B3 用键存在性判 error 帧，`"error":null` 会把非流式请求打死** —— `json.Unmarshal` 到 map 时
  `"error":null` 会得到「键存在、值为 nil」，原判据 `_, hasErr := chunk["error"]; hasErr` 命中 →
  非流式走 `ErrorFrame` → `FrameKind` 判 `ErrNone` → handler default 只换号 → 每个号失败一次 → 503。
  两处（`Aggregate`、`StreamHint.writeFrame`）都改成「存在且非 nil」。
  【复核】真：OpenAI 兼容实现常在正常 chunk 里带 `"error":null`。
* **B4 `NeedsRefresh` / `RealmStored` 用写锁** —— 前者在 chat 热路径每请求调用
  （`acct.NeedsRefresh(h.cfg.RefreshSkew)`），写锁会让同账号并发请求在此串行化。改 `RLock`。
  【复核】真：`auth.mu` 已是 `RWMutex`（v1.26.2 改的），写方仍是 `Lock`，语义不变。
* **B5 refresh 响应缺 `accessToken` 时丢弃已 rotate 的 `refreshToken`** —— 上游 refresh 会 rotate
  旧 refreshToken 使其作废，原实现解析成功但 accessToken 为空时直接 return，新的就丢了 →
  该账号之后每次刷新都失败，只能重新登录。改成先把 rotate 后的 refreshToken/domain 落回再报错。
  【复核】真且后果严重。
* **B6 `effectiveTaskCode` 算在 404 分支之后，换码任务永远「没有此任务」** —— 前置读取用固定码，
  查不到直接 404 return，按域换码的解析永远走不到。改成先解析实际码再做前置读取/回读/领奖。
  【复核】真：**这是 v1.26.7 加 `WorkBuddy_Valorant` 时我自己引入的**。
* **B7 跳过名单没有 UI 出口，409 文案指向已下线的「任务中心」** —— 任务弹窗新增
  「清空跳过名单」按钮（调 `POST /panel/api/tasks/skip {"clear":true}`），4 处文案同步改成
  「打开该账号的「任务」弹窗，点「清空跳过名单」」。
  【复核】真：`app.js` 里此前零处调用 `tasks/skip`，而文案 4 处都指向不存在的界面。
* **B8 `Stop()` 在未 `Start()` 时永久阻塞** —— `done` 只在 `Start` 的 goroutine 里关闭，
  只 `New` 不 `Start` 的调用方在 `Stop` 时永久 hang（`defer rec.Stop()` 在早期 return 路径同样会挂）。
  加 `startedFlag atomic.Bool`：`Start` 幂等置位，`Stop` 未启动直接返回。
  【复核】真（线上不显形，但确实是定时炸弹）。

### P2

* **B9 `watchAbort` 可能留下陈旧中止标记** —— `select` 在 `done` 与 `finished` 同时就绪时随机选，
  若 `markAborted` 发生在 `stop()` 的 `clearAborted` 之后，标记残留；而队列路径不调 `clearAborted`，
  下一次任务会在 `sleepAB` 处直接 false 提前退出。加 `stopped atomic.Bool` 二次确认，
  并让 `runQueueItems` 在账号开始前 `clearAborted`。【复核】真（潜伏竞态）。
* **B10 扫描阶段 panic 会让 `q.running` 永久为 true** —— 先置位再扫描，扫描段无 recover，
  panic 后「执行全部待办」永远 409、`growth_hours` 也不再推进，只能重启。加 `scanOK` +
  defer recover 复位。【复核】真。
* **B11 脚本领奖走的是上游不存在的路径** —— `task_common.py` 仍用
  `/v2/activity/growth/tasks/reward/claim`（Go 侧注释早已写明该路径一直返回 400），
  真实路径是 `{webBase}/activity/growth/tasks/{code}/claim`（task_code 进路径、无 body、
  带 `x-client-platform: web`）。改路径 + 新增 `web_base()` + 更新说明。
  【复核】真：脚本领奖 100% 失败，而 Go 网关同一任务能领。
* **B12 空流兜底帧注释说「不挂 hint」，实现却走了 hintFn** —— `writeRaw` 内部会调
  `frameGatewayHint`，改用 `writeSSE`。当前 `FrameKind` 判 `ErrClient` 恰好不给 hint，
  属「靠巧合正确」。【复核】真。
* **B13 动作内部领奖成功后不刷新池内积分** —— mp 系任务在动作**内部**就完成 claim 并返回，
  外层判 `claimable` 的 `refreshCreditsAsync` 走不到，面板数字要等 5 分钟。
  6 处内层 claim 分支补 `if !already { p.refreshCreditsAsync(a) }`。【复核】真。
* **B14 维护类重试与全量余额刷新不可取消** —— `retryBillingTransient` 用裸 `time.Sleep(2s)+Sleep(4s)`；
  `RunBalanceRefreshNow()` 无 ctx。新增 `retryBillingTransientCtx` / `RunBalanceRefreshNowCtx`
  （`sem` 抢占也改 `select`），停机不再干等。【复核】真。

### P3

* **B15 `nextDay4AM` 名不副实** —— 改名 `nextHardCooldownDeadline`，文档首句改成实际语义
  （09:00 前 → 当天 09:00；09:00 后 → 次日 04:00），测试同步改名。【复核】真：名/注释与实现相反。
* **B16 `strings.HasPrefix(hint, NoHealthyAccountHint())` 恒真** —— 上一行刚把 hint 赋成该值。
  去掉死条件（保留块结构以最小化 diff）。【复核】真。
* **B17 循环内 `raw := acc.ExpiresAt` 遮蔽外层 `raw []byte`** —— 改名 `expRaw`。
  【复核】真（当前无功能错误，属隐患）。
* **B18 注释错位/重复** —— 删掉 `main.go` 里重复的「成长任务排程接线」注释、把
  `pool.go` 的 `defaultBreaker*` 注释从 `func New` 上挪走、合并 `runGrowthQueued` 的重复文档、
  删掉三处「（原先这里贴的是 XXX 的注释——复制粘贴残留）」考古注释。【复核】真。

### 测试

新增 3 个回归（`cmd/server/saveconfig_test.go`）：需重启清单必须覆盖装配期字段、
未变化字段不进清单、`applyEnv` 确实覆盖文件值。

`upstream 203 / server 90 / pool 184 / panel 27 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 48`，**691 通过 0 失败**；`gofmt -l` 为 0。

## v1.26.9

**本版 = 第五份 bug 清单（24 条）的落地修复。按主人要求，先逐条对着源码复核「是不是真 bug」，
确认后再改；结论见每条末尾的【复核】。**

### 高优先级

* **1 `cmd/signin` 的刷新窗口单位写错** —— `NeedsRefresh(2 * 3600)` 传的是裸常量 7200 =
  **7200 纳秒**（7.2 微秒），等于永不提前刷新，批量签到拿过期 token 打 daily-checkin，
  大量 401 被误判成账号问题。改 `2 * time.Hour`。
  【复核】真：`NeedsRefresh(within time.Duration)` 形参就是 Duration，7200 即 7.2µs。
* **2 `cmd/signin` 的「已签到」判定过宽** —— 原实现只要文案里带 `code=400` / `checkin` /
  `already` 就算已签到，把参数错误、风控拒绝全吞成 ALREADY（账号当天没签到、积分没恢复，
  且无告警）。改用 `upstream.IsAlreadyCheckin(err)`（只认 `*upstream.Error` 且只匹配
  「已签到 / already」）。【复核】真。
* **3 Docker 每次重启都换 API Key** —— entrypoint 无条件生成随机 key 并 `export`，
  而 `applyEnv` 在文件解析之后执行（env 优先），于是挂载的 `config.json` 里的 key 完全不生效，
  每次 `docker restart` 客户端全 401。改成「配置里没有 key 才生成并**写回 config.json**」，
  只有写不进去（只读挂载）时才退回 env 并明确告警。
  【复核】真：这是我上一轮自己写的脚本，注释与实现相反。
* **4 Dockerfile 编了 `trial` 却没 COPY 进镜像** —— 补 `COPY --from=build /out/trial /app/trial`，
  并把 `COPY go.mod ./` 改成 `COPY go.mod go.sum ./`。【复核】真（镜像里确实没有该文件）。
* **5 「系统重启 N 次」把普通启动也算进去** —— `onStartCommand` 不只在进程重建时调用
  （MainActivity 每次 onCreate、BootReceiver、JobScheduler、5 分钟一次的 ACTION_WATCH alarm
  都会进来），而 `service_up` 一直是 true → 计数随每次开 App / 每次 alarm 无限增长。
  加进程级 `startCounted` 标志，每个进程只记一次。
  【复核】真且显眼：alarm 的 `getService` 会走完整 `onStartCommand`，没有 ACTION_WATCH 提前返回分支。
* **6 领奖用 `credit==0 && energy==0` 判「已领取」** —— `parseClaimReward` 解析了
  `already_claimed` 却丢掉，调用方只能拿金额猜；道具类奖励（Buddy 盲盒/补签卡/抽奖次数）
  本来就是 0 分 0 能，那是**成功**领取。现在 `ClaimReward`/`ClaimRewardMP` 把 `already`
  透出，所有调用点改成「无错误即成功」，`already` 只决定文案。
  【复核】真：队列路径还会把它记成 progressed=false 喂给跳过名单，连续 3 次判"做不了"。
* **7 `DesktopChatWithExpert` 遇空 id 卡在同一偏移** —— `"id":""` 时 `end==0`，
  只有 `end>0` 才推进偏移 → 下一轮命中同一位置，后面的合法 requestId 永远找不到。
  空 id 时推进到 `abs+6` 继续找。【复核】真（需要上游先吐一个空 id 帧才触发，属潜伏）。
* **8 配置页把合法的 `"0"` 判成非法时长** —— `DURATION_RE` 要求必须带单位，而 Go 的
  `ParseDuration("0")` 合法且后端用它表示关停（`cost_explore_interval: "0"` 关探索、
  `expiring_soon: "0"` 关快过期加权）。正则放行 `0`。【复核】真（填 0 会被前端 onsubmit 拦死）。

### 中优先级

* **9 首页积分汇总把企业版不限量算进去** —— 企业号在池内的等价表示是
  `credits = 1<<40`、`credits_total = -1`，直接相加会把"剩余"撑成天文数字、把"总额"减掉账号数。
  汇总时排除这类账号。【复核】真（Go 侧 `enterpriseUnlimitedRemain/Total` 常量确认）。
* **10 到期快照「今天到期」显示成「明天」** —— `ceil((ms - 今天00:00)/一天)`，今天 23:00 到期
  得 1 → "明天到期"，日均需耗也偏小；逐包明细版用的是日期差，两处口径不一致。
  改成日历日差。【复核】真。
* **11 第二次进「积分构成」忽略 `package_detail_limit`** —— 缓存分支只在 `cfgLoaded` 非空时
  解析 limit，而 `cfgLoaded` 只有打开配置页才赋值 → 没开过配置页就永远用默认 5。
  缺配置时补拉一次。【复核】真（我上一轮加的修复不完整）。
* **12 `probe_active.py` 硬编码容器路径 + `data:null` 崩溃** —— 路径改「环境变量 → 脚本同级
  ../auths → 旧容器路径」，空列表明确报错并返回非 0；`data` 为 null 时不再 `.get` 崩。
  【复核】真（`task_common.py` 早就修过同类，这份漏了）。
* **13 旅行/夜猫子的「可中断等待」实际不可中断** —— `sleepCtx(context.Background(), …)` 永远
  返回 true（`return` 是死代码），另有两处裸 `time.Sleep`。给 `RunTravelNow`/`RunBlackcatNow`/
  `travelOne`/`travelAdopt` 加 ctx，`runBatch` 传排程 ctx，面板入口走 Background 包装。
  【复核】真。
* **14 连登兑换/抽奖零节流** —— 签到 800ms/号、旅行/活跃/夜猫子都有，唯独
  `RunStreakBonusNow` 没有：46 号一轮数百请求连发（正是仓库多处防范的 WAF 频控形态）。
  加账号间节流 + ctx（`RunStreakBonusNowCtx`）。【复核】真。
* **15 `X-Domain` 写成完整 URL** —— 真实抓包是 `copilot.tencent.com`（host），代码塞的是
  `https://copilot.tencent.com`。新增 `desktopDomain()` 取 host，三处（/v2/report、专家市场、
  DesktopChatWithExpert）统一。
  【复核】真（不一致确定）；影响为**潜伏**——现有桌面任务已验证能点亮，说明上游当前容忍。
* **16 `conversation_id` 未清洗就写进头** —— 带换行/控制字符时 net/http 报
  `invalid header field value` → 传输层错误 → 轮转/503。新增 `HeaderSafe()` 在写头前清洗。
  【复核】真（需要客户端 ID 里带控制字符才触发）。
* **17 密钥弹窗的内联 `onsubmit` 被 CSP 拦** —— CSP 是 `script-src 'self'`，内联处理器不执行，
  回车触发隐式提交 → 整页刷新、异步请求被中断。删掉内联属性，改 JS 绑定
  `submit` 拦默认 + `keydown` 拦回车。【复核】真。

### 低优先级

* **18 到期卡片错误提示二次转义** —— `textContent` 不解析 HTML，再套 `esc()` 会把 `<` 显示成
  `&lt;`。去掉 `esc()`。【复核】真。
* **19 单任务回读用的是动作表里的固定 code** —— `runValorantExpert` 会按域换码，
  但 `accountTaskAuto` 回读/领奖仍用 `act.TaskCode` → 进度回读 nil、自动领奖失效。
  新增 `effectiveTaskCode()`，动作与调用方共用同一口径。
  【复核】真（这是我上一轮加任务时自己引入的）。
* **20 请求归档每秒全目录扫描** —— `prune()` 每次 `os.ReadDir` + 每文件 `Stat`，
  而保留策略按天/按总量，不需要秒级。节流到 10 分钟一次。【复核】真。
* **21 跳过名单展示与运行时口径不一致** —— `skipRows` 把 `Until` 零值显示成"已跳过"，
  而 `skipBlocked` 把零值当已到期并删条目。展示侧对齐运行时。【复核】真。
* **22 「留空 = 不鉴权」与真实行为不符** —— `api_key` 不在 `CLEARABLE_CFG` 里，留空是
  "不下发"（保留旧 key）。占位符改成「留空 = 保持原密钥不变」。【复核】真。
* **23 导入在 HTTP 请求内逐号签到/查余额** —— N 个账号 = 2N 个串行上游调用，几十个号必然
  超时（前端报失败但已导入一半，重试又重复导入）。后置动作改 `go p.postImportActivate(...)`。
  【复核】真。
* **24 requestId 正则只认小写 hex** —— 上游若返回大写 hex 或 `CMB-` 前缀会被判"没找到"。
  改 `(?i)`。【复核】真（潜伏）。

### 测试

`upstream 203 / server 90 / pool 184 / panel 27 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 45`，**688 通过 0 失败**；`gofmt -l` 为 0。

`ClaimReward`/`ClaimRewardMP` 的签名变化导致 3 处测试断言同步更新
（其中 `already_claimed` 那条新增了「必须透出 already」的断言）。

## v1.26.8

**本版 = 第四份 bug 清单（12 条）的落地修复，严重 3/3、一般 9/9 全修。**

### 严重

* **1 面板加载被反复打断，最终永久白屏** —— `tick()` 每 2 秒只要 `!panelLoaded` 就再发一次
  `loadUrl`，**不判上一次是否还在进行**。低端机上 WebView 冷启动 + 面板大 HTML/JS 普遍
  超过 2 秒，于是从第 2 拍起每 2 秒把正在进行的加载打断重来，30 次（≈60 秒）后
  `loadTries` 用尽 → 永久空白页，只能手点「重载面板」。新增 `panelLoading` 在途标志，
  `onPageFinished` / `onReceivedError` 里清位。
* **2 余额解析非周期套餐不钳制** —— `packageRemainUsed` 的 Cycle 分支把 remain 钳到
  `[0,size]`，非 Cycle 分支没钳（函数注释却承诺了）。上游脏数据（`CapacityRemain > Size`）
  会高估 credits → 选号权重与 `credit_floor` 判定失真、面板显示"剩余 > 面额"。
* **3 用量窗口起点按绝对时间取整** —— `time.Now().Truncate(time.Hour)` 是按「公元 1 年起
  的绝对时长」截断，UTC+05:30 / +05:45 / +12:45 这类非整点偏移时区会截到本地 :30/:45，
  而桶按本地小时存 → 当前小时的桶被排除，「近 N 小时」永远少最新一小时。
  改成先用 `time.Date` 构造本地整点。

### 一般

* **4 前台服务 `onTimeout` 里不退出服务** —— 两个重载都只 `setState` + `armAlarm`，
  而 `onTimeout` 的语义是「你自己停下来，几秒内不停就 ANR / 被打死」。补 `stopSelf(startId)`
  （服务是 `START_STICKY`，停掉后 alarm / JobScheduler 照常拉回）。
* **5 降级重试吃掉一次轮转名额** —— 内容拦截降级重试走 `continue` 会让 `i` 自增；
  `MaxRotate==1` 时循环直接结束，而这条分支从不给 `lastErr` 赋值 → 末端落默认
  503 `no_healthy_account`，把"请求内容被拦（应 400 `content_blocked`）"报成"服务端没号"。
  改成 `i--` 不占名额。
* **6 两个模型缺默认档位** —— `deepseek-v4-flash` / `hy4-preview-x` 补 `defaultEffort: "high"`
  （表头注释与其它三档模型都是 high），否则 `/v1/models` 这两个模型没有
  `reasoning_default_effort`。
* **7 优惠时段允许 24 点** —— `promoClock` 校验是 `h > 24`，`"24:00"` 合法并返回 1440；
  上游下发 `start:"24:00"` 时 `st > ed` → 走跨午夜分支对多数窗口恒真 → 优惠被判"全天生效"。
  上限改 `h > 23`。
* **8 请求归档停机时静默丢事件且不计数** —— `close()` 置位与 `enqueue()` 检查之间有窗口，
  事件可能写进没人读的通道：既不落盘也不进 `DroppedWrites`（指标显示"没丢"）。
  加 `enqMu` 读写锁让「检查 + 入队」与 close 互斥，停机窗口内的事件计入丢弃。
* **9 全量余额刷新是同步扇出** —— 其它 `*_all` 都是「起 goroutine 立刻回 200」，只有
  `balance_all` 同步等（并发 3 × 每号 30s，46 个号最坏 ≈ 7 分钟）。改异步 + 前端轮询
  overview，toast 不再谎称"已刷新完成"。
* **10 `GatewayService.stop()` 停不掉服务** —— 只 `stopService`、没置 `userStop`，
  `onDestroy` 里 `if (!userStop)` 会重挂 alarm + JobScheduler，5 分钟内自己回来。
  按 `ACTION_STOP` 分支补齐（`userStop` + 取消 alarm/job）。
* **11 `login.sh` 在非交互环境静默退出** —— `set -e` 下 `read` 遇 EOF 直接终止脚本、
  只留半截输出。改成显式判返回值并给错误说明。
* **12 非 JSON 数据帧被当「空流」** —— `writeFrame` 对非 JSON 帧原样透传但**不计数**；
  整条流都是这种帧（心跳/纯文本兼容形态）时被判空流 → 补写错误帧 + 返回
  `errEmptyStream` → handler 记 502 假失败。改成成功转发即计一帧。

### 测试

`upstream 203 / server 90 / pool 184 / panel 27 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 45`，**688 通过 0 失败**；`gofmt -l` 为 0。

## v1.26.7

**新增任务 `WorkBuddy_Valorant`：体验「无畏契约拼豆专家」（+100 分 +5 能，截止 11-15）。**

* **判据与 expert_5 同源但目标不同**：那个是「任意 5 个专家各用一次」，这个是**指定
  某一个专家**。走完整链：accept → 召唤链（`web_element_click` + `expert_summon_click`
  + `expert_summoned`）→ 真实桌面 chat（`X-Expert-Id`，拿服务端 `requestId`）→
  `expert_actual_use` + chat 链 → 回读进度 → 达标即领奖。
* **国服/国际服分开**（`valorantExpertIDs`）：
  * 国服已知 id `ex_xQHHD1u5Jkua`（`agent_name=valorant-perler-expert`，version 1.2.1）；
  * 国际服 id 未实测，**留空**表示只能按名称匹配（`无畏契约` / `valorant` / `perler` / `拼豆`），
    绝不复用国服 id —— 跨域 id 打过去只会白跑一次且不留痕迹；
  * 市场列表里都找不到时明确报错，不静默用兜底 id。
* **任务码也可能按域不同**：`WorkBuddy_Valorant` 查不到时按 `valorant` / `perler`
  在任务列表里兜底匹配，命中后用它的真实 code 做 accept / claim。
* 新增 3 个单测：动作已注册且非尝试型、国服 id 固定 / 国际服必须留空、名称兜底匹配
  （英文名、中文名、无关列表都要给出正确结论）。

### 测试

`upstream 203 / server 90 / pool 184 / panel 27（+3） / session 20 / redisstore 6 /
reqlog 7 / auth 27 / usage 14 / scheduler 65 / cmd-server 45`，**688 通过 0 失败**；
`gofmt -l` 为 0。

## v1.26.6

**本版 = 第三份 bug 审查（19 条）的落地修复，P0 7/7、P1 7/7、P2 5/5 全修。**

### P0（功能直接失效）

* **1 `run.sh` 的 restart 分支必然失败** —— `"$0" stop` 依赖可执行位，而脚本本身没有 x 位、
  所在卷又禁止执行，`bash run.sh restart` 直接 `command not found`，stop/start 都没跑。改成 `bash "$0" stop`（watchdog.sh 早就是这么调的，只有这一行漏了）。
* **2 任务扫描结果混进空账号行** —— `items` 按 `len(states)` 预分配，被禁用账号与 ctx
  取消的分支用 `continue` 跳过，留下 `{"uid":"","nickname":""}` 零值条目。收尾统一过滤
  （`schoolVouchers` 早就这么做，这里漏了）。
* **3 手动领奖后池内积分不刷新** —— 自动领奖路径都调了 `refreshCreditsAsync`，
  手动这条漏了；用户点「领取」拿到奖励但面板积分不动，读成"领了没到账"。
* **4 旧网关进程的退出回调覆盖新进程状态** —— 看门狗先 SIGTERM 旧进程再退避 2s 拉新的，
  而 Go 侧优雅停机最长 5s：旧进程的 `waitFor` 可能在新进程 `setState(RUNNING)` **之后**
  才返回，把状态和 `lastExit` 一起覆盖成「已停止 / rc=143」，而 7863 其实正在服务。
  现在整个回调先判 `proc != me` 就直接返回。
* **5 连登日志打出 `昵称(昵称(uid8))`** —— 上一轮的批量改写脚本把已经包在
  `logfmt.Label(...)` 里的 `a.UID` 又替换了一次（嵌套两层）。
* **6 导入账号的 `expires_at` 单位假设** —— 只按毫秒解释，导出工具给**秒**时
  `/1000` 得到 1970 年，既非 0 也进不了兜底 → `NeedsRefresh` 恒真，每个 chat 请求前
  都先打一次 refresh。改成按量级判单位（>1e11 才算毫秒），并对"明显过期"兜底。
* **7 前端按 UTC 解析日桶日期** —— `new Date("2026-09-16")` 按规范解析成 UTC 零点，
  西半球时区整体早一天，而柱子位置用的是本地解析（`parsePointTime` 补了 `T00:00:00`）
  —— 标签与柱子错开一天。日桶标签与到期日都改成本地解析/格式化。

### P1（状态与语义不一致）

* **8 `/status` 的「冷却中」汇总与行内字段口径不一致** —— 汇总用 `!healthy`（四维或门），
  行内只取 until/breakerUntil 两维：仅因连败降权的号在汇总里算 cooling、行内却
  `cooling=false`。补上 `degradeUntil`，并把降权期并入"取更晚截止"的比较（`cool_kind=degraded`）。
* **9 只有小程序路径的等待可中断** —— `runAutoAll` / `runChat5` / `runExpertBatch` /
  `runTemplateUse` / `taskAcceptAll` / 队列路径的 18 处裸 `time.Sleep` 全部换成
  `sleepAB(uid, d)`，断连后不再把整条流水线跑完还占着 per-account 锁。
* **10 粘性绑定失效时不删 Redis 镜像** —— 慢路径 `delete(r.entries, key)` 漏了 `DelBind`，
  重启后 `LoadFromStore` 把旧绑定读回来，会话又被钉到不可用的号上（要等 TTL 到期）。
* **11 凌晨触发的余额耗尽冷却只到当天 04:00** —— 签到时点是 09:00/21:00，04:00 时余额
  仍是 0：账号 04:00 回池必然再撞一次 402，然后被推到次日 04:00。改成 **09:00 前触发 →
  当天 09:00**（下一次签到点），其余时段仍是次日 04:00。
* **12 上游断流且 0 有效帧时被归类成「空流」** —— `validFrames == 0` 的判断排在
  `readErr != nil` 之前，后者成了死代码；排障时分不清"上游没吐数据"与"连接被打断"。
  调换顺序（读错误优先）。
* **13 `RefreshHeaders` 直读 `a.RefreshToken`** —— 同文件其它头都走加锁读取器，
  这一处是唯一直读；调用方一旦传池内的 `*auth.Auth` 就是数据竞争。改 `RefreshTokenValue()`。
* **14 `trunc()` 按字节截断** —— 中文昵称被切成半个字符（非法 UTF-8）。改用 `logfmt.Truncate`。

### P2（显示 / 健壮性）

* **15 「积分构成」首次进入用错 `package_detail_limit`** —— 先开首页让到期卡片拉过
  packages（写 `lastPackages` 但不写 `lastDetailLimit`），再切过去走缓存分支就用默认 5。
  缓存分支也解析 limit。
* **16 `usage.json` 同 key 重复条目互相覆盖** —— 命中已有 key 时改成累加，不再静默丢数据。
* **17 每条请求都整体复制最近记录切片** —— `append([]Event{e}, r.recent...)` 在持锁状态下
  搬运十几 KB。改成环形写，`Snapshot` 时倒序输出（对外契约不变）。
* **18 非流式序列化失败时流水行仍记 200** —— 改成先 marshal 再写，失败记 500 + HTTPError。
* **19 `.fixc.py` 的按行兜底替换是嵌套 `Label` 的源头** —— 一次性脚本已删除。

### 测试

`upstream 203 / server 90 / pool 184 / panel 24 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 45`，**685 通过 0 失败**；`gofmt -l` 为 0。

bug #11 改了硬冷却的落点（09:00 前 → 当天 09:00），5 个断言随之更新为
「hour ∈ {4, 9}」并注明理由 —— 这是行为变更，不是把测试改绿。

## v1.26.5

**本版 = 第三份 bug 清单（19 条）的落地修复，P1 7/7、P2 9/9、P3 3/3 全修。**

### P1（会丢数据 / 让功能静默失效）

* **1 落盘失败后状态不再重试** —— `saveLocked()` 改成返回 `error`，flusher 与 `Flush`
  失败时**回置 dirty**。此前先清脏标记再落盘，一次瞬时失败（磁盘满 / rename 跨设备 /
  权限）之后要等到下一次状态变更才重试，而 APK 场景进程随时被杀 —— 冷却截止、熔断计数、
  成本账本就永久丢了。`usage.go` 早就按这个范式修过，pool 侧没对齐。
* **2 面板 `writeJSON` 吞掉序列化错误** —— 面板那份是漏改的副本（server 包已按 B11 修过）：
  marshal 失败仍 200 + 0 字节，前端 `r.json().catch(()=>({}))` 把它吞成 `{}`，
  页面「没报错但什么都没变」。
* **3 模型级阻塞判定不分域** —— 新增 `ModelBlockedForRealm`，handler 传入本次解析出的
  `realm`。此前一个 `global:xxx` 请求即使所有 global 号都被该模型冷却挡住，也会因为
  某个 CN 号「没被冷却」而判为未阻塞 → 503 `no_healthy_account`，客户端按「服务端过载」
  无限重试，而正确处置是换模型（400 `model_unavailable`）。
* **4 末端「等级闸门」兜底用全池判定** —— 改成 `ModelDeniedForAllAccountsInRealm`，
  与 `/v1/models` 那边的分域口径一致。
* **5 积分包两套 remain/size 口径** —— `CreditPackages` 删掉内联 switch，改用
  `packageRemainUsed()`（补回「remain > size 钳制」与「CycleUsed 反算 remain」两条），
  面板「积分构成」与「账号余额」不再互相矛盾。
* **6 `scheduler.New` 漏了 GrowthHours 默认值** —— 其余五个槽位都有、唯独它没有，
  空值时 `nextFire(now, nil)` 返回零时间被跳过，成长任务**永远不排程且无日志**。
* **7 单任务入口没有 ctx / 中止标记** —— `accountTaskAuto` 补 `clearAborted` +
  `watchAbort(r.Context().Done(), uid)`：客户端断开后长流水线（mp 45~55s/条 × 最多 10 条）
  尽快退出并释放 per-account 锁，不再让用户重试全撞 409。

### P2（行为不一致 / 边界错误）

* **8 web 域请求的 Origin/Referer 硬编码 CN 域** —— 新增 `webOrigin(a)`，profile 与
  ClaimReward 都改用它。国际版号此前因来源域与目标域不一致被拒（global 号昵称永远
  同步不上、领奖走 Web 降级路径失败）。
* **9 `ClaimRewardMP` 用类型断言** —— 改 `errors.As`（任何一层 `%w` 包装都会让断言
  失败 → 400 时不再降级到 Web 领奖端点）。
* **10 登录完成时 `expiresIn` 缺失把过期时间写成「现在」** —— `NeedsRefresh` 恒真 →
  每个 chat 请求都先打一次 refresh。改成 `ExpiresIn > 0` 才写。
* **11 签到账号间节流不可取消** —— 新增 `RunCheckinNowCtx(ctx)`，调度器 `runBatch`
  传 ctx，面板手动入口走 `RunCheckinNow()`（Background）。`sleepCtx(Background, …)`
  的 `return` 死代码随之消失。
* **12 跳过名单 `Until` 零值永久跳过** —— 零值视为已到期并清条目（手改 / 旧版本写入 /
  写入中途断电都会留下这种条目，7 天自动放回的承诺会失效）。
* **13 单号签到把幂等「已签到」当错误文案回前端** —— 改回「今天已签到」，其余错误照常回显。
* **14 手动全量签到日志文案不符** —— 删掉「（含猫猫旅行）」，改为提示旅行是独立排程。
* **15 前端读取后端不存在的 `file_error`** —— 该分支恒为 undefined（后端删文件失败
  直接 500 且不出池），删掉。
* **16 暂停中的账号在冷却期显示「解冻」** —— 按钮优先级改成先判 `paused`（「恢复选号」），
  再判 `frozen`。此前点一下会把暂停状态和全部冷却一起清掉。

### P3

* **17 领奖后不刷新池内积分** —— 新增 `refreshCreditsAsync()`，领奖成功后异步拉一次
  `UserResourceDetailedWithExpiry` 写回池内，面板不用再等 5 分钟。
* **18 面板自动加载的重试次数永不重置** —— 成功加载时 `loadTries = 0`。
* **19 连登管家日志用完整 uid** —— 统一 `logfmt.Label(uid, nick)`，按 uid8 grep 不再漏行。

### 测试

`upstream 203 / server 90 / pool 184 / panel 24 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 45`，**685 通过 0 失败**；`gofmt -l` 为 0。

三个「全禁用」排程用例补了 `GrowthDisabled: true` —— bug #6 修好之后成长排程有了默认
时点（01:00），不关它这些用例的「不应排程」断言自然不成立。

## v1.26.4

**本版 = Bug 清单（B1–B15）的落地修复，15 条全修。**

### 高

* **B1 打 tag 时发布流程必定失败** —— CI 从 `cmd/server/main.go` 里 grep `appVersion`
  取版本，而该值在 v1.26.3 之后是 `dev`（真版本由 `-ldflags -X` 注入）：`TAG=1.26.4`、
  `SRC=dev`，一致性断言必然 `exit 1`，Release 永远建不出来；"断言二进制含版本串"
  也是 grep `dev`，任何二进制都命中，等于没校验。改成两个 job 都读仓库根 `VERSION`，
  构建补 `-ldflags "-X main.appVersion=$(VERSION)"`，并自动识别 Go 模块目录。
* **B2 点"停止"后，排队中的重启任务会把网关重新拉起** —— `restartGateway` 投递给静态
  单线程 `boot` 的任务只检查 `alive()`：旧进程已被 `killProc` 杀掉 → 判定"没有存活进程"
  → 直接 `startGateway()`。此时 Service 已 `stopSelf()`，新进程没人看门狗、没 wakelock、
  没 alarm，成了占着 7863 的孤儿。现在 `boot` 任务执行前检查 `userStop`，
  `startGateway()` 入口也加了一道。

### 中

* **B3 硬冷却被模型级 429 缩短并降级** —— `CooldownSoftForModel` 的"无重置时间"分支
  是**赋值** `e.until = now.Add(d)` 且无条件 `coolKind = CoolSoft`：硬冷却到次日 04:00
  的号会被 6004 砍成 10 分钟、提前回池继续撞 402，而 `reviveCoolingLocked` 只认
  `CoolHard`，状态机此后错位。补上与 `CooldownSoftRate` 相同的守卫，并改成"只延长"。
* **B4 配置写空串启动失败，"空值回落默认"是死代码** —— `ParseDuration("")` 先返回
  invalid duration，后面那段 `if x == "" { 默认值 }` 永远走不到。四处（`degrade_cooldown`
  / `degrade_cooldown_max` / `breaker_cooldown` / `breaker_cooldown_max`）的回落全部
  **提到** ParseDuration 之前，与 `soft_rate_max` 口径一致（空回落、非法报错）。
* **B5 面板 api_key 注入靠 400ms 硬延时** —— 写完 `localStorage` 睡 400ms 就 reload，
  低端机首帧慢时 reload 抢在写入生效前 → 面板 401，点"重载面板"又是同一条竞速。
  改成 `evaluateJavascript` 回调里**回读校验**，确认值一致才 reload；失败重试 3 次
  （每次 300ms），仍失败在状态条明说"自动登录失败"。
* **B6 常驻图层是 check-then-act** —— `installOverlay` 加 `synchronized`：主线程与看门狗
  线程都会经 `holdWake()` 走到这里，最坏情况加两个 1×1 悬浮窗、静态字段只记住后一个，
  前一个再也 `removeView` 不掉（WindowManager token 泄漏）。
* **B7 日志配额按字符算** —— `line.length()` 是 UTF-16 字符数，中文日志每字符写 3 字节
  UTF-8，`LOG_PUMP_MAX=2MB` 实际能落 6MB；而翻代判断用的是真实字节，两处口径不一致，
  2MB/4MB 边界行为会跳变。改成按实际写出的 UTF-8 字节数累计。
* **B8 降级构建不更新 versionCode，装机不升级** —— 无 aapt2 时复用上一版清单只改
  `versionName`，`versionCode` 还是旧的，覆盖安装会被系统当成"版本没变"。
  新增 AXML 版本号改写：解析 AXML 的 resource map，定位
  `android:versionCode`（0x0101021b）的 int 属性**原地改写 + 回读校验**，失败即非 0 退出
  （宁可不产出，也不产出半正确的包）。本版实测：`versionCode` 从 **21 → 12604**。
* **B9 `.tmp/` 里的构建产物被推到公开仓库** —— tar 排除清单补 `./.tmp`，根 `.gitignore`
  补 `.tmp/`（原有 `*.tmp` 只匹配后缀，匹配不到目录）。

### 低

* **B10 `appLog` 翻代失败后日志无界增长** —— `renameTo` 的返回值此前没看，失败时仍往
  原文件追加，512KB 上限失效。现在检查返回值，失败则原地截断重写并记一条原因。
* **B11 `writeJSON` 吞掉 marshal 错误** —— 序列化失败仍 `WriteHeader(200)` 再写 0 字节，
  客户端拿到"200 空响应"。改成 marshal 成功后才写状态码，失败回 500 并记日志。
* **B12 面板里点外链会在 WebView 里跳走** —— 覆写 `shouldOverrideUrlLoading`：
  只有面板地址放行，其余交系统浏览器。此前一跳出去 `panelLoaded` 仍是 true，
  `tick()` 不会再把面板拉回来。
* **B13 加权抽签的 `maxCredits` 基准与注释不一致** —— 截断用全集 max、抽签用子集 max，
  子集里最高 credits 的号被 `minPickGap` 排除时基准变小、credits 权重被放大。
  改成把全集 `maxCredits` 传进 `pickWeighted`，两阶段基准统一。
* **B14 上游不发 `[DONE]` 时被丢弃的 tool_call 没有日志** —— `dropTruncatedToolCalls`
  返回丢弃数，`Aggregate` 有丢弃时打一条 WARN（带 id / model / finish_reason / saw_done）。
* **B15 算不出速率却打成 `0.0tok/s`** —— 同一列同一语义（无观测）不能有两种表示，
  改成保持 `-`，与 `toks` 缺失同口径。

### 测试

`upstream 203 / server 90 / pool 184 / panel 24 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 45`，**685 通过 0 失败**；`gofmt -l` 为 0。

## v1.26.3

**本版 = ISSUES-2026-10-19.md（19 个 issue）的落地。**
P0 1/1、P1 5/5、P2 10/10 全部关闭；P3 三个合集（17/18/19）里挑了高价值项修完，
剩余项在文末「未做」列明。

### P0

* **ISSUE-01 示例配置与 Docker 镜像开箱启动失败** —— `config.example.json` 的
  `listen: ":7863"` + `api_key: "CHANGE_ME"` 正好撞上 v1.26.1 加的守卫（非回环 +
  占位密钥 → 拒绝启动），照文档"三步启动"必然 EXIT=1。改法：
  ① 示例配置改成 **`127.0.0.1:7863` + 空 key**（裸机默认安全，直接能跑）；
  ② 新增 `docker/entrypoint.sh`：容器里没有显式配置时自动生成随机 `WB2A_API_KEY`
  并把监听面设为 `0.0.0.0:7863`，`ENTRYPOINT` 改走它。
  实测：示例配置启动成功，`/healthz` 返回 503（无账号）而不是崩溃。

### P1

* **ISSUE-02 凭据散落** —— ① 签名口令文件优先读 **App 私有目录**里的
  `wbapi.kspass`（0600 真生效），工作区 `.kspass` 降为兜底，已迁移；
  ② 发布脚本 的 tar 排除 `.kspass`，扫描规则新增"疑似口令文件内容"；
  ③ token 优先取 `GITHUB_TOKEN` 环境变量，走文件时打警告。
* **ISSUE-03 `state.json` 损坏静默清零** —— 解析失败时另存 `state.json.corrupt-<unix>`
  并打 **ERR** 日志再以空状态启动（此前静默 return，5 秒后 flusher 把空状态写回，
  冷却/熔断/成本账本/credits 全部不可恢复）。
* **ISSUE-04 全量签到无节流** —— 加 `checkinAccountDelay = 800ms`（与 travel/activity
  同口径），46 号部署不再 92 个请求连发把自己打进 WAF 冷却。
* **ISSUE-05 版本三处不一致** —— 新增仓库根 **`VERSION`** 作为单一版本源：
  服务端重编 与 打包脚本 都从它注入 `-X main.appVersion=`，`appVersion` 从
  `const "1.13.0-panel"` 改成可注入的 `var`；打包脚本 校验清单 `versionName`
  与 VERSION 一致，不一致直接失败。
* **ISSUE-06 匿名可读面** —— `/healthz` 匿名只返回 `{"ok":…,"service":…}`；
  计数与 `realm_servable` 只在带正确 Bearer 时返回（运维脚本不受影响），
  完整数据本来就在要鉴权的 `/status`。实测：匿名 `{"ok":false,"service":"workbuddy2api"}`，
  带 key 才有 healthy/total。

### P2

* **ISSUE-07 `max_body_mb: 0` 契约不可达** —— 改 `*int` 三态：`null`=默认 64、
  `0`=**真的不限制**、负值=报错。另两项（`idle_weight_per_hour` / `header_timeout_seconds`）
  的注释改成"0 = 回落默认"，不再声称可关闭。
* **ISSUE-08 导入伪造一年有效期** —— 缺 `expires_at` 时写 `now+1h` 并打日志
  （此前写 `now+365d`，token 过期后永不刷新，只能等 12153 三振禁用）。
* **ISSUE-09 auth 读访问器用写锁** —— `AccessTokenValue`/`DomainValue`/
  `RefreshTokenValue`/`Realm` 全部改 `RLock`（写方仍是 `Lock`）。
* **ISSUE-10 SSE `data:` 口径不一致** —— 抽出 `ssePayload()`，统计层与透传层共用；
  `data:{...}` 形态不再"成功但 0 token"。
* **ISSUE-11 长任务裸 sleep** —— 新增 `internal/panel/cancel.go`：按账号登记取消标记 +
  `sleepAB()` 可中断睡眠；`accountTaskAutoAll` 在 ctx 结束时给账号打标记，
  mp 事件节流（45~55s/条）与 accept 回读等待都改成可中断，断连后尽快放锁。
* **ISSUE-12 归档查询全量扫描** —— 文件名按 (日期, 序号) **数值倒序**读，凑够 limit 即停；
  最终结果仍按事件时间排序（mtime 失真/同秒轮转都不影响正确性）。
* **ISSUE-13 热点 O(N)** —— 未做（见「未做」）。
* **ISSUE-14 列模型用了会改选号状态的 `Pick`** —— global 分支改成
  `AvailableUIDsForRealm()[0]` + `AuthByUID`，与 CN 分支对齐；看一眼 `/v1/models`
  不再影响后续 LRU 与闲置权重。
* **ISSUE-15 成长排程未接线 + 死路由** —— 选了「接线」：`main.go` 补
  `sch.SetGrowthHook(pn.RunGrowthQueueOnce)`；`panel.routes()` 注册
  `POST /panel/api/tasks/scan_all`、`POST /panel/api/tasks/run_queue`、
  `GET /panel/api/queue`、`GET /panel/api/school/vouchers`（纯 API，不依赖已下线的 UI）。
* **ISSUE-16 测试工程化** —— 部分做：node 探针改成真跑 `node --version`（Android 上
  LookPath 找得到但执行不了，此前 15 个前端测试全红）。夹具路径与 `-race` 见「未做」。

### P3（选做）

* **ISSUE-17** 部分：travel / 签到的 `time.Sleep` 改 `sleepCtx`。
* **ISSUE-18** 全部：Go 二进制 argv 补丁 的 `already-patched` 措辞改准确；
  `probe_max_tokens.py` 示例地址改 `127.0.0.1`；`Dockerfile` 补 `cmd/trial`；
  `.dockerignore` 补 `*.apk`/`*.idsig`/`*.keystore`。
* **ISSUE-19** 部分：`login.sh` 落盘 auth 显式写 `realm`。

### 未做（明确记录，不假装完成）

* **ISSUE-13**（可用集短 TTL 缓存、`ModelLockView` 聚合）—— 需要先有 CPU profile 基线，
  盲改容易引入一致性问题。
* **ISSUE-16** 的夹具路径改造与 CI `-race` job —— `-race` 需要 cgo/交叉工具链；
  夹具路径改动面大（十几个测试文件）。
* **ISSUE-17 其余**：`validUID`/`validImportUID` 去重、`runExpertBatch` 失败计数、
  `panel.models` 上游超时、`ring` 按频道分配、`exploreLast` TTL、流内 error 帧喂 WAF、
  时区口径统一 —— 都是"改对了没人看得出来、改错了要排查半天"的类型，单独排期更稳。
* **ISSUE-19 其余**：`portUp` 外部实例 PID 校验、保活开关 UI、`networkSecurityConfig`、
  `onTimeout` SDK 断言、`cmd/signin` 的 `isAlready` 判定、`cmd/credit` 口径复用 ——
  多数要动 Android 清单（当前构建链无法重编二进制清单）。

### 测试

`upstream 203 / server 90 / pool 184 / panel 24 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 45`，**685 通过 0 失败**；`gofmt -l` 为 0。

## v1.26.2

**本版 = 第三份代码审查报告（CODE-REVIEW-REPORT.md）的落地修复。**
4 条 P0、8 条 P1、8 条 P2 全部处理，脚本类 4 条修 3，观察项 4 条修 3。
其中 P0-1/P0-2/P0-3 都是「静默把健康号弄坏」这一类，用户侧表现是"明明有号却 503"。

### P0（4/4）

* **P0-1 客户端断连被记成「账号连败」，健康号 5 次即降权** —— Agent 场景频繁取消长任务时，
  `r.Context()` 取消落进「网络层抖动」分支 → `NoteFailures` 连喂 5 次 → 账号降权 10 分钟。
  现在传输层错误分支**最先**判 `r.Context().Err() != nil`：不换号、不罚号，只记
  `OutcomeInterrupted` 并终止轮转。
* **P0-2 12153 单次即永久禁用，绕过三振规则** —— 聊天主路径与 token 刷新路径原本直接
  `Disable`，而保活路径早就改成「连续 3 次才判死」。现在两处都改 `NoteSessionDead`，
  第三次才禁用并打 ERR 日志。一次网络抖动不再把号打进冷宫。
* **P0-3 短冷却覆盖长冷却：零积分账号 10 分钟后回池继续撞 402** —— `Cooldown` 与
  `CooldownSoftRate` 此前无条件改写 `until` 与 `coolKind`。现在两条入口都加**单调性**：
  未到期的 `CoolHard` 不被 `CoolSoft` 缩短或降级，冷却只允许延长。
* **P0-4 `auth_dir` 配错时启动把 state.json 清空** —— `filepath.Glob` 对不存在的目录
  不报错、只返回空列表，于是「扫到 0 个账号」被当成「账号全被删了」，credits / 冷却 /
  熔断计数 / 成本账本一次性清零并落盘。`SyncToDir` 现在遇到「扫到 0 个但池内非空」
  直接 WARN 并跳过剔除。

### P1（8/8）

* **P1-5** 已核实**不是缺陷**：`candsAll` 在代码里是成本分层**之后**的集合
  （`cands = cands[:0]` 后只回填 `ws` 的元素），LRU 兜底不会捞到收费号。未改动。
* **P1-6** 等权重洗牌的「并列」判定只比 `ws[0]`：权重 `[5,3,3,1,1,1]` 时判成"无并列"→
  不洗牌 → 字典序截断饿死靠后账号。改成对**全体**权重判重。
* **P1-7** 用量小时桶永不按时间折叠（只在 >40 万桶时触发）→ 每 30s 全量重写 `usage.json`
  的 O(n) 写放大。补「每小时最多折叠一次」的触发。
* **P1-8** `flush` 在写盘**之前**就清 dirty，失败后不再重试（磁盘满/权限/rename 跨设备
  即静默丢一整天用量）。改成失败时把 dirty 放回去。
* **P1-9** `Auth.Nickname` 真实数据竞争（写加锁、读全裸）→ 新增 `NicknameValue()`（读锁），
  并把 server/pool/scheduler 里 55 处直读改成走访问器；`auth.mu` 换 `sync.RWMutex`。
* **P1-10** `/v1/chat/completions` 请求体无上限 → 新增 `server.max_body_mb`（默认 **64**，
  0 = 不限制保留旧语义），超限回 **413 request_too_large**。
* **P1-11** 余额刷新每号一个 goroutine（46 号 = 46 路并发打上游）→ 加 `sem=3` 并发闸门。
* **P1-12** 并发保存配置会互相覆盖同一个 `path.tmp` → `saveConfig` 加包级互斥。

### P2（8/8）

* **P2-13** 空模型名写进 `modelCooldowns[""]` 会让 `modelExempt()` 恒真、带偏 `/healthz`
  的 `ServableForRealm`。`CooldownSoftForModel` 补守卫（但**不整函数 return**——无重置
  时间那条路本来就是账号级软冷却，早期改法会把正常冷却一起关掉，已修正）。
* **P2-14** `SaveAtomic` 静默丢弃 auth 文件里的未知键 → 先读回原文件再覆盖已知键。
* **P2-15** `accountRemove` 先出池再删文件，删失败则账号重启后"复活" → 改成先删文件、
  成功才出池，失败回 500 且保留账号。
* **P2-16** 全仓 `gofmt -l` 归零（此前 import.go 等 15 个文件不合格式）。
* **P2-17** 三处文档注释错位（`RestoreFromSnapshot` 贴在 `Acquire` 上、`Acquire` 贴在
  `startFlusher` 上、`Add` 贴在 `load` 上）已归位。
* **P2-18** 删死代码 `tierDeniedLocked`。
* **P2-19** 模型目录缓存过期瞬间的惊群 → 拉取路径加互斥 + 锁内二次检查。
* **P2-20** 启动兜底日志打错错误对象（打的是原始的 not-exist，不是 WriteDefault 的失败原因）。

### 脚本（3/4）

* **S-21** 签名口令以 `pass:xxx` 进 argv（`ps` 可读）→ 改 `--ks-pass file:` 临时文件（0600，
  退出即删）。
* **S-22** Go 工具链源码补丁 的退出码检查是死代码（`set -e` 下 python 非零直接终止脚本，
  后面的 `[ $? -eq 0 ]` 永远执行不到）→ 改成 `if ! python3 ... then` 包住并给出友好提示。
* **S-23** 密钥/token 进日志：`run.sh` 改打**指纹**（sha256 前 8 位）；`cfg_val` 的键名
  改走 `sys.argv`（不再拼进 python 源码）；`login.sh` 不再打 token 前缀。
* **S-24** 发布脚本 的 `mask()` 改走环境变量 + python（不再把 token 拼进 sed 表达式，
  也不让 sed 命令行进 `ps`）；`git fetch` 补认证头（仓库转私有后不会静默失败）。

### 观察项（3/4）

* **观察项 2** `checkListenKey` 挪到 listen 归一化**之后**，并对空 `listen` 给出明确报错
  （原来空值会先被当成"对外地址"要求密钥，随后以 `missing port` 失败，信息错位）。
* **观察项 3** `reqlog` 加 `closed` 标志，`Close` 后 `enqueue` 直接丢弃（不再往死通道里塞）；
  同时把「配置上启用」与「当前还能写」拆成 `configured()` / `enabled()`，`Close` 之后
  `ReadArchive` 与 `Snapshot` 仍正常工作。
* **观察项 4（未改）** `LoadBinds` 的 SCAN+逐 key GET 在绑定数上百时可能超时并返回部分
  结果（启动期粘性恢复静默缺失）。改成 MGET 需要重写批处理与错误语义，留待下一轮。
* **观察项 1（未改）** `X-Domain` 头传的是完整 URL 还是纯域名需要实测上游行为，不盲改。

### 测试

`upstream 203 / server 90 / pool 184 / panel 24 / session 20 / redisstore 6 / reqlog 7 /
auth 27 / usage 14 / scheduler 65 / cmd-server 45`，**685 通过 0 失败**。

顺带修了两处测试自身的问题：
- `TestCooldownHardDoesNotAdvanceSoftStreak` 原本断言"软冷却覆盖硬冷却"（正是 P0-3 的
  病灶），改成断言新的单调语义。
- `TestChatSessionDeadDisables` 原本断言"单次 12153 即禁用"，改成断言三振才禁用。
- `frontend_test.go` 的 node 探针改成真跑一次 `node --version`：Android 上 `LookPath`
  能找到但执行不了（私有目录里的二进制需 linker 代跑），此前 15 个前端测试全红。

## v1.26.1

**本版 = 第二份代码审查报告（CODE-REVIEW-2026-10-19.md）的落地修复。**
7 条高危全修、9 条中危全修、6 条低危全修。其中 **H1 是上一版我自己引入的真 bug**
（防重入标记写在值类型 map 的副本上，等于没写），本版改成指针 map 才真正生效。

### 高危（7/7）

* **H1 面板 OAuth 轮询的「认领」标记从未写回** —— `logins` 是 `map[string]loginSession`
  （**值类型**），`sess.consumed = true` 只改了栈上副本，defer 里复位同样写副本。
  上一版加的防重入因此形同虚设。本版把 map 改成 `map[string]*loginSession`，
  改的就是 map 里那一个（并发两路 poll 现在只有一路进完成路径）。
* **H2 `run.sh stop` 1 秒后无条件 `kill -9`** —— 服务端要 `Flush()` + `Shutdown(5s)`
  排空在途 SSE，1 秒就强杀会把最后一次落盘抢走（冷却时间/计数/用量丢一截）。
  改成最多等 8 秒，超时才强杀，并区分「优雅退出 / 强制终止」两种提示。
* **H3 「重启网关」不等旧进程退出** —— `destroy()` 是异步的，代码把「句柄清空」当成
  「进程已死」，新进程必然 `bind: address already in use` 退出，只能等看门狗 10s 一拍。
  新增 `restartGateway()`：先捕获旧句柄 → 杀掉 → **后台线程** `waitFor(4s)` → 再拉起
  （不阻塞主线程，避开 ANR 窗口）；`onStartCommand` 的 restart 分支改走它，且不再
  被后面的 `if (!alive())` 判成「外部实例」。
* **H4 面板首屏加载失败后永不重试** —— 原来固定 1500ms 硬加载，而 `onPageFinished`
  连 WebView 错误页都会回调 → 被记成「已注入」，之后再也不试。改成由 tick 里真实
  的端口探测驱动（`panelLoaded` 只在真落在面板地址上才置真），并补 `onReceivedError`
  把失败交回 tick 重试（上限 30 次）。
* **H5 Redis 异步写按 QPS 堆积 goroutine** —— 改成**有界队列 + 固定 worker 池**：
  入队成功即保证执行（`Close` 排空），队列满（1024）则丢弃并计数（`Dropped()`），
  关停后提交的直接丢弃。不再有「请求数 × 等待时间」个 goroutine。
* **H6 `login.sh` 路径穿越 + token 文件权限** —— uid 加白名单（`[A-Za-z0-9_-]`，
  长度 ≤64）后再拼路径；落盘改 `os.open(..., 0o600)` + tmp→rename，与 Go 侧
  `SaveAtomic` 的 0600 口径一致。
* **H7 默认「全网卡监听 + 空密钥」** —— 三道一起改：
  ① `Default().Listen` 从 `":7863"` 改成 **`127.0.0.1:7863`**（默认只给本机）；
  ② `normalize()` 新增 `checkListenKey()`：非回环监听 + 空/占位密钥（`test_key`/
  `CHANGE_ME`）**直接拒绝启动**并给出生成命令；
  ③ `config.example.json` 与 APK 内模板改成 `CHANGE_ME`，`GatewayService` 的
  随机 key 替换同步覆盖两个占位符；报错文案不再教用户 `cp config.example.json`。

### 中危（9/9）

* **M1** `rebuild.sh test` 透传 `go test` 的退出码（原来是 `tail` 的 `$?` + 无条件 `exit 0`）。
* **M2** Go 工具链源码补丁 第 3 步的锚点跟随安装前缀，并在替换后断言
  `wb2apiResolvConfPath()` 真的被调用（否则 exit 1）——自定义前缀下不再静默失效。
* **M3** 面板 `tick()` 加可见性闸门：`onStop` 停、`onStart` 恢复（`tickQueued` 防重复投递），
  后台不再每 2 秒发 socket connect。
* **M4** `ReviveJobService.onStartJob` 的网络探测与写日志挪到后台线程，返回 `true`
  由 `jobFinished` 收尾（主线程不再做磁盘 IO）。
* **M5** 会话粘性命中加续期节流（`minTouchInterval = 5s`）：5 秒内的重复命中不再拿写锁、
  不再打一次 Redis 写。
* **M6** `watchdog.sh` 外部实例分支重置 `fail=0`（否则外部实例一挂就按历史次数退避）。
* **M7** 面板样式注入 的 `re.sub` 改用 `lambda m: block`（CSS 里的反斜杠
  不会再被当转义模板解释）。
* **M8** APK 降级路径的版本串正则改成通用的 `x.y.z`（任意位数），并支持
  `OLD_VERSION` 环境变量消歧 —— 升到 `2.0.0` / `1.100.0` 不会再中断构建。
* **M9** 签名口令不再硬编码：`WB2API_KS_PASS` 环境变量 → `$WS/.kspass`（已 gitignore）→ 报错。

### 低危（6/6）

* **L1** `versionCode` 由 `versionName` 派生（`major*10000+minor*100+patch`），不再手工同步。
* **L2** `BootReceiver` 去掉 `QUICKBOOT_POWERON`（非受保护广播，exported=true 下任何应用
  都能触发前台服务启动）。
* **L3** 去掉 `MIXED_CONTENT_ALWAYS_ALLOW`（面板只连 127.0.0.1）。
* **L4** `task_common.py` 的 `AUTHS` 改成 `WB2A_AUTH_DIR` → 脚本同级 `../auths` → 旧路径兜底。
* **L5** `tasksScanAll` 加 4 路并发闸门并尊重请求取消（不再按账号数无上限起 goroutine）。
* **L6** `restartRequiredFields` 改成**真差异**：只有值真的变了才提示需要重启
  （此前恒返回全量清单，改个热生效字段也喊重启，狼来了）。

### 测试

`upstream 203 / server 89 / pool 184 / panel 24 / session 20 / redisstore 6 / reqlog 7 /
cmd-server 全绿`，0 FAIL。
配置默认值变更导致 3 个断言同步更新（`listen` 默认值、`WriteDefault` 生成值、
目录错误文案）。

## v1.26.0

**本版 = 第三方代码审查报告（CODE-REVIEW.md）的落地修复。** 4 条高危全修，10 条中危修 10，
9 条低危修 8（L1 保留，见下），并新增 6 个回归测试。

### 高优先级（全部修复）

* **H1 非流式把上游 error 帧吃成「假 200 成功」**（`internal/upstream/sse.go`、`internal/server/handler.go`）
  * `Aggregate` 现在识别 `{"error":...}` 帧并返回 `*upstream.ErrorFrame`，不再合成
    `content:""` + `finish_reason:"stop"` 的空成功响应。
  * handler 用 `FrameKind` 分类后走与流式路径**同一套**账号处置：6004 冷却、内容审核 400、
    11158 等级负缓存；请求级错误（内容拦截/上下文超限/参数非法/图片无效）直接终止轮转，
    不再伪装成 503「服务端过载」让客户端无限重试。
  * 后果链被切断：此前一个正在限流的号会被 `NoteSuccess` 洗成健康号、11102 负缓存被清、
    粘性把会话钉死在它身上，后续每轮继续失败。
* **H2 Activity 销毁后 tick 仍在跑 → `RejectedExecutionException` 崩掉整个进程**（`MainActivity.java`）
  * `onDestroy` 补 `ui.removeCallbacksAndMessages(null)`（先停自投递，再关线程池），
    补 `web.destroy()`（WebView 持有 Activity，不 destroy 就永久泄漏）。
  * `probePort()` 的 `probe.execute()` 包 try/catch：线程池已关时吞掉，绝不让主线程崩
    —— 主线程崩会把同进程的 `GatewayService` 一起带走。
* **H3 `startGateway()` 无互斥 → 两个 Go 进程、孤儿占着 7863**（`GatewayService.java`）
  * `startGateway()` / `killProc()` 改 `synchronized`，入口加 `if (alive()) return;` 二次检查；
    `selfHeal` 退避醒来后再查一次 `alive()`。三条路一起堵住「主线程 + 看门狗同时拉起」，
    也就堵住了「P1 变孤儿 → 界面永久显示『运行中（外部）』→ 点停止杀不掉」。
* **H4 成本账本把「上游没给 credit」记成「免费」，6 小时把该模型流量压到一个号**（`handler.go`）
  * `usageCreditTotal` 增加存在性校验（`usage["credit"]` 不存在或非数字 → `ok=false`），
    与流式路径的 `*float64` 判存在性口径对齐。

### 中优先级（10/10）

* **M1** 一键完成全部：HTTP 超时 5min → **15min**（mp 9 条 × ~50s ≈ 8min + expert_5 等，
  原来必然 504，且超时后后台还持着 per-account 锁 → 重试全撞 409）。
* **M2** `StreamHint` 区分「写客户端失败」与「读上游失败」：新增 `errClientWrite` /
  `errUpstreamRead` 两个哨兵。上游中途 RST 现在**补一帧 error + [DONE] 收尾**再返回，
  客户端不再拿到悬挂流；handler 不再把上游故障记成「人走了」，改为 `NoteFailures` + 502 观测。
* **M3** Go 工具链源码补丁 加 `set -eu` 并检查 rt0 补丁的 python 退出码（此前锚点未命中被静默吞掉，
  之后编出的二进制 argv 错位、启动即退且无提示）。
* **M4** 打包脚本的运行时源码替换改为 `trap ... EXIT INT TERM HUP` 还原（此前中途打断
  会把源码树永久停在「未打补丁」状态）；缺备份文件时前置报错。
* **M5** 复用上一版 `classes.dex` 前校验 `apk-src/java/**` 指纹（`.java-src-hash`），
  源码改过就**直接失败**，不再产出「新版本号 + 旧 Java 代码」。
* **M6** 面板请求体上限：`ServeHTTP` 统一 `MaxBytesReader(32MB)`，JSON 接口再收紧到 1MB
  （`limitJSONBody`），导入文件 `io.LimitReader` + 413。
* **M7** 单任务入口与「一键全部」共用 `taskDone()`（已领取 **或** 已达标未领都跳过），
  不再在「已达标未领」时把整条动作链重跑一遍。
* **M8** `models()` 的 `hiddenTier` 现在真的自增；全部模型被等级闸门隐藏时返回
  **200 + 空列表 + 说明**，而不是误导性的 503「请先添加账号」。
* **M9** 重新注册 `GET/POST /panel/api/tasks/skip`（跳过名单 + 尝试型开关的唯一入口），
  并把 409 文案里「任务中心勾选」改成实际的 API 调用方式。
* **M10** `loginPoll` 加 `consumed` 认领标记：并发轮询不再重复执行完成路径
  （`Pool.Add` / `SaveAtomic` / 签到 / 余额刷新各跑两遍）。

### 低优先级（8/9）

* **L2** `function.name` 为空串不再占住「首片已出」名额（否则真名会被后续分片删掉）。
* **L3** `repairFrame` 在分配合成 `tool_calls` index 之前先并入本帧的真实 index，
  避免合成调用与真实调用撞 index 被当成「同 index 后续分片」。
* **L4** SSE 接受 `data:{...}`（冒号后无空格）。多行 `data:` 合并仍按行处理（见「已知限制」）。
* **L5** `ensureConfig` 读 assets 循环到 EOF（此前单次 `read()` 超 8KB 就截成半截 JSON）。
* **L6** 发布脚本 建仓探测的 `curl` 加容错（`set -eu` 下网络抖动会无自述地中断）。
* **L7** `probe_active.py` 读 auth 文件显式 `encoding="utf-8"`。
* **L8** `task_common.py` 兜住 `{"data": null}`（新号无连登数据）。
* **L9** `ReenableIfCredits` 的注释从「调用方必须已持锁」改成「本函数自己取锁，别持锁调用」
  ——原注释会诱导后人写出自死锁代码。

### 已知限制（本版未改）

* **L1** 上游吐若干帧后直接断连（无 `finish_reason`、无 `[DONE]`）时，正文的 `finish_reason`
  仍是 `stop`。OpenAI 协议里没有「半截」这个语义，强行改成 `length` 是撒谎；本版只保证
  **客户端能看出是上游断流**（error 帧 `upstream_read_error`），不改写正文的收尾原因。
* **L4 的多行 `data:`**：一个事件里多条 `data:` 行仍未按空行合并（按行当独立事件）。
  上游实测未出现该形态；如出现需把读循环改成「按空行分帧」。

### 打包

* 打包脚本 新增 **无 aapt2 降级路径**：探测 `aapt2 version` 失败时，复用上一版 APK 的
  清单与资源，只重编 `classes.dex` 与 `.so`，并把 AXML 字符串池里的版本串**等长就地改写**。
* 打包脚本 的 `R8`/`SIGNER` 支持双路径探测（私有工具目录 → 系统包目录）。
* `javac` 的 `gen/.../R.java` 改为按存在与否决定（降级路径下没有它，Java 源码只引用 `android.R.*`）。

### 测试

新增回归：`internal/upstream/sse_errorframe_test.go`（5 个：error 帧不再假成功、正常流不受影响、
`data:` 无空格、上游断流补 error+[DONE]、客户端写失败可识别）、
`internal/server/usagecredit_test.go`（1 个：credit 缺失/为 null/为字符串都不记账）。

全绿：upstream **203**、server **90**、pool **184**、panel **24**（+15 node 依赖 SKIP），0 FAIL。

## v1.25.0

* **rc=141（SIGPIPE）根治完成 —— Java 侧修复这次真正编进 dex 了**：
  * `GatewayService.pump()`：超限后只把管道**读空**、不再落盘、**绝不关读端**（循环只在 EOF 结束）；
    日志轮转阈值 4MB → **2MB**（与 pump 上限对齐，彻底消灭 2~4MB 死区）；
    `exitMeaning` 补 `rc=141` 人话解释。
  * Go 侧 `signal.Notify(SIGPIPE)` 兜底继续生效（管道被关也只返回 EPIPE，进程不死）。
  * 验证：新 `classes.dex` = 43,616 字节，内含 `rc=141` / `EPIPE` / `SIGPIPE` / `LOG_PUMP_MAX`；
    APK 内 `versionName` 已改为 **1.25.0**（AXML 字符串池按 UTF-16LE 原位同长度替换）。

## v1.24.9

* **修「看门狗拉不起网关，rc=141（信号 13 = SIGPIPE）」**
  * **根因（代码级）**：`GatewayService.pump()` 把网关 stdout 灌进 `server.log` 时，写满 **2MB
    就 `break`** 跳出 try-with-resources → BufferedReader 被关闭 → **管道读端消失**；而 Go 对
    stdout/stderr 写 EPIPE 是**直接以 SIGPIPE 退出** → exit 141。更毒的是重启路径：`bytes` 从
    `logFile.length()` 起算，文件早已 >2MB → **第一行就 break** → 每次拉起几秒内必死；而日志
    轮转要到 **4MB** 才做 → **2~4MB 区间就是"怎么拉都 rc141"**。
  * **本版已生效（进 APK 的 `.so`）**：`cmd/server/main.go` 用 `signal.Notify(SIGPIPE)` 接管该
    信号 —— 管道被关也只返回 EPIPE、进程继续跑（日志丢了也不能让服务死）。**实测**：把网关
    stdout 接到"读 1 字节就关"的管道（老代码必死），进程 **5s / 8s 后仍存活** ✓✓。
  * **源码已修、待随下一版编进 dex**：`pump()` 超限后只把管道**读空**、不再落盘、**绝不关读端**
    （循环只在 EOF 结束）；日志轮转阈值 4MB → **2MB**；`exitMeaning` 补 `rc=141` 人话解释。
    本版采用**零编译打包**：直接替换 APK 内的 `.so` 后重签，`classes.dex` 未变。
  * APK 内 `versionName` 仍显示上一版（AXML 字符串池未改写），release 与功能都是 v1.24.9。

## v1.24.8

* **修「换境外代理后 CN 模型报 503 no_healthy_account」的误诊**（用户实测：hint 里明明
  `healthy=3`、`realm_healthy=1`，却报"没有可用号"）。真相是**传输层失败**：号选出来了，
  但请求连不上上游（`copilot.tencent.com` / `codebuddy.cn` 是境内服务，境外出口连不上），
  网关一个 HTTP 响应都没拿到，末端于是退回默认的 `no_healthy_account` —— 语义完全错，
  把人引去查账号。
  * 新增末端分支：`code == no_healthy_account && lastErr != nil && 非上游 *Error` →
    **502 + `upstream_unreachable`**；`message` 带上游 base 与实际错误（折叠空白 + 截断），
    `gateway_hint` 明确写「cn 上游是境内服务：换了代理/VPN 出口就用境内出口跑 cn 模型，
    或改用 `global:` 模型配 global 号」，并保留池子实况。
  * 顺带把 hint 里的 `realm_candidates` 改名 `realm_healthy`（它没算积分保底，不能宣称"候选"）。
  * 测试：新增 `internal/server/transport_err_test.go`（域→base 映射、传输层文案折叠/截断）；
    `TestChatTransportErrorDoesNotPenalize` 断言更新为 502 + `upstream_unreachable` + 文案含
    上游 base。全绿：server **89 PASS**、pool 184、upstream 198、panel 24。

## v1.24.7

* **修「`global:` 模型列表里留着、一发就 503」**（用户贴出的自解释 hint 直接定位）：
  hint 显示 `healthy=3, model_cooled(gpt-6-astra)=2, realm=global | 第三个号 ok` ——
  两个 **global 号**早被判定"等级不支持该模型"，而池里还有一个 **CN 号**等级未知，于是
  v1.24.4 的「全池」判据放过了它；可 `global:` 前缀的模型**永远选不到 CN 号**（选号带
  realm 谓词），客户端挑中必然失败。
  * 等级闸门改为**分域判定**：新增 `ModelDeniedForAllAccountsInRealm(model, realm)` ——
    CN 条目只看 CN 号、global 条目只看 global 号；该域没有账号 → 不下结论（保守不变）。
    `/v1/models` 与面板模型页两条路径都改用它。
  * 503 hint 增加域信息：逐号标出 `uid/realm`，并给出 `realm_candidates=N`；该域一个候选
    都没有时明确写 `no candidate in realm global (cross-realm accounts are not selectable for it)`。
  * 测试：`internal/pool/modeltier_realm_test.go`（global 域两号已知不支持 → 隐藏；CN 域
    等级未知 → 不隐藏；无账号的域 → 不下结论；两域事实互不影响）。
    全绿：pool **184 PASS**、upstream 198、server 87、panel 24。
  * 实测：临时实例打 `global:gpt-6-astra`，hint 中出现
    `realm_candidates=0; no candidate in realm global (cross-realm accounts are not selectable for it)` ✓。

## v1.24.6

* **让「503 no_healthy_account」自己讲清原因**（用户实测：反复 503，而 hint 只有一句
  "check /status"，等于没说）。现在这句 hint 会带上**池子实况 + 每个号的状态与剩余时间**：

  ```
  ... no healthy account available in pool; check /status or retry later
      [pool: total=3 healthy=1 cooling=1 degraded=1 paused=0 disabled=0 in_flight_full=0
       model_cooled(gpt-6-astra)=1 realm=cn | u1a2b3c4:cooling 2m30s, e5f6a7b8:degraded 8m, c9d0e1f2:ok]
  ```

  域不可服务时照旧前置 `realm cn has no servable account (cn=..., global=...)`。
  * 顺带核实「在途名额泄漏」的怀疑：**没有泄漏** —— 轮转循环外有 `defer` 统一 `Release`、
    循环内提前释放走 `releaseHeld()`（handler.go:593-605 / 883），所以这类 503 属真实瞬态
    （号在冷却 / 连败降权 / 满载），会自愈；现在能一眼看出是哪个维度、还要等多久。
  * 验证：起临时实例（7999，独立 state）实打一次 chat，返回体的 `gateway_hint` 里确实出现
    `[pool: total=0 healthy=0 cooling=0 degraded=0 paused=0 disabled=0 in_flight_full=0
    model_cooled(gpt-6-astra)=0 realm=cn | ]` ✓（用户 7863 全程未碰）。

## v1.24.5

* **修「模型等级不支持，却被报成 503」**（用户实测："你改成 503 了"）：
  v1.24.2 把 11158 归类成"模型级避让"后，**第二次请求就不会再打到上游了** —— 该模型已被
  (账号,模型) 负缓存避开，末端 `lastErr` 为空、拿不到任何上游原文，于是退回默认的
  `503 no_healthy_account`，把"你的等级不够"读成了"服务端过载"。
  * `BlockModelBackoff` 的 reason 分开记：11102「模型不存在」 vs 新增
    `upstream.ModelNotAllowedReason = "11158 model not allowed for account type"`；
    `BlockModelClear` 两种前缀都清（6004 有自己的上游重置墙钟，仍不动）。
  * 末端两处收紧：① `modelBlock.Reason` 以 `11158` 开头 → `code` 换成精确的
    **`model_not_allowed_for_account_type`**（仍 400、明确不可重试）；② 全池被等级闸门
    判定"用不了该模型"但本轮一个上游请求都没打 → 直接给精确 code + 400，不再退回笼统 503。
  * 测试：`internal/pool/modelblock_reason_test.go`（11158 reason 保留 / 两个号都挡才报模型级
    阻塞 / 清 11102+11158 两种前缀 / 6004 不被误清 / 负缓存与等级事实组合判定）。
    全绿：pool **183 PASS**、upstream 198、server 87、panel 24。

## v1.24.4

* **修「账号用不了的模型照样显示在模型列表里」**：上游模型目录（CN `/console` 与 global `/v2`
  同构）**不提供任何权限/等级字段**（`upstream.ModelInfo` 全字段核对过；账号 profile 只有
  uid/nickname），此前网关把平台全量目录直接透出 → 免费档账号照样看到 `gpt-6-astra` 这类
  只对高等级开放的模型，挑中必失败（还要吃一条 503）。
  * **做法（从报文里学事实）**：11158 报文里明确写着
    `model [gpt-6-astra] is not allowed for user type [personal_free_user]` →
    据此记下 (账号→等级) 与 (等级→该模型不可用)，落盘到与 `state.json` 同目录的
    `model_tier.json`（独立文件，不动 state schema）。
  * **只在事实确凿时隐藏**：当且仅当**池内每个账号**都能被判定"用不了该模型"，
    才从 `/v1/models` 与面板模型页摘掉它；任一账号判不出来（等级未知且无该号自己的记录）
    → 保持可见。宁可多显示一个，也不把一个其实能用的模型藏起来。
  * **面板**：模型页新增开关「显示等级不支持的模型」（`GET /panel/api/models?all=1`
    保留并打 `tier_denied` 标记），提示栏显示「已按账号等级隐藏 N 个」。
  * 测试：`internal/pool/modeltier_test.go` —— 无事实不隐藏 / 只有部分账号等级未知不隐藏 /
    池内全部判得出来才隐藏 / 别的等级的事实不影响本池 / 落盘与重启恢复。
    全绿：pool **181 PASS**、upstream 198、server 87、panel 24。

## v1.24.3

* **修「点了解冻没效果」**（用户实测）：`Pool.Revive`（面板「解冻」按钮，`POST
  /panel/api/accounts/{uid}/revive`）清了 disabled / paused / 账号冷却 / 软限流退避 /
  模型级冷却 / sessionDeadFails / fails / retryCount / 熔断 —— **偏偏漏了连败降权的两个字段**
  `consecutiveFails` 与 `degradeUntil`（`internal/pool/entry.go` 第 245/249 行）。
  而 `entry.healthy()` 在 `degradeUntil` 未到期时恒为 false → 面板提示「已解冻」、号却依然
  不可选（healthy 计数仍是 0，账号行仍挂「连败降权 · 剩余 xx」）。这两个字段还会落盘
  （`persist.go`），**重启网关也甩不掉**，只能等 10 分钟 ~ 2 小时自然过期。
  * 修复：Revive 与 NoteSuccess 口径对齐，一并清 `consecutiveFails` / `degradeUntil`
    （Revive 的语义本就是「运维无条件恢复」）。
  * 回归测试 `internal/pool/revive_degrade_test.go`：连败到阈值 → 断言 healthy=0 →
    Revive → 断言字段清零且 healthy=1。**撤掉修复该测试即 FAIL**（已验证），pool 包 179 PASS / 0 FAIL。

## v1.24.2

* **修「API 返回给 agent 的 JSON 里满屏转义符」**：上游错误体本身就是一份 JSON 文档，
  此前按「原文透传」整段塞进 `error.message` → 客户端看到的是
  `"message":"{\"code\":11158,\"msg\":\"...\"}"` 这种一坨反斜杠。现在把 body 压成
  **一句话**（新增 `internal/upstream/errbrief.go`：优先中文 `displayMsg`，非 JSON 体
  折叠空白 + 按 rune 截断），并把 `code` / `requestId` / 本地化文案改成**并列结构化字段**：
  ```json
  {"error":{
    "message": "当前账号类型暂不支持该模型。 ｜ model [gpt-6-astra] is not allowed for user type [personal_free_user]（上游 code=11158）",
    "type": "api_error", "code": "model_not_allowed_for_account_type",
    "upstream_code": "11158", "upstream_request_id": "3c1e...",
    "upstream_display": "当前账号类型暂不支持该模型。", "gateway_hint": "..."}}
  ```
  原文信息一个不丢，转义符一个不留；`content_blocked` / `image_invalid` / `bad_params`
  三条早退路径同样改用摘要。
* **11158「该模型不允许当前账号类型」单列**：以前落进通用错误 → 客户端按 503 无限重试。
  现在：该号对该模型走 (账号,模型) 负缓存避让、继续轮转别的号；全池都不行时返回
  **400 + `code=model_not_allowed_for_account_type`**（不可重试语义），文案说清"账号等级不支持"。
* **选号失败时 hint 带域信息**：请求的 realm 无可用账号时附加
  `realm global has no servable account (cn=true, global=false)` —— 单域部署里
  「池子没号」与「你要的这个域没号」一眼可分，不再都报一句笼统的 no_healthy_account。
* 测试：新增 `internal/upstream/errbrief_test.go`（真实 11158 体 / 嵌套形态 / HTML 体 /
  截断 / 误判防护）。全绿：上游包 **319 PASS**、server **102 PASS**、面板 **37 PASS**。

## v1.24.1

* **修「装完新版后调用任何模型都 503，跟着连败降权」** —— v1.24.0 的回归，真凶定位到字节级：
  APK 里的 Go 进程跑在自己的沙箱目录下，**读不到宿主 App 的安装前缀**；Java 侧
  （`GatewayService`）是靠环境变量 **`WB2API_RESOLV_CONF`** 把它自己写的
  `files/gateway/resolv.conf` 传进去的。曾出现过源码里「读该环境变量」的
  定制补丁丢了，而工具链源码补丁只补回了「硬编码路径替换」→ v1.24.0 的 `.so` 固定去读
  宿主的私有路径 → **App 内 DNS 全挂 → 上游全失败 → 全 503**，随后三个号被连败降权
  （阈值 3 次；降权时长 10 分钟 ~ 2 小时，见 `defaultDegradeCooldown`）。
  * 证据：两版 `.so` 对照 —— v1.23.0（好用）含 `WB2API_RESOLV_CONF` **1 处**，
    v1.24.0（坏）**0 处**；两版其余 DNS 字符串一致。
  * 修复：`dnsclient_{android,unix}.go` 的 resolv.conf 路径改为
    **环境变量优先 → APK 固定私有路径 → 宿主安装前缀 → `/etc/resolv.conf`**。
  * 该补丁已**写进工具链源码补丁**（幂等），重装工具链后再跑一次即可复原，不会重演。
  * 实验验证：`WB2API_RESOLV_CONF` 指向坏 DNS 文件 → 解析按预期失败；指向好文件 → 立刻成功。

## v1.24.0

* **合并上游 main `6b31db6`**（本地此前停在 `8461419`，净变化 6 文件 +295/−4）：
  * **修线上 11133**：出站请求体里 `function.name` 为空（含纯空白）的 `tool_call` 一律剔除
    —— 上游对这类条目直接判 `11133 model_param_invalid`，带不带配对结果都会被拒。
    新增 `internal/upstream/tool_pairing.go`(+30) 与配套测试(+91)
  * **`prompt_cache_key` 回退**：没有 `conversation_id` 的客户端（Anthropic / Claude Code 这类）
    此前会退化成「每账号一个常量 key」，同账号所有客户端抢同一个前缀缓存槽；现在回退到会话 key
  * **积分到期提醒卡片默认可见**：修 issue #137/#145 的「卡片 hidden → 检查按钮也看不见 → 死锁」，
    进页面即用 `/overview` 快照渲染（零上游请求），「检查」降级为逐包明细的增强入口
  * 新增 `internal/panel/frontend_test.go`(+103)
* **配置表单 ⇄ CFG_MAP 一致性**：v1.23.0 删掉配置页「成长任务自动执行 / 执行时点」两行后，
  `CFG_MAP` 里还留着这两个键，被上游的 `TestConfigFormMatchesCFGMap` 抓出来 → 一并清掉
* **APK 打包降级**：`android.jar` 缺失时，aapt2 的框架表改用系统 `framework-res.apk`、
  **复用上一版 `classes.dex`**（Java 源码零改动），并跳过 javac/d8 与看门狗自检。副作用：APK 的
  `compileSdkVersion` 元数据记为 36（跟着设备框架）而非 35，其余（minSdk 24 / targetSdk 34）不变。
  ⚠ 改 `apk-src/java/**` 之前必须先补回 `android.jar`（脚本已用源码指纹挡住这种误用）。
* **Go 工具链 rt0 补丁修复**（不影响产物）：工具链重装后丢了 rt0 补丁，`go` 全线报
  `go <自身路径>: unknown command`；用二进制 argv 补丁补回 `go`/`gofmt` 与
  `pkg/tool/android_arm64/*`，再重打源码补丁后恢复。

## v1.23.0

* **任务中心整个下线**：面板侧边栏入口、整个视图（扫描待办 / 执行全部待办 / 并发 /
  跳过名单 / 开学季券码）、对应前端逻辑（`groupItems` / `renderQueue` / `qrowHTML` / 队列轮询 /
  跳过名单）与后端路由（`/panel/api/tasks/scan_all|run_queue|queue|skip`、
  `/panel/api/school/vouchers`）**全部删除**；成长任务队列的**每日自动执行钩子**
  （`sch.SetGrowthHook`）也一并摘掉 —— 网关不会再自己去跑成长任务。
  * 连带清理：队列/券码相关 CSS（约 40 行）、券码弹窗 HTML、窄屏媒体查询里的死选择器
    （顺手补回被误删的 `.acts, .savebar { flex-wrap: wrap; }`）、配置页里已失效的
    「成长任务自动执行 / 执行时点」开关（钩子摘掉后它已经是死开关）。
  * **保留**：账号详情里的任务弹窗（全部接受 / 领取 / 一键完成可自动任务）与
    `/panel/api/accounts/{uid}/tasks/*` 路由 —— 那是账号页的功能，不属于任务中心。
  * Go 侧 `taskcenter.go` / `taskgate.go` **文件保留**（不再接线，编译时被链接器丢弃）：
    要恢复功能，从 `v1.22.1` 取回 `index.html` / `app.js` / `panel.go` / `main.go` 的对应片段即可。

## v1.22.1

* **拆掉「日志」芯片**：动作条恢复成 4 个胶囊（重启网关 / 复制密钥 / 保活设置 / 重载面板），
  日志入口与日志页（`openLog` / `tailOf` / `mask` / 复制按钮）一并删除，横向滚动容器也撤了 ——
  界面回到 v1.20.0 的样子。
  * **后端日志照旧写**（不占界面、不额外耗电）：网关 stdout/stderr →
    `files/gateway/data/server.log`（超 4MB 翻代），App 事件 → `files/logs/app.log`（超 512KB 翻代）。
    要看得走 adb：`adb shell run-as com.dsh.wb2api cat files/gateway/data/server.log | tail -80`。

## v1.22.0

* **任务中心只做"能做得了的"** —— 以前「执行全部待办」里混着一批**上游未证实能点亮**的任务
  （`Sequential_Tasks_4~7` 预留项、`black_cat` 夜猫子），跑完不完成、还天天出现在待办里，
  看起来就是"任务中心做了没用"。这次按"能做就做完、做不了就砍掉"改：
  * **尝试型任务默认不排**：动作表里本来就有 `Attempt`（"上游未证实可脚本化，跑了可能不点亮"）字段，
    但以前**只用来显示一句提示**、不拦队列。现在它是真门控，任务中心新增
    「包含尝试型任务」勾选（默认关 = 只做有把握的）。顺带把 `Sequential_Tasks_4~7`
    这批注释写着"预留/判据待解锁验证"的动作标成尝试型。
  * **反复无效的自动跳过**：某个 (账号,任务码) **连续 3 次**执行后进度没动或报错，
    就把它砍出待办并落盘 `data/task_skip.json`（**7 天后自动放回**，避免永久误判），
    不再无限重试白烧上游额度；真有一次进展则计数清零。
  * **不做静默过滤**：扫描结果里每个被跳过的任务都给一行 + **写明原因**
    （本版无自动化动作 / 尝试型 / 反复无效 + 最后一次失败原因），标题栏显示
    「N 项待办，M 项已跳过」。单任务与「一键完成」路径同样遵守该名单（尝试型直接 409 说明原因）。
  * 任务中心新增 **「清空跳过名单」** 一键重试；新接口 `GET/POST /panel/api/tasks/skip`
    （GET 看名单与开关，POST 改 `allow_attempt` / `clear`）。
  * 队列里无效项的提示带上计数：`（连续无效 1/3）`…`（连续 3 次无效 → 已跳过：不再出现在待办里…）`。

## v1.21.0

* **App 加详细日志：一页看全 + 一键复制。** 以前日志其实一直在写
  （`files/gateway/data/server.log`），但手机上没有入口、没有复制按钮 —— 等于没有日志。
  * 顶栏新增 **「日志」芯片**：**① App 事件**（系统什么时候冻我/杀我、前台服务有没有被拒
    启动、alarm 精不精确、JobScheduler 有没有触发、常驻图层有没有挂上）
    + **② 网关日志尾部**（任务中心执行了什么、上游回了什么，全在里面）。
  * **「复制全部」** 一键复制，且**自动脱敏**（`Bearer …` / `wb2api-…` / `sk-…` 一律打码），
    可以直接贴给作者。
  * App 事件单独落盘 `files/logs/app.log`（超 512KB 翻代，跨重启保留）；网关日志超 4MB 翻代；
    日志页只读**尾部**（512KB / 600 行，走 `RandomAccessFile`），不整读，不会 OOM。
  * 动作条改**横向可滚**：芯片再多也不会被窄屏裁掉。
* **「执行过了，但还是未完成」现在有判据**（面板）：队列单项结果会直说进度有没有动 ——
  `✅ 进度 +1` / `⚠️ 进度未变化：上游没有计入这次行为（可能未到结算时间），建议过几分钟再扫一次`
  / `✓ 已领取` / `，还差 N 次`。以前只印一个进度快照，"跑完进度没动"和"没事可做"看起来一模一样。
  * 实测（临时实例 + 坏 token 假账号）：`level=err`、message 带账号名与上游 401 ✓

## v1.20.0

* **「任务中心 → 执行全部待办」点了没效果？现在它会告诉你为什么。** 以前队列路径把每个
  账号的拉取错误**静默吞掉**，无待办时统一回一句「全部账号没有待办任务」，前端还弹成**绿色 ok**
  —— 拉取失败看起来跟"没事可做"一模一样，这就是"点了没效果"的来源。
  * 服务端新增诊断账 `queueDiag`：分别统计 **拉取失败（带账号名 + 上游报错）/ 每日锁定 /
    已领取 / 本移植版暂无自动化动作 / 不参与账号（停用·global·企业版）**，拼成人话回给前端。
  * 响应新增 `level`：`err`（确实出问题 → 前端弹红）与 `ok`（单纯没事可做）分开。
  * 面板同步：「扫描待办」把每个账号的 `growth_error` 渲染成**红行 + 原因**
    （以前完全不显示，扫描"看着啥事没有"）；错误行支持自定义标题，上游回 HTML/换行压平成一行。

## v1.19.0

* **治"启动一会就连不上、必须把 App 拉回前台"**。这个"拉回前台就好"是关键判据：进程没死，
  是被**冻结**了（被杀的话看门狗 10 秒就拉回来了；被冻则连看门狗线程一起停摆）。
  * **常驻图层**：1×1、全透明、不接收触摸的悬浮窗。系统按进程**可见性**分级 —— 有可见窗口的
    进程不会被判成缓存态，也就不会被 app-freezer 冻住。需授予「显示在其他应用上层」，
    没授权就静默跳过（功能照旧，只是可能再被冻）。
  * **Wi-Fi 高性能锁**：屏灭后 Wi-Fi 省电/休眠会掐掉从电脑连过来的连接（127.0.0.1 不受影响）。
  * **冻结自检**：看门狗发现心跳断了 30s 以上 → 记下「系统冻了我 N 秒（HH:mm 恢复）」，
    顶栏显示「冻过 N」。没 root 时这是唯一能拿到"谁冻的、冻多久"的证据。
* **「保活设置」按钮**（原「省电白名单」）：缺哪补哪，按 省电白名单 → 常驻图层 → 精确闹钟
  的顺序引导，一次点一下；顶栏实时显示 `省电✓ 图层✓`。

## v1.18.0

* **图标换成 WorkBuddy 新图**（800×800 源图 → 五档 mipmap 48/72/96/144/192 全做齐）。
  为了不依赖 PIL/ImageMagick，自写了纯标准库缩图器 `patches/make_icons.py`
  （面积平均 + 预乘 alpha，半透明边缘不发黑）。
* **修一个差点白干半天的构建坑**：打包脚本里 `aapt2 compile --dir res`（相对路径）
  编译的是构建目录里那份陈旧副本。症状是"换了图标没变化、
  新增资源目录不生效"，而且**一声不响**（`set -e` 也救不了"成功编译了错误的目录"）。
  现已改成绝对路径 + 构建前清副本 + 存在性断言。
* **被杀防治再加一层 + 把"谁杀的"记下来**：
  * 第五层兜底 `ReviveJobService`（JobScheduler，15 分钟周期、`setPersisted`，
    系统托管、重启手机仍在）—— alarm 与 job 是两套独立调度机制，互为补位。
  * `stopWithTask="false"` 显式声明 + 补 `onTaskRemoved`：任务列表被划掉不再等于停服务，
    并会重挂 alarm/job；只有通知里的"停止"才真停。
  * alarm 能精确就精确（`SCHEDULE_EXACT_ALARM` + `canScheduleExactAlarms()`），
    Doze 里 5 分钟不再被拖成 ~9 分钟；未授权则自动回落，不会崩。
  * **诊断**：网关退出码翻成人话写进状态条第三行（`rc=137` = 被强杀 SIGKILL /
    内存不足或系统清后台，`rc=143` = SIGTERM 正常停止……），并跨 App 重启保留；
    顶栏新增「系统重启 N」= App 进程被系统杀过几次。**7863 再被杀，界面直接给出证据。**

## v1.17.0

* **状态判定改为按事实**（修一个我自己的设计错误）：上一版把状态词从中文状态串里猜
  （`st.contains("未启动") → 已停止`），于是运行态的 `"直接 exec pid=1234"` 猜不出来、
  服务没起来时又永远停在"未启动" → **界面不论如何都显示"已停止"**。现在服务导出机器可读的
  `statusOf()` / `reasonText()`，UI 用后台线程探 `127.0.0.1:7863` 判定，不在跑时**第三行直接写原因**。
* **前台服务类型 `dataSync` → `specialUse`**：`dataSync` 在 Android 15+ 有 6 小时/天上限，
  对 7×24 自托管网关是致命的。补 `onTimeout()` 兜底（被回收时立刻挂 5 分钟 alarm）。
* `startForegroundCompat()` 不再吞异常；`buildNotification()` 去掉主线程上的网络探针（ANR 隐患）。

## v1.16.0

* **面板手机端适配**：导航换行铺满（7 个 tab 全可见，之前 3 个 off-screen）、触控目标 ≥40px、
  固定列宽网格改可收缩（不再整页横滚）、弹层改底部抽屉、窄屏密度收紧。
  改动只在 `≤760px`，桌面端一行未动；补丁在 `patches/panel-mobile.css`（幂等注入）。
* **App 外壳重做**：配色抄面板 `:root` 暗色令牌、三行状态条、4 个胶囊 chip、2dp 加载进度线，
  WebView 关掉 `loadWithOverviewMode`（会把整页缩小，是"没适配"观感的来源）。

## v1.15.0

* **保活**：服务在跑就持 partial wakelock —— 不持它锁屏后 CPU 一进 suspend，
  看门狗线程和 Go 定时器全被冻住，症状正是"只有 App 在前台才生效"。
* 新增「省电白名单」入口（申请忽略电池优化，关掉 Doze 掐网络）。

## v1.14.0

* **看门狗**：进程级（10s tick，退避 2/4/8/16/32/60s）+ 健康级（`/healthz` 45s 无响应判僵死）
  + 系统级（AlarmManager 每 5 分钟兜底）+ 开机/升级自启（BOOT_COMPLETED / MY_PACKAGE_REPLACED）。
* 命令侧同名逻辑 `watchdog.sh`（遇外部实例只提示、绝不抢端口）。

## v1.13.0 及之前

* 安卓移植打通：Go 服务端编成 `lib/arm64-v8a/libwb2api.so` 由前台服务拉起；
  解决了 Android 上无法直接执行私有目录二进制、SELinux execve 限制、Go resolver
  读不到系统 DNS、以及 linker 代跑时 rt0 的 argv 偏移四个问题。
