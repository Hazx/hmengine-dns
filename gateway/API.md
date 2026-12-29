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
