# 控制器 API

[返回控制器说明](README.md)

`GET /api/version` 无需登录，受控制器来源网段限制，仅返回程序版本 `version` 和前端资源标识 `build_id`。响应禁止缓存，读取不会创建或续期登录会话。

`GET /api/about` 及 `GET /api/notices` 在相同的来源限制下允许匿名读取本控制器的内嵌信息，不接受文件路径或目标节点参数，不查询其他节点。

- `/api/about` 返回 `project`、`component`、`version`、`copyright`、`license`、`contact`、`repository`、`revision`、`source_url`、`source_archive`、`source_digest`、`build_time`、`go_version`、`os`、`arch`。构建时未提供的字段为空字符串，`source_digest` 为源码归档的 SHA-256。
- `/api/notices` 返回 `files` 和 `modules`。`files` 按相对文件名索引文本原文，`modules` 每项包含名称 `name`、版本 `version`、许可 `license`、模块地址 `url`、版本源码地址 `source` 和原文文件名列表 `files`。

以下接口由浏览器通过控制器登录会话访问，管理员、运维及只读用户均可读取。自动采集和读取指标不延长无操作登录期限。节点内部密码不提供给浏览器。

接口 | 用途
---|---
`GET /api/node?node=<节点名>&path=/api/about` | 通过已认证的内部连接读取指定节点的构建信息
`GET /api/node?node=<节点名>&path=/api/notices` | 按需读取指定节点的许可材料，不设置 `scope=management`
`GET /api/summary` | 最新样本 `latest`、当前告警 `alerts`、最多 10 条最近事件 `events`，以及缓存滚动窗口汇总 `cache_window`
`GET /api/trend` | 单个或全部节点的请求速率趋势，不包含每个历史样本的完整指标和节点状态
`GET /api/events` | 按条件查询本控制器 SQLite 事件历史，需读取权限
`GET /api/history` | 原始样本和内存中最近的事件；兼容完整历史读取，管理页面使用上述轻量接口

## 组件通信

`GET /api/communication` 仅供已登录用户使用。返回本控制器与纳管节点的最近一轮通信概况，`controller` 为本实例名称，`nodes` 按名称排序。每项包含 `name`、`component`、采样时间 `at`、当前异常 `issues` 和采集错误 `error`。控制器在内存中维护统计。未取得支持此协议的样本时，页面单独说明采集错误或缺少报告。

`GET /api/communication?node=<名称>&minutes=60` 查询选定组件的最新链路明细和最多 600 个趋势点。仅支持本控制器及已纳管的节点。时间范围为 1 至 1440 分钟，实际范围还受指标保留期及每节点 3600 个采样点限制。页面刷新只读取控制器已有样本。

- 可选参数 `metric` 指定绘图指标，支持 `rate`（默认）、`failed`、`rejected`、`retries`、`p95` 和 `offset`。例如 `GET /api/communication?node=backend-1&minutes=15&metric=failed` 读取最近 15 分钟的出站失败速率。响应中对应节点的 `stats` 为该指标的完整时段统计。速率按有效区间时长加权，时差与 P95 按有效样本平均，`clock=false` 的点不参与时差统计。
- `detail` 列出协议版本、认证模式、轮换状态、启动和实例标识、证书到期、热加载状态。`detail.auth` 提供接收端认证和防重放统计，`detail.links` 展示出站用途、对端、连接复用、TLS、签名声明、认证错误分类、时间偏差估计及误差。旧协议没有可核实的时差时保持空白。身份声明核对与双向 TLS 分开显示。
- `forward` 汇总网关对各后端的转发、重试及后台请求。主备和 Raft 的附加状态分别在 `pair` 和 `raft` 中。计数为当前进程累计值，发送与接收以字节计。
- `points` 中 `t`、外层 `at` 和 `now` 使用 Unix 毫秒。链路成功、失败以及证书到期时间使用 Unix 秒。`rate`、`failed`、`rejected`、`retries` 表示每秒出站请求、出站失败、入站认证拒绝和重试次数。`p95` 为该节点报告的各链路 P95 中的最大值，`offset` 为有效时间偏差绝对值的最大值，单位均为毫秒。无连续样本、采集中断、计数回退或启动标识变化时标记 `missing`，不跨进程计算增量。
- 通信告警归入「节点连接」。时差先扣除估算误差，再按 `rpc.clock_warning`、`rpc.clock_critical`、`rpc.clock_limit` 分级。未观测到有效校时样本时，不将缺失值视为已恢复。身份、证书、轮换、防重放容量与持续通信异常独立判断。运行总览展示当前告警和恢复事件。

节点代理依据方法、精确路径、组件类型、操作权限和管理范围选择目标。公共业务写入前重新确认管理组和主节点，节点维护、缓存、许可及运行数据按指定节点调用。操作者与角色来自当前控制器会话，内部调用重新签名。认证密码、私钥及浏览器 Cookie 不作为业务参数传给对端。节点身份或实例归属变化时，先核实更换原因和配置，确认后重启控制器重新建立身份记录。

普通读取、写入、维护任务、整轮采集分别受 `rpc.read_timeout`、`rpc.write_timeout`、`rpc.task_timeout` 和 `rpc.collect_timeout` 限制。超时、网络中断和响应认证异常不自动重发业务写入。仅明确返回 `not_master` 或 `NOT_MASTER` 时重新发现一次主节点。写入返回 `result=partial`、`committed=true` 和版本号时，已确认业务提交，需要单独核对解析发布。任务核对沿用原请求凭据，只读查询回执和已发布版本。控制器向浏览器返回组件通信错误时使用 `error_code`，组件认证失败不注销管理页面会话。

