# 网关诊断接口

网关管理 API 使用组件内部认证。其他接口见[管理接口](README.md#管理接口)。`GET /api/status` 的 `diagnostic_schema` 为 `1` 时支持以下操作。

## POST /api/diagnostics

使用 JSON 提交 `mode` 为 `gateway` 的请求。`items` 包含 1 至 2 项，每项的 `wire` 是 Base64 编码的单问题 IN 类 DNS 查询报文，`source` 为可选的模拟客户端 IP。留空按管理连接来源匹配，不允许指定视图。每个网关最多同时处理 4 个诊断请求，达到上限返回 HTTP 429。

按请求顺序返回数组。每项包括 `source`、`view`、`origin`、`steps`、`links`、`duration_us` 和 `gateway`。能够在网关确定应答时附上 `wire`。命中屏蔽时附上 `block`。需要转发时不会模拟后端答案。

字段 | 含义
---|---
`gateway.healthy`、`gateway.total`、`gateway.outage` | 心跳正常数、后端总数、是否处于故障缓存模式
`gateway.backend`、`gateway.cluster`、`gateway.candidates` | 对应后端、所属集群和预计转发顺序
`gateway.cache_version`、`gateway.remaining` | 缓存写入时的解析版本和剩余有效秒数
`gateway.negative`、`gateway.expired` | 是否为负缓存、是否使用已过期应答
`gateway.other` | 未找到精确键时的同名同类型缓存数量，补充检查超时会在步骤中说明
`version`、`policy_version`、`block_version` | 当前后端解析版本及已应用的访问和屏蔽快照标识

同名条目可能因来源、查询参数或所属后端而不同。诊断只读取当前状态，不能还原历史请求。查看和清理缓存仍须使用独立的管理接口。

## 解析引擎状态

`GET /api/status` 返回 `engine_schema=1`。`GET /api/status` 和 `GET /api/metrics` 的 `engine` 展示合并等待数 `merged`、后端尝试数 `attempts`、增量及完整失效批次 `delta` 和 `full`、按条件清理数 `invalidated`、预刷新并发 `prefetch_active`、上限 `prefetch_limit` 及跳过次数 `prefetch_skipped`。进程重启后重新计数。

心跳携带上一缓存版本，命中历史时按[变更范围](../backend/API.md#解析引擎与记录集)失效。未提供连续变化的后端仍可按整代更新。新建的地址记录集顺序、别名依赖、业务到期时间及上游组来源由后端的签名解析应答提供。

## 网关缓存管理

`GET /api/status` 中的 `cache_schema` 为 `2` 时支持下列查询、排序和清理条件。操作由控制器服务端针对单个网关签名调用。旧网关只使用其支持的参数，不能省略未识别的清理条件后继续提交。

### POST /api/cache/query

```json
{
  "page": 1,
  "size": 25,
  "sort": "hits",
  "desc": true,
  "filter": {
    "zone": "example.com",
    "source": "192.0.2.0/24",
    "state": "positive",
    "usable": "yes",
    "origin": "upstream"
  }
}
```

`size` 默认 25，最多 200。`sort` 可选 `hits`、`last`、`ttl` 或 `bytes`，分别按命中次数、最近命中、剩余有效期和计费字节数对全部匹配结果排序，`desc` 为 `true` 时降序。未指定排序时按网关扫描顺序分页。排序只保存截止请求页的排名数据，最多同时保留 2,097,152 项。检索超过 4 秒或排序范围过大时请缩小条件。每个网关同时接受两个列表查询，超过时返回 HTTP 429。

筛选字段 | 含义
---|---
`id` | 单条缓存标识，用于读取完整应答详情
`name`、`zone` | 精确域名、含子域名的区域，按 DNS 标签边界匹配
`include_aliases` | 指定 `name` 或 `zone` 时可设为 `true`，同时匹配 CNAME 链中包含目标的缓存，不可与 `id` 同用
`type`、`backend`、`view` | 记录类型、来源后端和视图，默认视图填 `@default`
`source` | 原始客户端 IP 或网络地址对齐的 CIDR
`origin` | `local` 为本地应答，`upstream` 表示使用过上游
`state` | `active` 或 `expired` 按 TTL 判断，`positive` 或 `negative` 区分正负应答，`stale` 为可在故障时使用的过期条目，`business`、`changed` 和 `denied` 分别为业务到期、已失效和规则不允许使用
`usable` | `yes` 或 `no`，当前条目能否作为全部后端失联时的候选应答
`search` | 搜索域名、来源 IP 和完整应答内容，不限于列表摘要。仅限查询

多个条件同时生效。网关按批次读取当前缓存，翻页时数据可能变化。`entries`、`total`、`expired` 分别表示扫描条数、TTL 未到期和已到期条数，`negative` 和 `hard_expired` 分别统计负缓存和业务已到期条目。`usable` 包含 `fresh` 和 `stale`，即故障时可用的有效和普通过期条目。`matched` 是所有筛选条件共同命中的条数，`items` 仅包含当前页。

条目包含 `id`、`name`、`type`、`source`、`view`、`backend`、`version`、`answer`、`aliases`、`origin`、`group` 和 `bytes`。上游组 `*` 表示涉及多个组。`truncated` 为真时可用 `filter.id` 获取完整应答。`created`、`last`、`expires` 和 `hard_until` 使用 Unix 秒，`hard_until=0` 表示没有业务截止限制。`original_ttl`、`ttl` 分别为写入时的有效期和当前剩余秒数。命中情况以 `hits`、`stale_hits` 记录，`last` 仅在有命中时表示最近命中时间。`eligibility` 返回 `fresh`、`stale`、`business`、`changed` 或 `denied`，`usable` 表示是否具备故障应答资格。列表检索不增加命中次数，不改变缓存淘汰顺序。

### POST /api/cache/preview、execute、receipt

```json
{
  "id": "clear-example-001",
  "actor": "admin",
  "filter": {"name":"target.example.com","include_aliases":true}
}
```

- 预览使用明确的筛选条件，清理全部须单独指定 `{"all":true}`。预览返回规范化的 `filter`、`token`、当前故障模式 `outage`、预计条数 `count`、预计释放的计费字节数 `bytes`、故障时可用条数 `usable` 和通过别名额外匹配的 `alias_count`。
- 执行使用相同的 `id`、`actor` 和 `filter`，附带预览返回的 `token`。有效期为 2 分钟。故障模式发生过切换即使已经恢复也要重新预览。预览后新增或替换的条目不会被删除。仅按预览当时的到期状态清理，动态可用性条件需同时满足预览与执行时的判断。
- 执行结果包含预计条数 `expected`、实际清理 `cleared`、跳过 `skipped` 和实际释放的计费字节数 `freed_bytes`。`result=success` 表示完成，`partial` 表示故障模式在执行过程中发生切换，剩余部分需重新预览。相同提交会返回原结果。
- 超时后用原 `id` 和 `actor` 查询 `receipt`。`found=true` 时返回执行结果。`found=false` 表示网关没有可核实的完成回执，不能据此判断操作失败或直接重试。回执在本机内存最多保留 30 分钟，网关重启后清空。

## 缓存采样与变更

心跳通过 `cache_schema=2` 协商策略依赖。带 `scope=2` 的签名解析回执按实际来源、查询名和别名目标、业务记录及转发决策限制有效期。旧格式保留策略版本与到期序号检查。签名心跳中的 `changes.policies` 要求按缓存条目复核访问策略。增量不能安全衔接时切换缓存代。

`GET /api/status` 与 `GET /api/metrics` 返回 `cache_detail.schema=2`。计数在进程启动后累积，按相邻有效样本取差值，重启后建立新基线。

字段 | 含义
---|---
`eligible`、`bypassed` | 参与缓存查找、绕过缓存的客户端请求
`hits`、`fresh_hits`、`stale_hits`、`negative_hits` | 总命中、有效命中、过期命中及其中的负答案命中
`misses`、`miss_absent`、`miss_ttl`、`miss_business`、`miss_changed` | 未命中总数及无条目、TTL 已过、业务到期、版本或策略发生变化四类原因
`stale_misses`、`merged`、`overload` | 故障未命中、共用查询和并发拒绝
`prefetch_started`、`prefetch_success`、`prefetch_failed`、`prefetch_skipped`、`prefetch_discarded` | 后台刷新启动、写入成功、失败、跳过及结果被丢弃次数
`oversized`、`evictions`、`delta`、`full`、`invalidated` | 单项超预算、容量淘汰、增量变更、整代切换和版本回收条数

`usable`、`expired`、`hard_expired`、`negative` 为最近一次后台盘点的故障可用、TTL 已过、业务已到期和负缓存数量，类别可以重叠。`scanned_at` 为盘点时的 Unix 秒。盘点按分片进行，约每分钟一次，并发写入时仅作为估计。命中 P95 和 P99 根据 `latency_paths` 中缓存路径的延迟桶计算。

## 集群就绪与调度

`/api/status` 返回 `ha_schema=2`。后端连接中的 `name` 为配置名，`reported_name` 为对端报告名。节点名称不匹配或同一实例重复出现时可查看 `identity_error`。不具备解析资格的后端通过心跳报告 `dns_reason`。心跳健康、`data_ready` 和最终转发 `ready` 分别统计。落后副本仍可复核不受变更影响的缓存，不能消耗新回源重试次数。回源超时和响应码不会改变心跳健康状态。