## 节点管理

- `GET /api/node-status` 返回各节点最近的指标、节点状态、最近成功采样时间和采集间隔。指定 `fresh=1` 读取实时状态。`GET /api/node-resources?node=<名称>&minutes=60` 查询资源趋势，省略节点名称读取本控制器的数据。历史范围受 `history_retention` 限制。
- 资源趋势的可选参数 `metric` 支持 `heap_bytes`（默认）、`rss_bytes`、`cpu_percent`、`goroutines`、`gc_p95_us` 和 `fd_count`。例如 `GET /api/node-resources?node=backend-1&minutes=60&metric=cpu_percent` 返回 `samples` 和对应指标的 `stats`。资源平均值按有效采样点计算，内存统计使用字节。
- 资源与通信趋势均先按完整时段计算 `stats`，再按所选指标压缩至最多 600 个绘图点。切换指标时请重新查询。`stats.metric` 为实际使用的指标，`current`、`average`、`peak`、`minimum` 分别表示当前、平均、峰值和谷值。`peak_time`、`min_time` 为对应的 Unix 毫秒时间，无有效值时为 0。最新样本缺少该指标或已过期时 `current` 为 `null`。距末次采样达到两倍采集间隔时 `stale` 为真。点带有 `break_before` 时从该点重新起线，不跨缺口插值。
- `POST /api/node-ops` 使用 `op` 选择操作。`history` 按 `node` 和 `page` 查询本控制器的操作日志，`cache` 使用 `node`、`filter`、`page` 和 `size` 查询网关缓存。两者需要读取权限。
- `cache` 可指定 `sort` 为 `hits`、`last`、`ttl`、`bytes`，`desc=true` 时降序。支持扩展筛选的网关在状态中提供 `cache_schema=2`。筛选项及返回字段见[网关 API](../gateway/API.md)。用 `filter.id` 查询完整单条应答。
- `cache_stats` 由控制器按 `node` 读取本地分钟汇总，`minutes` 为 1 至 1440，默认 60。返回的 `cache` 与趋势中的单个网关明细一致。此操作仅需读取权限，不会主动发起解析或扫描缓存。
- `preview` 使用 `nodes` 和 `action`，动作包括 `refresh`、`pause`、`resume`、`maintenance`、`clear`。维护使用 `reason`、`until` 和 `auto`，清理使用 `filter`。返回各节点操作 `id`、`impact`、`risk` 和预计清理条数 `count`。扩展预览带预计释放字节 `bytes`、故障时可用条数 `usable` 和关联别名数量 `alias_count`。指定域名或区域时可用 `filter.include_aliases=true` 包含指向该目标的别名。预览绑定当前账号和本控制器，2 分钟内有效。
- `execute` 逐个提交预览返回的操作 `id`。有风险的变更需要明确确认并提交 `confirm=true`。状态变动时重新预览。超时后用 `receipt` 和原操作 ID 核对结果。控制请求限管理员及运维用户。控制器从登录会话取得操作员。
- 清理回执按节点提供 `expected`（预计）、`count`（实际清理）、`skipped`（跳过）和支持时的 `freed_bytes`。故障模式切换导致分段清理提前停止时，`result` 为 `partial`。请先核对实际清理结果，再创建新的预览。
- `GET /api/sync-status` 的分组增加 `master`、`writable`、`reason`、`modern`、`candidates`。主节点必须确认自身角色，新版 Raft 同时检查任期、多数派和写入资格，候选与退役节点不计入在役成员。解析索引发布滞后时不会标为已同步。

### 节点存储

使用 `/api/node?node=<节点>&path=<接口>` 指定纳管后端。控制器验证节点身份，按登录账号填写 `actor`。存储维护始终在指定节点执行，不传 `scope=management`。

| 目标接口 | 方法与权限 | 用途 |
| --- | --- | --- |
| `/api/storage` | GET 管理员、运维 | 返回存储采样时间 `at`、`sqlite_version`、各库 `databases`、磁盘 `disk`、审计转存 `queue`、回执 `receipts`、告警 `alerts`、巡检 `inspections`、迁移 `migrations` 及备份 `backups` |
| `/api/storage/preview` | POST 管理员 | 传入唯一 `id`、`database`、`action`。重试隔离事件时带 `event_id`。核对预览说明和警告，保留 `token` |
| `/api/storage/execute` | POST 管理员 | 提交原参数、`token` 和 `confirm=true`。网页长按 3 秒确认。返回节点操作回执，含 `id`、`result` 和 `message` |
| `/api/storage/receipt` | POST 管理员 | 提交原 `id` 核对本控制器登记的存储操作，或在 `/api/node-ops` 使用 `op=receipt` 核对。回执不明确时禁止盲目重新提交 |

`inspect`、`deep`、`reclaim` 面向已启用的 `business`、`audit`、`raft`。`reindex` 只用于业务库和审计库。`backup` 接受 `business`、`audit`、`all`。`retry` 仅用于审计库，`archive` 仅用于业务库的冲突审计。物理库恢复采用[后端离线流程](../backend/STORAGE.md)。

普通采集只读取 `/api/status` 的 `storage` 摘要。未报告 `storage.schema=1` 的节点仍可查看基础状态，不开放存储维护，也不能作为审计恢复的确认节点。存储接口时间使用 Unix 秒，控制器节点操作回执的 `time` 与 `duration` 使用毫秒。

### 集群管理

以下操作只允许管理员使用 `POST /api/node?node=<节点>&path=<接口>&group=<管理组标识>`。浏览器只传业务字段，控制器以登录身份注入操作者，由服务端对已纳管目标签名调用。成员变更需指向当前可写的 Raft 主节点，主备切换指向需要保留的目标。原操作 ID 不得用于其他命令。

接口 | 参数和行为
---|---
`/api/ha/preview` | 传入 `target`、`page`、`size`，分页时携带原 `token`，可选 `category`、`action`（`add`、`remove`、`change`）及 `query`。查看 `can_switch`、`can_force`、`reason`、`expires` 以及两端状态和差异
`/api/ha/switch` | 传入新 `id` 和预览的 `token`、`target`、`expected`、`generation`、`revision`、`dns_revision`、`force`、`result_hash`、`receipt_hash`。强制覆盖用 `X-HM-Confirm-Primary` 传入按 URL 路径片段编码的保留节点名
`/api/ha/resume`、`/api/ha/cancel` | 传原任务 `id` 和 `task_fingerprint`，依照当前阶段续接或安全撤销
`/api/ha/audit-conflicts` | 仅查询指定主备节点最近 20 条恢复审计冲突摘要
`/api/cluster/preview` | 传 `id`、`action`、`target`，支持 `join`、`promote`、`replace`、`remove` 和 `transfer`。替换时 `target` 是已追平的非投票成员，`replace` 是原投票成员
`/api/cluster/apply` | 原参数加 `token`。新版成员管理统一使用预览和确认，控制器不转发直接调整投票成员的旧命令
`/api/ha/receipt`、`/api/cluster/receipt` | 只读核对原操作 `id`。主备要求双方共同确认，Raft 核对发起节点或同组新主，不执行写入

操作响应区分 `running`、`success`、`partial`、`unknown`、`failed`、`cancelled`。控制器独立保存节点操作日志，按 `audit_retention_days` 和 `audit_max_entries` 保留。业务写入结果不明确时，在「操作进度」使用原记录核对，控制器先按原管理组重新发现主节点，再按操作 ID、操作者和原始请求摘要查询，旧版专用操作沿用业务指纹。没有匹配回执时保留待核对状态。

集群监控覆盖主备连接、分叉、持续复制失败、积压保护、交接超时、Raft 多数派及容错余量、频繁选举、成员落后、快照、磁盘、身份、业务索引发布和健康结果过期。处理与恢复事件归入「数据同步」。


## 访问策略

使用 `POST /api/node?scope=management&node=<节点名>&group=<管理对象键>&path=/api/policies/<操作>` 访问[后端策略接口](../backend/API.md#访问策略)。控制器从会话填写操作员。普通查询、匹配、对比和检查使用读取权限。预览、提交、导出和回执核对要求管理员权限。提交前检查纳管网关和当前组后端的协议支持情况。

`stats` 由控制器汇集后端与网关数据。请求可指定 `minutes`（15、30、60、180、360、720 或 1440）、规则 `id`，或 `sync=true` 仅查看同步进度。响应包含 `backends`、`gateways`、`ready`，核对实际同步时还需比较版本、连接状态与 `pending`。

## 解析视图

使用 `POST /api/node?scope=management&node=<节点名>&group=<管理对象键>&path=/api/views/<操作>` 访问[后端视图接口](../backend/API.md#解析视图)。控制器从会话填入操作者。普通查询、检查、匹配与对比使用读取权限。导出、变更预览、提交和回执核对要求管理员权限。写入和回执核对路由到当前管理对象的可写主节点。

`query` 返回的 `samples` 是符合当前来源策略且命中相应视图的示例 IP，不采集在线客户端列表。手动解析诊断可使用该地址，运行诊断时会发起真实查询。视图的 `check`、`match` 和 `compare` 均为离线决策。

## 解析区域

浏览器使用 `POST /api/node?scope=management&node=<节点>&group=<管理对象键>&path=/api/zones/<操作>`。区域摘要、记录、关系、历史和离线检查使用读取权限，写入预览、提交、导出和回执核对要求管理员权限。主节点不可用时，仅可查看同组可用节点的数据。

`query`、`check`、`match`、`preview`、`apply` 的参数、反向区域网段和正反向记录联动方式见[后端区域接口](../backend/API.md#解析区域)。`match` 仅模拟本地匹配，不计入解析流量。由控制器填入当前登录用户作为操作员。

## 上游与转发

浏览器通过 `POST /api/node?node=<节点名>&path=/api/routing/<操作>` 提交 JSON。控制器从登录会话填写 `actor`，内部请求使用节点认证。字段及统计定义见[后端 API](../backend/API.md#上游配置与诊断)。

操作 | 路由与权限
---|---
`query` | 附加 `scope=management&group=<管理对象键>`。读取配置、历史或执行不发包的匹配预览。主节点不可用时可只读查看。核对回执的 `mode=result` 仅限管理员且发往主节点
`preview`、`apply` | 使用同一管理对象键，仅管理员可向主节点预览和提交
`stats` | 按节点查询，无需管理范围参数，所有登录用户可查看
`test`、`refresh` | 仅管理员，指定节点直接执行，不重定向主节点

`/api/summary` 提供时间 `now`（Unix 秒）与采集间隔 `interval_ms`。按管理对象汇总端点计数与直方图。转发最终结果与地址尝试分别统计。兼容读取指定后端的 `GET /api/node?node=backend-1&path=/api/upstream-stats`。

## 分类告警

`/api/summary` 的 `alerts`、`events` 与 `/api/history` 的事件均按节点和来源区分。分类事件的 `source.path` 指示处理路径。上游来源还提供 `id`、`group`、`tier`、`protocol`、`address`，其中地址仅展示主机和可选端口。

事件类型 | 含义
---|---
`cache_latency` | 网关直接命中缓存的响应延迟
`cache_pressure` | 容量使用率与淘汰速率持续同时达到阈值
`cache_hit_drop` | 可缓存请求命中率相对加权历史基线持续下降，基线在超限时保持不变
`cache_prefetch` | 成功或失败的预刷新样本充足，失败率持续超限
`cache_full` | 最近一分钟缓存整代失效频繁
`cache_outage_critical` | 故障模式下持续出现未命中请求
`cache_overload_critical` | 连续达到回源并发拒绝阈值
`local_latency` | 后端无需转发的本地解析延迟
`upstream_latency` | 后端某条上游成功请求的延迟，按 UDP、TCP 或 DoH、DoT 选择阈值
`forward_latency` | 网关转发端到端 P95 持续超过普通阈值
`forward_latency_critical` | 网关转发持续严重超限，或单次转发同时出现严重延迟和解析失败
`upstream_failure` | 同一上游的请求失败率持续超限，`value` 含该周期 `requests`、`failures`、`timeouts`
`dns_latency` | 未提供分类指标的节点整体延迟

延迟类事件在严重超限时带 `_critical` 后缀。解除事件在原类型末尾追加 `_recovered` 并保留来源。普通延迟值为 P95 毫秒上界，超过最大有限桶时使用 `over_ms` 表示下界。

网关转发事件的 `value` 对象包含转发样本数 `samples`、P95 毫秒上界 `p95_ms` 或下界 `over_ms`。因请求失败而立即触发时还包含超限失败数 `slow_failures`、严重阈值 `critical_ms` 以及可选的 SERVFAIL 来源 `backends`。不具备失败分桶的网关仍按 P95 判断，跨越阈值的粗粒度桶不作为确认超限的证据。

同一采集轮次的严重转发失败与相关错误率告警可带相同的 `incident`。仅关联网关自身及明确返回 SERVFAIL 的后端。解除事件沿用关联标识。接口分别保留各条原始数据，管理页面按标识和触发、恢复状态折叠展示。

分类计数仅用于相邻采集差分，完整历史不保留每个上游的原始直方图。

## 常用记录

通过 `POST /api/node?scope=management&node=<节点>&group=<管理对象>&path=<路径>` 访问[后端常用记录接口](../backend/API.md#常用记录管理)。`/api/common_records/query` 的列表、详情、历史、解析关系和关联清单使用读取权限。`export`、`link_export`、`ids`、`selection`、`link_ids`、`link_selection`、`candidates`、`candidate_ids`、`recycle`、`result` 仅限管理员。`/api/common_records/preview` 和 `/api/common_records/apply` 需要管理员权限。控制器按登录会话设置操作者，管理写入路由至主节点。

域名编辑器通过 `has_common` 判断是否显示常用记录入口，选择时按类型分页查询。`recent` 只传当前管理对象、登录用户和记录类型下最近使用的 ID。预览时显示受影响的关联、视图和项目，状态发生变化导致原预览失效时需重新确认。提交响应丢失后，用同一操作 ID 和预览摘要向主节点核对 `result`，避免重复写入。

完整配置继续使用 `/api/state`，导入文件由 `format` 和 `common_records` 组成。`POST /api/common_records/import/preview` 也支持传入 `node`、`group` 和 `data` 读取完整导入预览。

## 控制器备份

仅管理员可访问。查询参数 `node` 和 `group` 分别来自 `GET /api/sync-status` 的管理对象 `anchor` 和 `key`。写请求使用 JSON，浏览器仅调用本控制器。时间字段为 Unix 秒，执行历史沿用审计的 Unix 毫秒。

接口 | 用途
---|---
`GET /api/backups` | 兼容读取计划、清单和目录，`compact=1` 返回精简状态
`PUT /api/backups/settings` | 保存完整设置与当前 `revision`，版本过期时重新读取
`POST /api/backups/run` | 可选 `note` 和 `protected`，立即备份到控制器
`GET /api/backups/file` | `name` 指定已登记文件，校验后下载。直接删除接口拒绝请求
`POST /api/backups/manage` | 使用 `op` 区分以下操作

保存设置示例

```json
{
  "revision": 0,
  "settings": {
    "enabled": true,
    "unit": "day", "every": 1, "at": "02:00",
    "weekdays": "1,4", "month_day": 1,
    "keep": 30, "pre_keep": 10, "auto_days": 0, "manual_days": 0,
    "retry_count": 3, "retry_minutes": 10, "catch_up": true
  }
}
```

`unit` 可为 `hour`、`day`、`week`、`month`。`weekdays` 使用 1 至 7 表示周一至周日。`month_day` 的 0 表示月末。`at` 使用北京时间。

`op` | 参数与结果
---|---
`list` | 返回 `job`、`files`、`total`、`matched`、`disk`、`used`、`count` 和待核对回执。`page` 从 1 开始，`size` 最多 200。支持 `search`、`kind`、`status`、`protect`、`from`、`to`、`sort`、`dir`
`times`、`history` | `times` 按 `settings` 计算未来 5 次计划。`history` 查询本控制器的备份审计，可筛选 `kind`、`status`、`search` 并分页
`inspect` | `name` 指定文件，返回来源、版本、摘要、数量和可分页检索的 `items`。`module` 筛选模块
`verify`、`verify_all`、`note`、`protect`、`zip` | 使用 `list` 返回的 `job.catalog` 作为 `token`，指定 `names`、`note` 或 `protected`。打包最多 200 份、合计 256 MB，同时最多两项
`delete_plan`、`delete` | 预览返回待删清单、预计释放空间和操作 `id`。确认后携带原 `names`、`token` 和 `id`。有效期 120 秒，确认不少于 3 秒
`scan`、`repair` | 扫描只报告目录状态。修复提交 `token` 和明确选择的 `names`，重新核对内容和归属
`upload` | 逐块上传本地文件。每块 `data` 是最多 512 KB 原始字节的 Base64，`offset` 从 0 开始，后续块带服务器分配的 `id`。后续以 `local:<id>` 引用该文件
`compare`、`diff`、`report` | `name` 为基准，`other` 为第二个文件，省略时与当前配置比较。用返回的 `id` 读取差异分页或下载 JSON 报告
`preview` | `name` 和 `scope` 指定恢复源及范围。`mode` 取 `full`、`merge` 或 `replace`。`modules` 支持 `records`、`common`、`blocks`、`routing`、`zones`、`views`、`policies`、`bins`。`keys` 指定 `inspect` 中的条目标识
`arm`、`apply`、`result` | `arm` 携带预览 `id`，高风险还需 `confirm` 为目标名称。长按 3 秒后用相同参数提交 `apply`，120 秒内有效。恢复前先保存安全备份。按原 `id` 使用 `result` 查询本次回执
`discard` | 按 `id` 清理当前登录会话的上传或预览缓存

备份和预览临时任务按管理对象与登录会话隔离。跨对象或来源未知的恢复须明确确认目标。控制器拒绝通过通用代理直接覆盖业务配置。`GET /api/summary` 的 `backup` 提供定时任务与异常摘要。

## 趋势参数

参数 | 用途 | 默认值与限制
---|---|---
`node` | 纳管节点名称 | 与 `all=1` 二选一，例如 `backend-1`，不存在返回 404
`all` | 同时读取全部网关和后端 | 仅支持 `1`，不可同时指定 `node`
`window` | 总览三项趋势的最近时长 | 与 `all=1` 同用，不能同时指定 `from` 或 `to`，正时长（例如 `15m`、`6h`），以历史保留时长为限
`points` | 每个节点的返回点数上限 | `600`，可选 2 至 1200 的整数
`from` | 起始时间，包含边界 | 结束时间减去 `history_retention`，可填写 RFC3339 时间
`to` | 结束时间，包含边界 | 当前时间，可填写 RFC3339 时间，不得早于 `from`

示例：`GET /api/trend?node=backend-1&points=600`。

单节点响应包含 `node`、`points`、降采样前点数 `total`、是否降采样 `downsampled`、`from` 和 `to`。使用 `GET /api/trend?all=1&points=600` 可一次获取全部节点，响应包含按节点名称索引的点数组集合 `series`、采集间隔 `interval_ms` 及统一的 `from` 和 `to`。

每个点包含 `time`、`qps` 及可选的采集错误 `error`。原始样本间隔达到两倍配置采集间隔时，下一个代表点携带 `break_before: true`，绘图时从该点重新起线。无数据的节点返回空数组。

超过点数上限时按连续采样桶取代表点：桶内存在采集错误时保留错误点，否则选择 QPS 最大的样本。异常桶使趋势折线中断；降采样不改变内存中的完整历史。参数格式或范围不合法返回 400，未登录返回 401。

### 运行总览

`GET /api/trend?all=1&points=600&window=6h` 读取节点趋势。响应包含 `from`、`to`、`interval_ms`、`retention_ms`、`window_ms` 和 `charts`。其中 `qps`（次/秒）、`hit`（网关命中率，百分数）、`latency`（各采集间隔的 P95 毫秒上界）均以节点名为索引。

- `overview=1` 的 `report.engine` 以每台后端名称为键，按所选时段累加相邻采样的有效增量。各项为 `local`、`authority`、`wildcard`、`cname`、`nxdomain`、`nodata` 和覆盖秒数 `seconds`。不同计数可以重叠，不能相加计算请求总量。跨进程重启、缺少必需字段及计数回退的区间不计入。
- `report.nodes` 中每台网关的 `blocked` 为时段内屏蔽请求增量，`blocked_seconds` 为该指标有效覆盖秒数。缺失或为 0 表示无有效区间。`report.clients` 汇总网关数据，其覆盖秒数为各网关覆盖秒数之和。独立接口 `/api/summary` 的 `cache_window` 仍保留网关原有滚动 24 小时统计。
- `overview=1` 的 `report.cache` 按网关名称提供缓存统计。字段 `samples`、`seconds` 表示有效采样段数及覆盖秒数，`partial` 表示时段内部分请求采样缺少扩展明细。旧网关或无有效基线时返回 `null`。
- `eligible` 是实际参与缓存查找的客户端请求数。总命中 `hits` 包含 `fresh_hits` 和 `stale_hits`，其中负缓存命中另计入 `negative_hits`。`miss_absent`、`miss_ttl`、`miss_business`、`miss_changed` 分别表示没有缓存、TTL 到期、业务到期、版本或策略变化。`bypassed` 是绕过缓存的次数。
- `merged` 表示请求合并数。`prefetch_started`、`prefetch_success`、`prefetch_failed`、`prefetch_skipped`、`prefetch_discarded` 分别统计预刷新启动、成功、失败、跳过和丢弃。`oversized`、`overload`、`stale_misses`、`evictions` 表示单条超预算、并发拒绝、故障未命中、容量淘汰次数。`delta`、`full` 和 `invalidated` 统计增量失效次数、整代失效次数、实际失效条数。
- 缓存命中延迟按采样间隔的桶增量合并，毫秒上界为 `p95_ms` 和 `p99_ms`，溢出使用下界 `p95_over_ms` 和 `p99_over_ms`。最近盘点数据在 `latest[节点名].metrics.cache_scan` 中，`at` 表示 Unix 秒，`usable` 为故障时可用条数估算。
- 增加 `overview=1` 可读取最长 24 小时的总览窗口，只返回 `qps` 和 `quality` 两组曲线。窗口长于原始采样保留期时使用分钟汇总。响应中的 `report.clients` 为网关合计，`report.nodes` 为节点统计，`report.upstreams` 在各管理对象内按组、层级和目标合并各后端的请求及延迟桶，不含引导 DNS。状态 `states` 按节点返回。质量曲线 `charts.quality` 含客户端平均延迟、客户端 P95 上界及上游平均延迟（毫秒）。分钟统计使用有效采样之间的增量，按采样结束时间归入分钟，窗口边界精度为一分钟。
- 每个序列提供 `points`、`current`、`average`、`peak` 和 `peak_time`。统计使用降采样前的有效样本。速率按时长加权，命中率按请求数加权，延迟平均值为各有效采集间隔 P95 上界的算术平均值。
- 点的 `t` 和峰值时间均为 Unix 毫秒。点值 `v` 为零时可省略，`missing` 表示无有效值，`break_before` 表示该点前有采集空档。压缩时，`qps` 与 `quality` 在点数预算内按时间顺序保留分段高低值，`latency` 取区间峰值，`hit` 按请求量加权。最新采样无效或过期时 `current` 为 `null`。
- `/api/summary` 最新样本中的 `rate_missing` 和 `error_rate_missing` 表示对应速率不可用。`p95_ms` 是当前采集间隔的延迟上界，超过最高有限桶时返回 `p95_over_ms` 表示下界。进程重启、首次采集或连续采集失败后需重新建立基线。告警和事件均含 `node`、`kind` 及可选的 `value`，事件另含 `time`。

## 缓存滚动窗口汇总

`/api/summary` 的 `cache_window` 只汇总已纳管网关提供的有效统计，不包含后端，也不依赖控制器是否已保留 24 小时历史。窗口固定为滚动 86400 秒，采样精度 10 秒。

字段 | 含义
---|---
`window_seconds` | 固定为 `86400`
`available` | 是否至少存在一个有效网关结果
`complete` | 所有纳管网关均提供有效的完整窗口时为 true
`expected` / `reporting` | 应采集网关数、提供有效窗口的网关数
`covered_seconds` | 有效结果中最短的实际覆盖时长
`requests` / `matched_hits` / `request_reporting` | 同时提供请求总量和命中数的网关窗口请求总量、命中数（十进制字符串）及网关数。分母为零时命中率不可用
`cache_hits` / `stale` | 有效网关窗口次数之和，十进制字符串；无有效结果时为空字符串
`blocked` / `blocked_reporting` | 最近 24 小时屏蔽请求总数及提供该指标的网关数。无有效样本时省略 `blocked`
`nodes` | 各网关的 `name`、`available`、`complete`、`covered_seconds` 及可选的 `reason`

窗口使用网关原始累计计数的差值计算，原累计指标保持不变。节点采集异常、结果过期、身份不符、缺少窗口、没有有效基线或格式无效时不参与求和，页面显示缺失或不可用；有效的零次仍显示为零。超过三倍采集间隔加 10 秒的旧样本失效，此阈值至少 30 秒、最多 2 分钟。网关窗口时间与本次采样时间差不得超过 1 分钟。

网关重启后覆盖不足时返回部分窗口并标明覆盖秒数。控制器重启不清除网关窗口；网关也不持久化这些统计。多个独立控制器读取同一网关时使用相同口径，具体数值随各自采集时间刷新。完整指标历史继续遵循 `history_retention`。

## 域名屏蔽

通过 `POST /api/node` 访问当前管理组的规则接口，指定 `node`、`scope=management`、`group` 和 `path`。路径为 `/api/blocks/query`、`/api/blocks/match`、`/api/blocks/stats`、`/api/blocks/preview` 或 `/api/blocks/apply`。请求字段见[后端规则接口](../backend/API.md#域名屏蔽)。控制器按登录会话填入操作员，按管理组采集网关签名统计。导出、批次、回收站、核对写入回执和变更操作仅允许管理员使用。

导出文件包含 `format`（`hmengine-dns-blocks/2`）与 `blocks`，显式保存启停状态。网页可读取版本 1 和 2，在本地解析文件后将条目发送给预览接口。`POST /api/blocks/import/preview` 保留旧版文件预览。

## 解析诊断

登录用户均可执行诊断。目标必须是当前控制器已纳管的对应组件。指定上游组或地址的手动测试在「上游与转发」单独授权。

`GET /api/diagnostics/views?node=backend-1` 返回启用视图以及后端可确定的有效来源示例。`POST /api/diagnostics` 接收以下 JSON。

```json
{
  "mode": "preview",
  "nodes": ["backend-1"],
  "names": ["app.example.com"],
  "types": ["A", "AAAA"],
  "sources": ["192.0.2.20"],
  "rd": true,
  "edns": true,
  "size": 1232,
  "do": true
}
```

- `query` 为后端真实查询，`gateway` 为网关只读检查，`preview` 为后端离线推演。每次 1 至 8 个同类节点，单个域名和来源，可选择一种类型或联合 A 与 AAAA。推演可使用多个域名、来源或 `views` 数组，全部节点的组合数总计不超过 100。`sources` 和 `views` 互斥。两者省略时按目标节点看到的连接 IP 处理。`views` 中空串表示默认视图，指定视图不验证客户端访问权限。
- 域名按 IDNA 规范化，允许 SRV 标签。PTR 可填 IPv4 或 IPv6。根域使用 `.`。`rd` 请求递归，`edns` 启用扩展，`size` 为 512 至 4096 字节，`do` 需开启 EDNS，仅表示请求 DNSSEC 信息。
- 返回 `time` 和 `rows`。按节点、名称、类型、来源或视图的顺序展开。每行含 `node`、`name`、`type`、`source`、`view`、`rcode`、`origin`、`steps`、`links`，以及适用的 `records`、`response`、`attempts`、`gateway` 和版本。`elapsed_ms` 为控制器诊断调用往返时间，批量推演按每节点整批计时。`duration_us` 为节点单项处理时间。`ttl` 是应答记录中最短 TTL，`negative_ttl` 是负应答 SOA 的有效 TTL。网关剩余 TTL 另见 `gateway.remaining`。
- 节点失败保留其他结果。`reason` 说明原因，`skipped` 表示未执行，`legacy` 表示旧接口。旧版后端仅在明确选择真实查询时调用。离线推演和网关检查不回退至实际 DNS 查询。
- 真实查询写入本控制器节点操作历史，仅记录操作者、管理连接来源、时间、节点、查询类型、耗时及结果。当前标签页保留本次登录的最近 20 次诊断，超长结果刷新后仅保留条件。退出登录清除。完整报告包含原始信息，选择脱敏导出可省略报文和处理明细并替换名称及地址。


`POST /api/diagnose` 的 `block_supported` 表示所选后端是否提供规则详情。支持时，`view` 为查询匹配的视图，`block` 为命中的规则名和规则视图，未命中时为 null。

## 操作审计

`POST /api/audit` 使用登录会话，时间范围为包含两端的 Unix 毫秒，界面使用北京时间。管理对象 `group` 来自 `/api/sync-status`。省略时仅查询本控制器记录。

```json
{"mode":"list","group":"管理对象标识","tab":"all","page":1,"size":25,"sort":"created_at","dir":"desc","filter":{"search":"app.example.com"}}
```

- `tab` 可选 `all`、`business`、`node`、`login`、`backup`。可指定 `node`，其中 `controller` 表示控制器。`filter` 支持 `from`、`to`、`search`、`actor`、`category`、`action`、`source`、`result`、`risk`、`ip`、影响数量 `min/max` 和业务版本 `low/high`。管理员可使用精确 IP 或 CIDR。
- 返回 `rows`、`total`、`counts`（总量、业务、失败类、高风险）、`sources`、`warnings` 和 `snapshot`。列表按全部筛选结果排序。`copies` 表示已读取的后端副本。`pending`、`partial`、`conflict` 标明待转存、覆盖不完整和同一标识内容冲突。控制器按会话暂存查询摘要，3 分钟内翻页携带原 `snapshot` 和 `group`。改变条件或刷新时重新获取。超出缓存容量或已过期返回 409。单页上限 200 条，汇总超过 210000 项时应缩小时间范围。
- `detail` 传入 `group`、`snapshot` 和行 `key`，可传 `page`、`size`、`kind`、`change` 和 `search`。`info` 返回存储状态，限管理员及运维用户。非管理员仅可查看本人的登录历史，隐藏管理连接来源。
- `export` 传入 `group`、`snapshot`、`format`（`csv`、`html`、`json`）、`masked` 及可选的 `selected` 行键数组，空数组导出全部筛选结果。最多同时导出两份。完整 JSON 中 `complete` 表明是否完整输出，数据源覆盖情况另见 `unavailable`。
- `restore` 附加 `group`、`snapshot`、`key` 和 `recovery`。预览传入 `mode=preview`、新操作 `id`、`expected`、`indices`、`before`，提交和回执核对分别使用 `apply`、`result`，附上 `at` 和 `token`。恢复时通过主节点复核原始事件、权限、配置版本及影响。导出和恢复仅限管理员。
- `events.db` 中的 `admin_audit`、`node_log` 与 `login_audit` 分别保存本控制器管理操作、节点回执、登录和权限事件。登录失败按分钟合并。诊断仅记录操作摘要，不持久化完整查询。运行事件中的 `audit_risk` 属于信息提示，不参与故障告警。

## 事件历史

`GET /api/events` 返回 `rows`、`nodes`、`page`、`total`，先筛选与排序，再分页。默认按时间倒序查询全部保留事件。

参数 | 含义
---|---
`q` | 匹配事件文字、节点、来源或上游地址
`node`、`level`、`category` | 对象、级别及分类，可组合精确匹配
`from`、`to` | RFC3339 起止时间，含边界
`active=1` | 只返回未恢复的告警
`sort`、`dir` | 按 `time`、`level`、`category`、`node`、`message`、`duration` 或 `state` 排序，方向为 `asc` 或 `desc`
`page`、`size` | 页码从 1 开始，每页 25、50、100 或 200 条，默认 25

`started`、`ended` 为告警触发和结束时间（Unix 毫秒）。未结束时省略 `ended`，信息类事件无持续时间。监测目标移除时以 `retired` 标明终止跟踪。

## 域名与记录

通过 `POST /api/node?scope=management&node=<节点>&group=<管理对象>&path=<路径>` 调用[后端记录管理接口](../backend/API.md#域名记录管理)。普通列表、详情、历史及解析关系使用读取权限。`/api/records/query` 的 `ids`、`selection`、`export`、`recycle`、`result` 模式及 `/api/records/preview`、`/api/records/apply` 仅管理员可用。控制器以登录会话确定操作人。提交响应不明确时，可用原操作 ID 和预览摘要向主节点查询 `result`。完整备份地址 `/api/backup` 仅供管理员读取。

控制器每分钟按管理对象查询到期情况。`record_expiring` 和 `record_expired` 是“记录到期”类提醒，不计为未恢复的运行故障。同一管理对象、记录 ID 和到期时间的每个阶段只记录一次。事件和去重记录保存在控制器本地事件库。

## 控制器公共操作

浏览器请求 `POST /api/console`，使用已有登录 Cookie 和 JSON 请求体。网页为已登录请求附加 `X-HM-Session`，值取自当前会话返回的 `diagnostic_session`。该字段仅核对页面身份，不能替代 Cookie。身份变化后返回 401，重新读取会话再继续。自动轮询不延长登录时间。

`op` | 权限 | 说明
---|---|---
`account` | 已登录 | 当前会话、角色、登录和活动时间、剩余时间
`sessions`、`revoke` | 管理员 | 查看有效会话和登录失败摘要。按 `target` 注销指定会话，或使用 `action=others` 与 `user` 注销某账号除当前会话以外的会话
`pulse`、`health` | 已登录 | 活动告警、在途任务数和按角色展示的控制器状态。`pulse` 中的 `task_version` 供页面判断是否需要更新操作进度
`alert` | 管理员 | `id` 为当前告警标识。`action` 为 `ack`、`mute` 或 `resume`。静默时 `minutes` 可取 15、60、240、1440
`search`、`links`、`detail` | 已登录 | `group` 和 `node` 分别为管理对象标识和锚点。查询字段见[联合查询](../backend/API.md#联合查询)
`check` | 管理员 | 读取选定管理对象的配置检查摘要和问题列表。网页另行合并节点及计划备份检查
`tasks` | 管理员、运维 | 返回本控制器的在途任务及最近 500 条可见操作。运维仅看本人操作，先按权限筛选再取上限
`receipt` | 管理员 | `id` 为本人管理记录的 `key`。浏览器在提交时用 `X-HM-Receipt` 传递预览指纹以便核对。节点及恢复操作分别使用原有回执接口
`report` | 管理员 | `hours` 为 1、6、24、72、168。`parts` 可选 `health`、`nodes`、`events`、`backup`、`checks`。配置检查需选定管理对象。返回 ZIP，部分内容缺失时见 `notice.json`

`tasks` 在 `items` 中以 `source` 标识来源（`active` 在途、`node` 节点、`admin` 管理审计）。可选的 `count`、`revision` 和 `pending_publication` 分别表示影响数量、业务版本和是否待发布。按操作者、管理对象和操作 ID 合并展示。`check` 指明可用的回执核对方式，核对不重放变更。

本控制器的数据与其他控制器独立。告警标记保存在本地事件库，恢复后再次触发或升级为严重告警时重新提示。报告中的节点使用代号，资源和业务状态采自生成时刻，事件最多保留所选时间内最近 2000 条，指标仅统计当前保留范围。

## 记录集与引擎指标

记录详情中的 `members` 和记录集变更通过现有域名记录接口代理，使用 `action=rrset` 预览并提交，字段见[后端记录集接口](../backend/API.md#解析引擎与记录集)。仅管理员可提交设置。健康目标授权由各后端本地管理。

运行总览和节点详情复用采集到的 `engine` 指标。上游统计的 `pool` 返回当前进程的连接池计数，控制器不会为统计发起额外 DNS 请求。`engine_certificate`、`engine_index`、`engine_down`、`engine_checks` 分别表示上游证书、索引、异常地址及检查授权提醒。

## 删除和恢复

控制器沿用上述管理代理，浏览器从当前管理组调用后端，业务变更由管理员提交到可写主节点。

- `records`、`common_records`、`blocks` 通过 `mode=recycle` 查询快照。依次用 `recover`、`recycle_restore`、`undelete` 指定 1 至 200 个互异的 `ids`，每批一起校验和提交。批量恢复沿用原范围、期限和启停状态。缺失视图、过期的启用域名或需要决定的关联请先单独处理。屏蔽规则单条恢复可传 `restore_expiry`，省略保留期限，0 表示永久，未来的 Unix 秒表示新到期时间。
- 调整各自保留期的预览返回 `cleanup`，包括原天数 `days`、预计永久清理数 `count` 及最多 200 个对象摘要 `examples`。保留期适用于整个对应回收站，清理范围变化须重新预览。
- `zones`、`views`、`policies` 和 `routing` 查询使用 `mode=deleted` 查看当前缺失对象，`mode=restored` 查看同 ID 仍存在的对象。附 `expected` 和从 1 开始的 `page`，策略的 `kind` 为 `source` 或 `domain`，转发为 `group` 或 `forward`。每个对象取审计保留范围内最近一次删除，先过滤再按每页 25 条返回 `items` 和 `more`。
- 恢复删除项时传 `event`、`target` 和相同的类型参数。区域、视图、策略使用 `action=restore_deleted`。上游组和条件转发仅传恢复依据，不能附加 `config`。后端核对原始删除事件、当前状态、身份与依赖，保留原 ID。已存在对象请先比较当前配置，再通过对象变更历史回退。
