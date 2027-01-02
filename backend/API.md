# 后端 API

接口使用 HTTP JSON；DNS 解析接口使用 DNS wire 格式。HTTPS 由节点配置中的证书启用。所有接口均需基于 `internal_password` 的请求认证，并返回可供调用方验证的响应签名。

# 接口清单

方法 | 路径 | 接口类型 | 用途
---|---|---|---
GET | `/api/policies/snapshot` | 解析 | 当前组访问策略快照
POST | `/api/policies/query`、`match`、`compare`、`check` | 读取 | 列表、关联、历史、导出、离线匹配与策略检查
POST | `/api/policies/preview`、`/api/policies/apply` | 写入 | 范围预览和原子提交
GET | `/api/blocks` | 解析 | 已启用的域名屏蔽规则和视图快照
POST | `/api/blocks/query`、`/api/blocks/match`、`/api/blocks/stats` | 读取 | 列表、历史、本地匹配与网关统计汇总
POST | `/api/blocks/preview`、`/api/blocks/apply` | 写入 | 变更预览和原子提交
GET | `/heartbeat` | 解析 | 网关健康、数据归属及解析版本
GET | `/api/engine/health` | 集群 | 主节点发布本组记录集检查快照
POST | `/api/resolve` | 解析 | DNS wire 请求与响应
POST | `/api/diagnose` | 读取 | DNS wire 诊断
GET | `/api/about` | 读取 | 本节点的版本、版权和构建来源，不依赖主节点
GET | `/api/notices` | 读取 | 内嵌许可文件 `files` 与模块索引 `modules`
GET | `/api/status` | 读取 | 节点、master、暂停、数据和 Raft 状态
GET | `/api/metrics` | 读取 | 请求、上游、错误和延迟指标
GET | `/api/upstream-stats` | 读取 | 本节点最近 24 小时的首选、备用和引导 DNS 统计
GET | `/api/state` | 读取 | 公共配置快照及版本
POST | `/api/common_records/query` | 读取 | 常用记录分页、关联、选择及历史
POST | `/api/common_records/preview` | 管理写入 | 校验常用记录及关联命令，预览影响
POST | `/api/common_records/apply` | 管理写入 | 按版本和预览结果提交变更
POST | `/api/preview` | 管理写入 | 校验配置并返回变更差异
PUT | `/api/state` | 管理写入 | 提交完整公共配置
GET | `/api/backup` | 读取 | 导出带 SHA-256 的配置备份
POST | `/api/backup/preview` | 管理写入 | 校验备份并预览恢复内容
POST | `/api/backup/restore` | 管理写入 | 分块上传、校验预览、凭据提交与回执核对
GET | `/api/audit?limit=100&before=时间戳` | 读取 | 兼容接口，按秒读取已归档事件
POST | `/api/audit/query` | 读取 | 查询审计摘要、明细、导出数据及存储状态
POST | `/api/audit/restore` | 管理写入 | 审计恢复预览、提交及回执核对
POST | `/api/control` | 节点控制 | 本地刷新、暂停与恢复
GET | `/api/cluster/peer` | 集群 | 已登记节点间核对身份、实际应用位置及成员配置
POST | `/api/cluster/preview`、`/api/cluster/apply`、`/api/cluster/receipt` | 成员管理 | 预览、提交及查询成员变更或领导权转移
POST | `/api/operations/receipt` | 回执 | 按原操作 ID、操作者和请求摘要核对业务写入
POST | `/api/ha/resume`、`/api/ha/cancel`、`/api/ha/receipt` | 主备管理 | 续接、取消准备及双端结果核对
POST | `/api/ha/audit-conflicts` | 主备管理 | 强制恢复时留存的冲突事件摘要
POST | `/api/ha/preview` | 主备管理 | 指定 `target`，预览角色切换、数据差异和覆盖方向
POST | `/api/ha/switch` | 主备管理 | 提交预览参数、唯一 `id` 及 `actor`，执行并恢复主备交接

所有内部组件使用相同的连接密码认证，控制器服务端再按登录用户的角色检查页面操作权限。密码只保存在节点配置文件中，修改后重启生效，不进入公共业务配置或浏览器页面。

# 域名屏蔽

规则以 `id` 标识，`name` 保存规范化的域名模式，`view` 为空表示所有视图。相同视图和模式只能有一条规则。`action` 为 `block`（默认）或仅精确匹配可用的 `allow`，`disabled` 表示停用，`expires_at` 为 Unix 秒，0 表示永久。管理字段包括 `category`、`source`、`other_sources`、`source_id`、`owner`、`remark` 和 `batch`。后端维护创建者、时间、编辑版本和统计代次。

- `POST /api/blocks/query` 默认返回当前版本、统计、筛选选项和分页结果。用 `filter`、`sort`、`desc`、`page`、`size` 指定范围，支持 25、50、100、200 条。筛选后全量排序，默认创建时间倒序。传入 `ids` 可核对已选规则在筛选范围内外的分布。
- 网关统计不可用（`sync.available=0`）时，命中次数及最近命中时间未知，不能使用 `hits`、`min_hits`、`max_hits`、`last_from`、`last_to` 筛选。部分覆盖（`sync.partial=true`）时，仅支持已上报的命中条件 `hits=yes`、`min_hits` 和 `last_from`。不可靠的筛选返回 400，列表、匹配 ID、选择核对及导出使用同一规则。时间范围两端均包含指定的 Unix 秒。
- 其他读取传入 `mode` 和查询所依据的 `expected` 版本。`detail`、`history` 按规则 `id` 读取详情或历史。`ids` 返回全部匹配标识，`export` 优先导出所选标识，否则导出全部筛选结果。`options`、`recycle`、`batches`、`batch` 和 `batch_export` 用于管理分类、来源、回收站和导入批次。
- `POST /api/blocks/match` 接收完整 `name` 和可选的 `ip` 或 `view`。有 IP 时按解析视图顺序选择。只读本地记录和 CNAME 链，无上游查询或计数。
- `POST /api/blocks/preview` 接收唯一操作 `id`、`actor`、`expected`、`action` 及操作数据。单条保存用 `save` 和 `rule`。批量指令包括 `enable`、`disable`、`expire`、`edit`、`delete`、`undelete`、`purge`，目标为 `ids`。历史恢复用 `restore` 和 `rule.id`、`event`、`before`。分类、来源和回收期限分别用 `category`、`source`、`retention`。
- `import` 和 `update_source` 使用 `import.rows`，可传 `exclude` 明确排除从 1 开始的行号。`mode` 可选 `preserve`（默认）、`add`、`explicit`、`replace`。来源更新需指定 `source`，`removed` 可选 `keep`（默认）、`disable`、`delete`。按批次操作使用 `target` 及 `batch_enable`、`batch_disable`、`batch_undo`、`batch_purge`。清理批次档案不删除规则。
- 预览提供 `blocked`、`changed`、`warnings`、`high_risk`、`changes`、`impact`、`coverage` 和导入行差异。影响与覆盖明细各展示前 500 条，总数见 `impact_total`、`coverage_total`。确认后以相同请求加上 `token` 调用 `POST /api/blocks/apply`。版本或范围改变返回 409。结果不确定时用 `mode=result`、原操作 `id`、`actor` 及预览所给 `fingerprint` 核对回执。

网关通过 `GET /heartbeat?blocks=2` 获取 `block_version` 和独立的 `cache_version`，按需调用 `GET /api/blocks?blocks=2` 获取规则及视图快照。规则只携带匹配和命中归因所需字段。`POST /api/resolve?details=1&blocks=2` 在屏蔽时通过签名响应的媒体类型参数传递命中规则。

`POST /api/resolve?details=1` 仍返回 DNS 报文，命中屏蔽时响应类型为 `application/dns-message; blocked=1`。`POST /api/diagnose?details=1` 返回 JSON，包含 Base64 编码的报文 `wire`、查询视图 `view` 和命中规则 `block`，未命中时 `block` 为 null。省略参数时保留原 DNS 报文格式。

# 内部 API 认证

基础签名适用于兼容模式和增强模式。增强模式还要求第 2 版身份声明及证书身份校验。部署和轮换设置见[组件通信与认证](COMMUNICATION.md)。

调用方发送 `X-HM-Time`（Unix 秒）、`X-HM-Nonce`（32 字节随机数的十六进制编码）及 `X-HM-Signature`（HMAC-SHA256 的十六进制编码）。服务器接受前后 30 秒内的时间戳，并使用分片有界 nonce 表拒绝重复请求；容量达到上限时拒绝新的请求，过期记录自动回收。

签名输入为以下字符串数组的紧凑 JSON 编码，UTF-8 编码及转义规则采用 Go `encoding/json.Marshal`；正文摘要为 SHA-256 的小写十六进制编码。

- 请求：`["hmengine-dns/request/1", 时间戳, nonce, HTTP方法, Host, 原始路径及查询串, Content-Type, X-DNS-Client-IP, 正文摘要]`。
- 响应：`["hmengine-dns/response/1", 请求签名, HTTP状态码, Content-Type, X-DNS-Version, X-DNS-Cluster, X-DNS-View, 正文摘要]`。

数组元素均为字符串，缺少的字段使用空字符串。响应头的 `X-HM-Signature` 绑定本次请求和响应正文，调用方先校验响应再使用结果，包括非 2xx 的业务响应。无有效签名及来源不允许等情况下可能收到未签名拒绝。此类内容不能确认为目标节点的业务结果。已确认请求签名后的时间、容量或身份异常可返回有签名的拒绝及 `error_code`。通用请求、响应上限为 8MB、16MB，特定接口执行更小的限制。

### 身份和版本协商

新版请求增加 `X-HM-Identity` 和 `X-HM-Proof`。身份字段为无填充 Base64URL 编码的 JSON，包含 `component`、`name`、`instance_id`、`boot_id`、`protocol_version`、`minimum_version`、`time_ms` 和与 nonce 一致的 `request_id`，按需携带 `cluster_id`、`target`、操作者及轮换状态。调用方已确认的目标组件、名称、集群和实例通过 `target` 传递。收到声明的目标先核对本机身份，再执行业务。响应声明使用同一请求标识及本节点身份。证明按上述字符串数组方式计算，请求包含 `hmengine-dns/identity-request/2`、请求签名和本次请求的身份字段。响应包含 `hmengine-dns/identity-response/2`、请求证明、响应签名和本次响应的身份字段。不得使用未验证的对端时钟校正系统时间。

兼容模式下双方继续校验第 1 版基础签名。收到新版身份时须验证证明并确认目标，要求新版协议时不接受无声明的响应。状态和指标的 `communication` 提供支持版本及能力。身份版本、解析消息版本和各项业务能力分别协商。

### 解析及心跳

网关使用 `acl_schema=2` 时，支持完整策略快照的后端在 `query_acl` 返回修订号和 `policy_digest`，旧请求继续获取网段列表。心跳中的 `resolve_schema=2` 表示支持新解析响应。请求 DNS 报文仍为原始 wire，最多 65535 字节。

请求 `POST /api/resolve?resolve_schema=2&details=1&blocks=2&policies=1` 可获得 `application/vnd.hmengine.dns.resolve-v2`。签名正文由 4 字节大端元数据长度、最多 65536 字节 JSON 元数据和 DNS 报文组成。元数据包括节点名、实例、集群、解析版本、实际发布修订、访问回执及适用的屏蔽命中信息。不请求新版时保持原消息格式。

### 错误处理

已认证的错误可通过 `error_code` 区分 `CLOCK_SKEW`、`AUTH_CAPACITY`、`PROTOCOL_INCOMPATIBLE`、`IDENTITY_MISMATCH`、`CLUSTER_MISMATCH`、`HISTORY_CONFLICT` 等。对端认证无法证明时，本机记录 `RESPONSE_UNVERIFIED`。详细的请求认证、重放、容量和来源拒绝按接收端指标统计。业务拒绝与连接故障分别显示。

# 配置与版本

上游组的 `servers` 是首选列表，`fallback_servers` 是可选备用列表，每个列表最多 32 项。`primary_timeout`、`server_timeout`、`fallback_server_timeout` 为正时间字符串，双层组默认分别为 `2s`、`1s`、`300ms`。未配置备用且 `server_timeout` 为空时，单次尝试使用剩余总查询时间。字段省略时由解析程序采用默认值。

```json
{
  "name": "default",
  "servers": ["https://dns.alidns.com/dns-query"],
  "fallback_servers": ["udp://223.5.5.5:53", "udp://223.6.6.6:53"],
  "primary_timeout": "2s",
  "server_timeout": "1s",
  "fallback_server_timeout": "300ms"
}
```

`/api/status` 的 `mode` 为 `standalone`、`pair` 或 `raft`，`members` 为所属组成员名，`data_hash` 为完整业务状态摘要。主备模式的 `ha` 包含 `primary`、`generation`、`read_only`、`reason`、`sync`、`revision`、`hash`、`peer_revision`、`pending` 和 `last_sync`。版本及摘要须结合组身份判断。

主备管理由管理员通过控制器调用。预览返回 `target`、`generation`、`expected`、`force`、`revision`、`dns_revision`、`result_hash`、`changes` 和双方状态 `nodes`。切换命令提交前七项，并增加 `id` 和 `actor`。`changes`、`nodes` 用于预览展示。同一请求重试使用相同 ID 和内容。任一方数据或角色在预览后变化会拒绝切换。覆盖前快照位于数据目录的 `recovery/`。

后端间的 `/api/ha/probe`、`/api/ha/sync`、`/api/ha/catchup`、`/api/ha/snapshot`、`/api/ha/snapshot/start`、`/api/ha/snapshot/chunk`、`/api/ha/prepare`、`/api/ha/install` 和 `/api/ha/finish` 使用统一内部认证，供节点探测、复制和恢复交接使用。快照采用摘要校验和分块传输，完整快照上限为 256MB。

心跳通过 `query_acl.revision` 提供解析修订号，`policy_schema` 和 `policy_version` 指示访问策略协议与快照版本。网关按组应用最新策略，`GET /api/policies/snapshot` 返回 `cluster_id`、`version`、`revision` 和 `snapshot`。快照只包含解析需要的规则、默认动作和启用的视图。未提供策略版本的后端使用原有 `query_acl.allowed_cidrs`，空列表允许所有来源。

程序版本与配置、DNS 数据版本分别管理。`/api/status` 的 `version` 返回程序版本；`/heartbeat` 的 `program_version` 返回程序版本，而 `version` 保持为解析数据版本，供网关判断缓存是否需要失效。

记录的可选布尔字段 `force_resolve` 默认为 `false`。开启后，如果为当前名称和视图选中的有效本地记录包含强制记录，本地未配置的类型返回 `NOERROR` 和空答案。CNAME 仍按其目标名称继续解析。该字段随解析配置保存，并参与缓存版本更新。

先通过 `/api/state` 读取当前配置，以其 `revision` 为提交的 `expected`。`id` 为唯一操作标识，同一操作重试时保留 ID 和内容；`actor` 为操作人。控制器会使用当前登录用户名覆盖浏览器传入的操作人。

```json
{
  "id": "唯一操作标识",
  "actor": "admin",
  "expected": 0,
  "state": {
    "revision": 0,
    "dns_revision": 0,
    "records": [
      {"id":"app-a","name":"app.example.","type":"A","value":"10.0.0.20","ttl":300,"owner":"张三","project":"办公系统","remark":"内部办公入口"}
    ],
    "zones": [{"name":"example.","view":""}],
    "views": [],
    "groups": [{"name":"default","servers":["udp://223.5.5.5:53","tcp://223.5.5.5:53","udp://223.6.6.6:53","tcp://223.6.6.6:53"]}],
    "forwards": [],
    "policies": [],
    "bootstrap_dns": ["udp://223.5.5.5:53", "tcp://223.6.6.6:53"],
    "allowed_cidrs": ["10.0.0.0/8", "127.0.0.0/8"]
  }
}
```

此接口替换完整公共配置，编辑时保留不涉及的字段。服务器生成新配置版本和解析版本；纯备注变更不增加解析版本。格式无效返回 400；版本冲突、操作 ID 内容冲突或审计积压返回 409。非 master 的公共写入返回 `not_master`、master ID 和已配置的 API 地址；集群暂不可提交时返回 503。

管理字段 `owner`、`project`、`remark` 分别为负责人、项目和备注。普通写入由服务端记录 `created_by`、`created_at` 和 `updated_at`，时间使用 Unix 秒。编辑保留创建信息。

备份恢复请求包含 `id`、`actor`、`expected` 和原始 `backup` 对象。后端重新校验备份的 SHA-256 与业务版本，恢复备份中的记录管理字段。旧版备份的原普通备注自动迁入对应记录，分类及其值在恢复时清除。

# 规则格式

项目 | 格式示例
---|---
视图 | `{"name":"office","cidrs":["10.0.0.0/8"]}`
条件转发 | `{"suffix":"example.net.","view":"","group":"aliyun"}`
上游组 | `{"name":"aliyun","servers":["udp://223.5.5.5:53","tcp://223.5.5.5:53","udp://223.6.6.6:53","tcp://223.6.6.6:53"]}`
拒绝策略 | `{"suffix":"blocked.example.","view":"","action":"refuse"}`
定向地址 | `{"suffix":"test.example.","view":"","action":"address","value":"10.0.0.30"}`
DoT 上游 | `tls://223.5.5.5:853?server_name=dns.alidns.com`
DoH 上游 | `https://dns.alidns.com/dns-query`

上游 DNS 示例统一使用[阿里云公共 DNS](https://www.alidns.com/)。条件转发示例将 `example.net.` 及其子域的查询交给 `aliyun` 上游组。

UDP、TCP 上游使用 IP 和端口。DoT 支持域名或 IP，须指定端口，可以通过 `server_name` 指定证书名称。DoH 和 DoT 的目标域名由后端独立解析，直接使用 IP 的连接跳过引导查询。

公共配置 `bootstrap_dns` 为 1 至 32 个不重复的 UDP 或 TCP 地址。仅支持数字 IP，IPv6 加方括号，省略端口时补 53。空数组或 `null` 会被拒绝。读取配置和导出备份均返回生效列表。普通写入省略此字段时保留当前配置，恢复不含该字段的旧备份时使用默认列表。

## 访问策略

管理接口统一使用 `POST /api/policies/<操作>`。先以空对象调用 `query`，取得业务 `revision`、策略 `version`、`source_default`、`sources`、`rules`、`ranges`、`views` 和 `groups`。后续请求以 `expected` 指定业务版本。

- `query` 指定 `mode=detail` 和 `target` 查看关联。使用 `mode=history` 按 ID 分页查看历史，`target=@deleted` 查询已删除规则，`target=source-default` 查询来源默认动作变更。`mode=export` 按 `kind`、`ids` 导出规则。
- `match` 接收 `ips`、`names`、`types` 数组，`compare` 可附加 `views`，空字符串代表默认视图。最多 100 个组合。可传入 `draft` 对比拟修改规则。仅推演到上游组选择，不发送查询。`check` 返回当前配置或草稿的检查项。
- `preview` 请求包含 `id`、`actor`、`expected`、`kind` 和 `action`。`save`、`import` 使用 `rules`，编辑时保留规则 ID。导入按来源前缀，或域名、匹配方式、视图和类型集合合并。重叠的非空类型集合不能重复定义同一范围。`source_default` 使用 `default` 修改来源默认动作。`enable`、`disable`、`delete`、`modify`、`expire` 使用 `ids`，`expire` 支持 `expires`（Unix 秒，0 为永久）或 `extend_seconds` 与 `anchor`，见[批量变更范围与有效期](#批量变更范围与有效期)。`restore` 按 `event`、`target`、`before` 选择历史版本。
- 核对 `changes`、`ranges`、`impact`、`warnings` 和 `high_risk` 后，给同一请求添加预览返回的 `token` 调用 `apply`。结果不确定时用 `query` 的 `mode=result`、操作 ID 和预览 `fingerprint` 核对回执。版本冲突应读取最新配置并重新预览。

规则类别 | 参数
---|---
`source` | `cidr` 接受 IP 或网段，`action` 为 `allow` 或 `refuse`。最长有效前缀优先。
`domain` | `suffix` 为名称，`match` 使用 `exact`、`sub`、`suffix` 或 `default`。域名长度优先，同名时精确或仅子域规则优先于覆盖自身及子域的规则，再比较指定视图和指定类型。空 `view` 覆盖全部视图，空 `types` 覆盖全部类型。旧同范围规则保留原顺序。
通用字段 | `disabled`、`expires_at`（Unix 秒）、`owner`、`project`、`remark`。到期后跳过该规则，继续匹配。

域名动作包括 `allow`、`refuse`、`nxdomain`（全部类型）、`nodata`、`address`、`forward`。默认动作可取前三种。指定地址时 `addresses` 为 1 至 32 个 IPv4 或 IPv6 地址，`other` 为无匹配地址时的动作，默认 `nodata`，也可用 `allow` 或 `refuse`。地址响应默认 TTL 为 60 秒，否定响应默认 30 秒，`ttl` 范围为 0 至 86400 秒。`forward` 的 `value` 为启用的上游组，仅实际转发时优先于条件转发。

## 解析视图

以下接口使用内部签名 POST，统一前缀为 `/api/views/`。首次发送空对象到 `query` 获取 `revision`、`dns_revision`、`views` 和单独的 `default`。其他操作用 `expected` 绑定业务版本。内置默认视图只用于最终回退，使用 `@default` 指定，不能编辑或排序。

操作 | 请求与结果
---|---
`query` | `mode=networks`、`records`、`links`、`history` 使用 `target` 指定视图 ID。记录查询支持 `search`、`type`、`scope`、`page` 和 `size`。历史按页返回 25 条，`target=@deleted` 查看删除历史。网段明细包含起止地址、来源限制与实际分配
`query` | `mode=suggest` 返回建议的完整 ID 顺序。各视图相互包含且无法单独排序时返回原因。导出用 `mode=export` 和可选的 `ids`，文件格式为 `hmengine-dns-views/1`，不含业务记录
`match` | `ips` 为 1 至 4096 个 IP 字符串。单个 IP 可传入 `name` 和 `type`，同时返回候选网段、来源权限、视图、实际本地匹配步骤及预计上游组
`compare` | `name` 为域名，`type` 为空或 `addresses` 时比较 A 与 AAAA，其他值按指定类型比较。`ids` 可选，未传时比较默认及全部自定义视图。对比直接指定视图，不代入来源权限
`check` | 输出网段重叠、来源限制、引用和记录差异等 `issues`。检查、匹配和对比都支持附加 `draft`（`save`、`import` 或 `reorder` 变更），不写入数据或发起 DNS 请求
`preview` | 传入操作标识 `id`、操作者 `actor`、`expected`、`action` 及相应内容。返回 `changes`、`warnings`、`ranges`、`impact`、`high_risk`、`dns_changed`、`token` 和 `fingerprint`。范围只表示地址覆盖，记录差异基于当前本地配置
`apply` | 携带原请求和预览 `token` 提交。过期请求或影响变化须重新预览。响应丢失后以 `query` 的 `mode=result`、`id`、`actor` 及 `fingerprint` 核对回执，重试沿用同一操作 ID

- `action=save` 提交 `views`，单条可编辑，批量仅新增。已有视图保留不可变 `id`。字段为 `name`、`cidrs`、`disabled`、`owner`、`project`、`remark` 和从 1 开始的 `priority`。单个 IPv4 或 IPv6 地址分别转换为 /32、/128。启用时至少一个网段。来源地址优先级由视图顺序决定。
- `import` 按名称合并 `views`，保留其他配置和已有优先级，新项追加。只有显式传入 `replace_order=true` 才将导入项按文件顺序放在最前。`reorder` 传入全部自定义视图的有序 `ids`。仅交换顺序也记录变更。
- `enable`、`disable`、`delete` 和 `modify` 按 `ids` 选择。批量修改只传需变更的 `owner`、`project`、`remark`。调整管理信息不改变解析和屏蔽快照版本。
- `migrate` 将 `target` 的引用迁往 `destination`，两者使用 ID，目标可为 `@default`。可选 `remove=true` 同时移除原视图。来源网段不随引用迁移，迁移至默认范围时须确认全局策略的影响。存在冲突则整个请求失败。
- `restore` 按 `target`、`event`、`before` 恢复指定侧的视图设置和优先级。已迁移走的对象不会自动迁回。删除后的同名新视图不能自动接管原回收站记录。恢复时用 `restore_view` 明确指定目标名称。

## 解析区域

以下路径均以 `/api/zones/` 为前缀，使用内部签名 POST 与 JSON。空对象调用 `query` 获取 `revision`、`views`、`zones` 和 `now`，区域摘要包含类型 `kind`、反向网段 `network`、直属记录数 `direct` 和子区域数 `children`。上述摘要字段不随编辑请求回传。后续查询及变更使用 `expected` 指定业务版本。

操作 | 参数及结果
---|---
`query` | `mode=network` 传入 `network` 预览标准反向区域名。IPv4 支持 /8、/16、/24、/32，IPv6 支持 /4 至 /128 且前缀长度须为 4 的倍数。只接受网络地址
`query` | `mode=authority`、`records`、`relations`、`history` 的 `target` 指定区域 ID。记录支持 `search`、`scope`、`type`、`page` 和 `size`。历史每页 25 条，`target=@deleted` 查看删除事件。可恢复范围受审计保留期限限制
`query` | `mode=export` 可选 `ids`，返回 `{"format":"hmengine-dns-zones/1","zones":[...]}`，不包含所属的域名记录
`check` | 返回 `issues`，包含级别、项目、名称、视图、说明及定位标识。检查只使用本地配置
`match` | `name`、`type` 和可选客户端 IP `source`。可附加 `action` 与区域草稿，返回匹配步骤、候选转发和最终去向，不向上游发包
`preview` | 传入操作 `id`、`actor`、`expected`、`action` 及变更字段，返回 `changes`、`impact`、`dns_changed`、`token` 和 `fingerprint`
`apply` | 原请求带上 `token` 提交，服务端重新检查影响和版本。未知结果用 `query` 的 `mode=result`、`id`、`actor`、`fingerprint` 查询回执。重试沿用操作 ID

- `save`、`import` 传入 `zones` 数组。编辑时保留 ID，新增时省略 ID，导入按规范化名称和视图合并。每项支持 `name`、`view`、`disabled`、`owner`、`project`、`remark`、`soa` 和 `ns`。不允许空名称、根域、通配符。空视图匹配所有来源视图。
- `soa` 可省略。自定义对象可指定 `server` 和 `mailbox`，时间字段 `refresh`、`retry`、`expire` 和 `negative` 使用秒，过期时间须大于刷新时间，负缓存 TTL 为 0 至 86400。自动主服务器优先使用区域设置的第一个 NS，否则按区域名生成。手动 SOA 与区域参数不能重复配置。负应答的手动 SOA TTL 取记录 TTL 与 MINIMUM 的较小值，同时受记录有效期限制。区域 `ns` 支持最多 32 个不同名称服务器，不自动生成地址。
- `enable`、`disable`、`delete` 和 `modify` 按 `ids` 操作。修改管理信息仅传需要更新的 `owner`、`project`、`remark`。恢复历史使用 `restore`，传入区域 `target`、审计事件 `event` 和版本侧 `before`。
- 域名记录查询支持 `filter.zone`。A、AAAA 新增或编辑时使用 `ptr_mode=sync` 联动反向记录，缺少区域时可附带 `ptr_network` 一并创建。相同地址可对应不同名称，不覆盖手动 PTR。由后端维护 `reverse_of`，普通导入不按值推断关联。删除时 `ptr_mode=delete` 同时移除关联 PTR，默认保留并解除关联。批量替换和常用记录改值时可用 `ptr_mode=follow` 确认同步已有 PTR。

## 上游配置与诊断

以下路径均以 `/api/routing/` 为前缀，使用内部签名的 POST 和 JSON。配置查询、预览和提交只传输上游配置。管理写入通过主节点执行。

操作 | 请求与结果
---|---
`query` | 空对象读取 `revision`、`dns_revision`、`views`、`groups`、`forwards`、`bootstrap_dns`、`query_timeout_ms` 和已有配置提示 `legacy_warnings`
`query` · `mode=match` | 传入 `expected`、`name`、`type`，可选模拟客户端 `source` 和草稿 `config`。不指定来源时使用默认视图并跳过来源限制。返回 `steps`、`candidates`、`group` 和 `result`，不请求上游
`query` · `mode=history` | 传入 `expected`、`kind`（`group`、`forward` 或 `bootstrap_dns`）、`target`（条目 ID 或 `bootstrap_dns`）、`page`（从 1 开始）。每页最多 25 条，返回 `items` 和 `more`。将选定历史值放入当前草稿后重新预览
`preview` | 传入操作 `id`、`actor`、当前业务版本 `expected` 和 `config`。返回 `changes`、`warnings`、`dns_changed`、`token` 和 `fingerprint`
`apply` | 在同一请求上添加预览返回的 `token`。后端复核业务状态、请求与影响，成功返回新业务版本。无变更、版本过期或预览失效时拒绝提交
`query` · `mode=result` | 用 `id`、`actor`、`fingerprint` 核对主节点回执。同一次重试保留原操作标识和参数
`stats` | `minutes` 支持 15、30、60、180、360、720、1440，默认 1440。返回 `rows`、`bounds_ms`、`groups`、`pressure`、`bootstrap`。查看趋势与失败明细时另传 `detail: true` 和对应行的 `endpoint`（`id`）
`test` | 传入 `id`、`actor`、`name`、`type`、`group`、`tier`、`address`。整组用 `tier=group` 且地址留空，单地址用 `primary` 或 `fallback`。引导测试使用空组名、`bootstrap` 和已配置的引导地址，限已启用加密上游域名的 A 或 AAAA。检查 `ok`、`rcode`、`attempts`、`duration_us` 判断结果
`refresh` | 传入 `id`、`actor`、`host`，刷新指定节点已启用的加密上游域名缓存

`config` 必须包含 `groups`、`forwards` 和 `bootstrap_dns` 三个数组。现有条目沿用读取时的 `id`，新增条目省略 ID。上游组用 `disabled` 停用整组，用 `disabled_servers` 和 `disabled_fallback_servers` 保存各自地址列表中的停用项。转发条目用 `suffix`、`view`、`group` 和 `disabled` 指定行为。组和规则都支持 `remark`。转发规则创建者与时间由服务端维护。新建指定视图规则默认 `view_first=true`。相同视图下后缀不能重复。只有显式的 `.` 代表根域。已由专用接口管理的上游配置不可通过普通全量表单覆盖。

统计中的 `since` 为实际覆盖起点。组统计的 `requests` 表示实际执行的独立转发，`attempts` 包含重试，`fallback_uses` 与 `recovered` 分别表示进入备用和备用成功的次数。地址统计的 `requests` 表示尝试次数。合并等待者和并发拒绝单列在 `pressure`。各窗口按分钟滚动，使用合并后的桶计算分位上界。最近失败明细独立保留 24 小时内最多 10 条。手动测试与刷新共用节点限额，最多并发 3 个，两次发起至少间隔 300 毫秒，超限返回 429。手动测试不会推进正常轮询或写入业务计数。

## 分类延迟指标

`GET /api/metrics` 的 `latency_paths` 返回进程内累计计数，供控制器对相邻快照做差。计数在进程重新启动或对应上游移除后重新积累。顶层 `duration_us` 为节点请求累计耗时（微秒）。

- `path=local` 的 `counts` 使用 `latency_bounds_us`，只包含无需转发的本地解析。CNAME 链需要访问上游时不计入此类。
- `path=upstream` 的 `counts` 使用 `upstream_bounds_ms`，只包含成功的上游请求。每行带 `id`、`group`、`tier`、`protocol`、`address`，按上游组、层级和地址区分。失败次数 `failures` 包含超时次数 `timeouts`。总尝试次数为成功桶计数之和加失败次数。`failed_counts` 按相同边界单独统计失败，`duration_us` 为所有尝试的累计耗时（微秒）。运行总览将成功桶与失败桶合并计算上游 P95，延迟告警只使用成功桶。

## 上游运行统计

`GET /api/upstream-stats` 返回 `bounds_ms` 和 `rows`。每行由 `group`、`tier`（`primary`、`fallback` 或 `bootstrap`）和 `address` 标识，引导地址不属于任何上游组。

字段 | 说明
---|---
`requests` | 上游尝试次数。引导解析的 A、AAAA 查询分别计数
`failures` / `timeouts` | 失败次数及其中的超时次数。普通查询按现有故障切换规则判定失败
`duration_us` | 全部尝试耗时总和，微秒
`buckets` | 各延迟区间的独立次数，最后一个桶表示超过最高上界
`last_failure` | 窗口内最近失败的 Unix 秒数，0 表示无失败
`fallback_uses` | 该地址作为一次备用阶段首个尝试的次数。汇总各备用地址可得备用阶段启用次数

每行的 `details` 对象提供该后端的连接和错误信息。所有时间均为 Unix 秒，0 表示当前窗口没有对应记录。

字段 | 说明
---|---
`last_attempt` / `last_success` | 最近尝试和最近成功时间，最近失败时间仍使用行内的 `last_failure`
`ip` / `http_protocol` | 最近一次尝试的目标 IP 和 DoH 实际使用的 HTTP 版本，未获取时省略
`tls_error` / `last_tls_failure` | 最近一次 TLS 证书校验错误及发生时间
`recent_failures` | 按时间倒序保留至多 10 次失败，包含时间 `time`、原因 `reason`、耗时 `duration_us` 及可用的目标 IP 和 HTTP 协议。无记录时省略

失败原因按错误类型归类，不包含查询域名、请求内容或上游响应正文。目标 IP 反映最近一次尝试，连接可能已关闭。

按分钟保留最近 1440 个时间槽，仅使用内存。配置重载保留同组、同类型、同地址的统计，节点重启后重新累计。

# 节点控制

```json
{"id":"唯一操作标识","actor":"admin","action":"refresh"}
```

`action` 支持 `refresh`（从本地业务库重载）、`pause`（暂停解析）、`resume`（恢复解析并结束维护）和 `maintenance`（维护）。维护须提供 `reason`，`until` 是预计恢复时间的 Unix 秒数，`auto=true` 时必须指定未来时间。维护和暂停期间心跳响应 503，管理 API 和集群协作继续工作。

`GET /api/status` 返回 `control_state`、`node_schema`、`build_id`、`maintenance`、`resolution` 及存储、审计状态。提交 `POST /api/control` 时可用 `expected` 绑定预览时的 `control_state`。已成功执行的相同指令重试不重复改变节点状态。结果不明确时按原 ID 调用 `GET /api/control/receipt?id=<操作ID>` 查阅本地操作回执。

主备预览的 `counts` 按节点列出业务条目数量，`dns_revisions` 给出两份快照的解析版本。它们仅用于展示，提交交接命令时省略。

# 备份与审计

`GET /api/backup` 导出包含 `format=hmengine-dns/1`、`state` 与 `sha256` 的业务快照。控制器生成文件时封装为 `hmengine-dns/2`，包含 `meta` 元数据和覆盖元数据及业务状态的摘要。旧版文件继续支持导入。备份不包含节点专属文件、登录会话或完整审计历史。

`GET /api/status` 返回 `backup_schema=2` 时，使用内部签名的 `POST /api/backup/restore`。由控制器按以下顺序协调。

1. `mode=chunk` 提交 `id`、`actor`、`hash`、`offset` 和 `data`。输入为包含 `backup` 和 `scope` 的 JSON，`hash` 为完整输入的 SHA-256。每块至多 512 KB，包含范围的输入最多 20 MB。
2. `mode=preview` 按原 ID、操作者、摘要及当前版本 `expected`、快照摘要 `original` 校验文件、引用、存储、主节点、复制容量和恢复范围。返回 `token`、`fingerprint`、`expires`、`target`、风险和结果摘要。
3. `mode=apply` 在 120 秒内提交，携带预览绑定字段和已持久化的恢复前快照摘要 `pre`，高风险时另需 `confirm`。`mode=result` 按 `id`、`actor` 和 `fingerprint` 查幂等回执。`mode=discard` 释放临时输入。
4. 恢复操作提交一笔新业务版本，解析版本根据有效数据变化决定。主备模式下超出单次复制容量的恢复日志按摘要分块传输，单个恢复日志最多 32 MB，接收端校验后再原子应用。普通业务和备份仍遵守完整快照编码容量上限。

审计依据随业务事务持久化，按部署模式复制，各节点独立转存和清理。主备快照按操作 ID 和业务版本补齐保留期内的业务审计，包括屏蔽规则，保留接收端已有的本地审计。Raft 快照保留待转存依据。不同节点的完整历史覆盖范围可能不同。

`GET /api/status` 返回 `audit_schema=1` 时支持下列内部签名接口。`audit_pending` 为积压数，`audit_error` 和 `audit_cleanup_error` 分别报告转存与清理异常。

`POST /api/audit/query` 的 `mode` | 用法
---|---
`list` | 传入 `filter`、`limit`（1 至 4096）。按 `at` 毫秒时间和 `id` 双降序查询，`more` 为真时使用上页返回的 `at` 与 `cursor` 继续。待转存和归档重叠时按 ID 合并。`packed=true` 时返回 gzip 压缩的 JSON
`detail` | 传入摘要的 `id`、`hash`，以及 `page`、`size`（最多 200）。可附加 `search`、`kind`、`change`。`index` 是原事件内的序号，`current` 为读取时的配置
`export` | `keys` 是至多 256 组事件 ID 与摘要的映射，返回与摘要匹配的原事件。超出分批容量的项目按明细分页取回
`info` | 返回审计文件和 WAL 合计字节数、归档数量、首末时间、积压、保留设置、清理和转存状态

`POST /api/audit/restore` 使用 `mode=preview`，附上 `actor`、新操作 `id`、历史 `event` 及 `hash`、当前业务版本 `expected`、原变更序号 `indices`（1 至 200 项）和 `before`。仅允许有完整历史值并通过对应业务校验的条目。预览返回 `at`、`token`、`changes` 和 `warnings`。120 秒内在同一主节点提交 `mode=apply`，保留全部参数并附上预览时间和凭据。无法确定执行结果时用相同参数提交 `mode=result`。恢复产生关联原操作的新事件，不改写历史。

## 域名记录管理

以下接口使用 POST 和内部签名。管理写入由主节点处理。查询使用已发布的业务快照，无需逐条访问解析数据库。

路径 | 请求和返回
---|---
`/api/records/query` | 默认查询当前页。`page` 从 1 开始，`size` 可选 25、50、100、200。按 `sort`、`direction` 排序，默认按创建时间倒序。返回 `revision`、`total`、`matched`、`stats`、`page`、`records` 和本页关联摘要
`/api/records/preview` | 提交 `id`、`actor`、`expected`、`action` 及变更字段。返回 `token`、`changed`、`rows`、`warnings`，导入额外返回增改数量及 TTL 调整
`/api/records/apply` | 提交与预览一致的命令和 `token`。重新读取业务状态、校验版本及变更范围，成功返回新版本，过期请求返回 409

`search` 支持模糊搜索及 `domain:`、`ip:`、`owner:`、`project:`，IP 可使用 IPv4、IPv6 或 CIDR。`filter` 支持 `types` 数组、`view`、`status`、`linked`、`force`、`owner`、`project`、`createdBy`、`expiry` 和创建、修改、到期时间区间。区间使用 `createdFrom`、`createdTo`、`updatedFrom`、`updatedTo`、`expiresFrom`、`expiresTo`，值为 Unix 秒，包含边界。

查询模式 | 参数与行为
---|---
默认 | 支持 `sort: "expires_at"`，永久记录排在末尾。`now` 和 `next_change` 为服务器当前时间和下一次状态变化的 Unix 秒，0 表示没有相应时间。传入已选 `ids` 时返回筛选外的 `outside`
`options`、`ids` | 返回筛选候选项或全部符合条件的记录 ID
`selection` | 按 `ids` 查询已选清单，`outside` 列出不满足 `search` 和 `filter` 的已选 ID
`export` | 有 `ids` 时仅导出所选记录。`scope=filtered` 使用当前检索条件的全量结果，`scope=all` 用于无筛选导出。`scope=selected` 不接受空选择
`editor`、`detail` | 返回记录、视图和关联资料。`editor` 还返回 `has_common`。遇到版本冲突可用 `latest: true` 重新读取编辑资料并核对草稿
`relations` | 按 `id` 返回 `relations`，分析本地解析链、反向引用、同名记录、视图、屏蔽与通配符
`history` | 按 `id` 和 `page` 查询，每页 25 条，额外一条表示还有下一页
`recycle` | 返回当前保留的 `rows`、`total`、`retention_days` 和可选视图，支持 `page`、`size` 和 `search`
`expiry` | 供控制器查询前后 7 天内的启用记录
`result` | 以 `id`、`actor` 及预览返回的 `fingerprint` 到主节点核对回执，返回 `committed`，成功时附上原 `revision`。未查到回执时先核实状态，重试必须沿用同一命令和操作 ID

除默认列表、`expiry`、`result` 和显式读取最新版的编辑请求外，查询须携带当前 `expected`。管理写入先预览，再携带 `token` 提交。重复提交同一操作只返回已提交版本，使用相同 ID 更换操作者或内容会被拒绝。

- `create`、`edit` 传入 `record`。`restore` 使用 `record.id`、`event`、`before` 指定审计事件及变更侧。预览若返回 `expired_conflicts`，可续期原记录，或明确传入全部冲突 ID 到 `disable_expired` 后重新预览，停用与保存同时提交。
- `enable`、`disable`、`delete`、`ttl`、`owner`、`project`、`expiry` 使用 `ids`，按需携带 `ttl`、`text`。调整到期时间支持绝对时间或延期，详见[批量变更范围与有效期](#批量变更范围与有效期)。
- `delete` 移入回收站。`recover` 传入 1 至 200 个不同 ID 组成的 `ids`。单条恢复可指定 `restore_view`、`expires`，或用 `detached: true` 解除常用记录关联并保留原值。原常用记录停用、删除或合并时，依据 `recycle` 返回的 `common` 选项显式指定 `common_action`。`enable` 启用原项，`restore` 恢复并启用原项，`target` 改为关联可用的合并保留项。`retention` 使用 `retention_days` 设置 1 至 3650 天，默认 30 天。缩短保留期会清理超期快照。
- `replace` 指定 `type`、`from`、`to`，默认仅处理 `ids`，显式 `all=true` 可匹配全部记录。已关联常用记录的条目在预览中标记为跳过。
- `import` 使用 `import` 传入域名记录文件。`import_diff` 区分新增、覆盖、停用冲突、TTL 联动及无变化。存在冲突或超出容量时整批不写入。

## 常用记录管理

`common_records` 中的 `name` 为可选名称，允许重名，留空时界面显示 `value`。关联由 `records[].common_record_id` 指向条目的唯一 `id`。名称、类型、记录值、负责人、项目、备注和状态参与备份与同步，操作员及创建、修改时间由后端维护。

### 查询

`POST /api/common_records/query` 默认查询列表，按 `search`、`filter` 筛选全部结果后按 `sort` 和 `direction` 排序。默认按创建时间降序，页码 `page` 从 1 开始，`size` 可取 25、50、100、200。返回业务版本 `revision`、总数 `total`、匹配数 `matched`、当前页 `page`、统计 `stats` 和 `common_records`。列表行包含 `references` 和 `duplicate`。

- 关键词支持 `name:`、`owner:`、`project:`、`ip:`（含 IPv4、IPv6 和网段）以及 `domain:` 精确反查关联域名。
- `filter` 支持 `types`、`status`、`linked`、`duplicate`、`minRefs`、`maxRefs`、`owner`、`project`、`createdBy`，以及与域名记录相同的创建和修改时间区间。数量范围含边界。
- 用 `same_value` 传入常用记录 ID，可查看同类型、规范化 DNS 值相同的记录。列表与关联清单接收勾选的 `ids`，用 `outside` 返回筛选条件之外的已选 ID。列表项的 `stats` 统计启用、停用、到期、项目、视图及回收站历史引用。即将到期的数量是启用项的子集。
- 指定下列 `mode` 或使用 `same_value` 时，使用 `expected` 传入已读取的业务版本。版本过期返回 409。`detail` 指定 `latest: true` 时可重取最新编辑资料，`result` 查询不校验旧版本。

模式 | 用途
---|---
`options`、`ids` | 查询筛选候选项或全部匹配 ID
`detail`、`history` | 按 `id` 查询详情或当前后端保留的审计记录。历史每页 25 条，额外一条用于判断是否还有下一页
`selection`、`export` | 有勾选按 `ids` 读取已选条目或导出。无勾选时按 `search`、`filter` 导出全部匹配项，未筛选时导出全部。`scope=selected` 不允许空选择
`candidates`、`candidate_ids` | 传入 `id`（已启用常用记录）或 `domain_id`（未关联域名记录）之一，查询规范化同类型同值、未关联的域名或其 ID。`domain_id` 还可查询同值常用记录 `alternatives`
`relations` | 按常用记录 `id` 获取直接和间接引用及本地解析关系。仅分析本地快照
`history_detail` | 传入 `id`、`event` 和 `before`。`detail.changes` 列出当次关联变化；`complete` 为真时另有 `both`、`removed`、`added`，分别表示仍关联、后来移除和后来新增。历史不连续时不推断完整关联集
`recycle` | 按 `search`、`page`、`size` 查询回收站，包含删除时间、删除人、移除原因、合并目标及历史引用
`result` | 传入操作 `id`、`actor`、预览返回的 `fingerprint` 查询回执，已提交时返回 `committed: true` 及原版本号
`picker` | 按 `type` 查询同类型启用项。`exclude` 可排除原关联目标，`recent` 指定近期 ID，最多返回 5 条有效记录
`links`、`link_options`、`link_ids`、`link_selection`、`link_export` | 按 `id` 分页查询关联域名、筛选候选项、匹配 ID、已选条目或导出关联域名。导出优先使用所选 `ids`，否则使用筛选结果，文件保留实际解析值

### 变更

`POST /api/common_records/preview` 接收 `id`（操作 ID）、`actor`、`expected` 和 `action`，返回 `token`、`changed`、`items`、`duplicates`、`warnings`、`blocked` 及影响统计和关联域名明细 `rows`。确认后将原命令和 `token` 提交至 `POST /api/common_records/apply`。主节点重新校验版本、目标和预览范围，整笔提交。受限的删除请求不会部分执行。

`rows` 逐条标记即时改值、停用或过期改值和仅管理调整。`indirect` 为间接引用。有效冲突 `conflicts` 会阻止变更。仅有已到期冲突 `expired_conflicts` 时，可用 `disable_expired` 明确指定全部冲突 ID 再预览。确认后在同一事务中停用旧项和修改关联。重复提交同一成功命令时返回已保存的回执，不能换人或更改内容。

操作 | 数据
---|---
`create`、`edit` | `record` 包含常用记录的 `id` 和可写字段。新增相同值允许使用不同 ID。`create` 可携带 `ids` 同时关联指定域名记录
`bind` | `target` 为已启用常用记录 ID，`ids` 为域名记录 ID。后端逐条复核匹配条件，已有关联或值不匹配则整笔拒绝
`replace` | 指定 `type`、`from`、`to` 和 `ids`。使用 `all=true` 且不传 `ids` 时匹配该类型的全部记录。`subnet=true` 仅适用于 A 或 AAAA 的相同前缀长度网段迁移，地址族须与类型一致
`recycle_restore` | `ids` 指定回收站中 1 至 200 条不同记录，恢复其属性和原启停状态，不迁回域名
`recycle_retention` | 用 `retention_days` 设置独立的 1 至 3650 天保留期，默认 30 天
`enable`、`disable`、`delete`、`owner`、`project` | `ids` 为常用记录 ID，负责人和项目用 `text` 传值
`merge` | `ids` 选中类型及规范化 DNS 值相同的条目，`target` 为其中一个启用项，保留其管理信息
`unlink`、`relink` | `source` 为原常用记录 ID，`ids` 为关联域名记录 ID。迁移另传同类型且已启用的 `target`
`restore` | `record.id`、`event`、`before` 指定常用记录、审计事件及变更侧，实际内容从审计库或待转存事件读取。仅更新当前关联集
`import` | `import` 为 `hmengine-dns-common-records/1` 文件对象。按 ID 覆盖，无 ID 新增，重复 ID 拒绝

仅变更管理信息、解除关联或合并等价解析值时保持解析版本。更改解析值时统一展开到当前关联域名并重新校验，保留域名各自的 TTL、视图、到期时间和强制解析设置。

## 解析诊断

`GET /api/status` 的 `diagnostic_schema` 为 `1` 时，控制器可用以下内部签名接口。原 `POST /api/diagnose` 继续提供 DNS 报文兼容接口。

- `GET /api/diagnostics` 返回 `views`，每项包含视图名称 `name` 及可用时的有效来源示例 `sample`。空名称为默认视图。
- `POST /api/diagnostics` 接收 JSON，`mode=query` 只接受单个实际查询，`mode=preview` 接受 1 至 100 个推演项。`items` 每项必填 Base64 编码的单问题 DNS 查询 `wire`，可填 `source` 指定来源。仅推演可用 `view` 显式选择视图并跳过来源检查，空串表示默认，不能同时指定来源。未提供两者时按连接来源检查。
- 按请求顺序返回数组。`source`、`view`、`origin`、`steps` 和 `links` 说明解析过程和管理对象，`wire` 为实际或本地推演生成的 DNS 响应。`duration_us` 记录单项处理微秒数。`revision`、`version`、`policy_version`、`block_version` 来自该批次读取的内存快照。`block` 包含命中的屏蔽规则，`reason` 为失败原因。
- `group` 标识需要访问的上游组。推演在转发前结束，不生成上游应答。真实查询的 `attempts` 逐项说明目标、层级、分段耗时、响应码及失败原因，`tcp_retry` 表示收到截断 UDP 应答后转用 TCP。
- 每个节点的诊断请求并发上限为 3，包含旧接口。超额返回 429。暂停或存储异常时拒绝真实查询。推演仍可查看已加载的配置。

## 联合查询

`POST /api/workspace` 要求内部认证。`GET /api/status` 的 `workspace_schema=1` 表示支持此接口。查询不发送 DNS 请求，不更新业务数据。

模式 | 输入 | 返回
---|---|---
`search` | `search` 为非空关键字，`page` 可限定栏目。IP 地址也匹配视图和来源规则网段 | `revision`、`dns_revision`、分栏目 `counts` 和 `items`
`links` | `kind`、`id`，可按 `page` 限定结果 | 对象摘要、配置内容与相关项。策略和转发按名称与类型分别计算
`detail` | `kind`、`id` | 指定对象及版本
`check` | 可选 `revision` | 检查时间、版本、对象数、按严重程度计数及最多 1500 条明细，严重问题优先
`receipt` | `actor`、原操作 `id`、`fingerprint` | `committed` 和已提交的业务版本。查询不重放更新

`kind` 可选 `records`、`common_records`、`blocks`、`views`、`zones`、`groups`、`forwards`、`source_rules` 或 `policies`。`offset` 从 0 开始，`limit` 每类默认 6 条，最大 100 条。指定非零 `revision` 时，快照变化返回 409。每节点同时处理最多 8 个联合读取，配置检查最多 1 个，繁忙时返回 429。

## 解析引擎与记录集

`GET /api/status` 返回 `engine_schema=1`、`engine` 和 `service_health`。`GET /api/metrics` 的 `engine` 包含进程累计的 `local`、`authority`、`wildcard`、`cname`、`hops`、`max_hops`、`forced`、`nxdomain`、`nodata`、`tcp_retries`、`merged`、`outbound`、`load_failures`、`doh_429`、`doh_503` 等统计。`loaded_at` 为 Unix 秒，`build_us` 为最近构建微秒数，`certificate_expiry` 表示当前启用上游最近观察到的最早证书到期时间。`pool` 包含活动、空闲、复用、新建、重连和等待次数。

`POST /api/resolve` 支持 `budget_ms`，表示当前尝试的剩余毫秒数。使用 `policies=1` 时，签名响应的媒体类型参数 `access` 是经过 Base64 URL 编码且不带填充的 JSON 回执。

字段 | 含义
---|---
`version`、`epoch`、`hit` | 访问策略快照版本、全局到期序号和命中归因。保留到期序号以兼容使用全局期限的调用方
`scope`、`valid_until` | `scope=2` 表示按当次查询的实际依赖计算截止时间，`valid_until` 为 Unix 秒，无到期限制时省略。所有后端失联时该限制仍生效
`stamp`、`group` | 缓存版本和实际使用的上游组。跨多个组为 `*`，无需转发时省略组名
`owner`、`set_id`、`order` | 本地地址集所属名称、标识和排序方式

实际依赖包括命中的来源规则、各跳域名策略与屏蔽或放行规则、临时记录、决定通配或继承范围的临时名称及负应答所用的手动 SOA。解析期间遇到依赖到期或有效配置切换时，在原有超时预算内最多重新判断一次。

`GET /heartbeat?blocks=2&cache_schema=2&since=<缓存版本>` 返回 `cache_schema=2`，可追溯时通过 `changes` 返回 `from`、`to`、`names`、`zones`、`groups`、`views` 和 `policies`。其中 `views` 表示需要重算客户端视图，`policies` 表示需要逐条复核来源和各跳域名策略。零值字段可省略。调用方未声明 `cache_schema=2` 时，涉及策略变化的增量返回 `null`。版本变化而没有连续依据时按后端完整失效。

`POST /api/records/query` 的 `mode=detail` 为地址记录返回 `members`，包含地址、启用状态、上次检查时间、耗时、连续次数和最近失败原因。`health_source` 为检查结果来源。`POST /api/records/preview` 使用下列格式，正式提交通过 `/api/records/apply` 携带原请求和预览令牌。控制器从会话补入操作人。

```json
{
  "action": "rrset",
  "id": "operation-id",
  "expected": 12,
  "record": {
    "id": "record-id",
    "rrset": {
      "order": "rotate",
      "check": "https",
      "port": 443,
      "path": "/ready",
      "interval": 30,
      "timeout": 2,
      "failures": 3,
      "successes": 2,
      "all_down": "all"
    }
  }
}
```

字段 | 取值及默认行为
---|---
`order` | 默认 `fixed`，另有 `rotate`、`random`、`source`
`check` | 默认 `off`，另有 `tcp`、`http`、`https`
`port`、`path` | 启用时端口为 1 至 65535，HTTP 路径默认 `/`，最长 512 字节，不含查询或片段
`interval`、`timeout` | 分别为 5 至 3600 秒和 1 至 10 秒，默认 30 和 2，超时须小于间隔
`failures`、`successes` | 1 至 10 次，默认 3 和 2
`all_down` | 默认 `all` 仍返回全部有效地址，`servfail` 返回解析失败

运行状态由当前主节点通过 `GET /api/engine/health` 同步。接收方复核集群标识、主节点、解析版本和各条目标识。探测结果不写入业务备份。配置通过普通业务事务进入持久化、审计和复制。

# 高可用协议

`GET /api/status` 的 `ha_schema=2` 表示支持分离的写入与解析就绪判断。管理写入使用 `writable` 和 `write_reason`，实际解析使用 `dns_ready` 和 `dns_reason`。检查 `published_revision` 与业务 `revision` 的差异。网关仍以签名心跳为准，`instance_id` 是数据目录实例标识。健康检查结果的 `service_health.last_success` 为 Unix 秒，`stale` 表示过期，`error` 保存最近同步问题。

- 主备的 `ha` 报告双方角色代次、复制检查点、积压条数及秒数、最近探测及复制时间、提交回执摘要、复制与交接错误。探测与复制不共用执行队列。主备间自动协商完整日志、增量、批次或快照。
- Raft 的 `raft_info` 分别报告 `last_log_index`、`commit_index`、`applied_index`、`durable_index`、`published_index`。第三项为交付状态机的位置，后两项分别为实际落库和发布的业务日志位置。成员配置和屏障不会产生业务版本，不能直接拿日志编号差当成丢失的业务条数。成员变更依据已提交的 `configuration_index`。投票数量和多数派要求使用 `voters` 与 `required`，管理接口探测的 `online_voters` 不能替代 Raft 多数派确认。`members` 和 `candidates` 区分已加入与预登记成员。
- `/api/metrics` 的 `raft_io` 含日志、磁盘及快照大小和最近耗时。回执按操作 ID、摘要及修订持久保存，节点本地审计按保留策略回收。快照上限 256 MB，失败时保留旧快照和需要的日志。

## 双节点操作

1. 向待保留节点的 `/api/ha/preview` 提交 `target`、`actor`、`page`、`size`。继续翻页带上 `token`，支持 `category`、`action`、`query`。每页至多 200 项，预览有效期 120 秒。
2. 核对 `can_switch`、`can_force` 和 `reason`。只有管理员明确确认覆盖方向后才提交强制恢复。向 `/api/ha/switch` 发送原 `target`、`actor`、`token`、`expected`、`generation`、`revision`、`dns_revision`、`result_hash`、`receipt_hash`、`force` 及唯一 `id`。
3. `/api/ha/receipt` 使用 `id` 核对，提供任务摘要时附 `task_fingerprint`。按 `can_cancel` 或 `can_resume` 使用原任务 ID、操作者和任务摘要调用相应接口。只有双方都未安装时才允许撤销。交接中断后沿用原操作，不要以新 ID 重发覆盖指令。
4. `/api/ha/audit-conflicts` 输入 `limit`（1 至 100），按需查看当前节点留存的冲突 ID、版本和摘要，完整正文只在本机业务库保存。

## Raft 成员与业务回执

`/api/cluster/preview` 输入 `id`、`actor`、`target`、`action`。支持 `join`、`promote`、`replace`、`remove`、`transfer`。替换时 `target` 是已追平的非投票节点，`replace` 是将被替换的旧投票成员。目标从配置目录选择。预览返回 `token`、`expires_at`、`description` 与 `warnings`。提交到同一主节点的 `/api/cluster/apply` 时带上原参数及令牌。旧的 `/api/cluster/voter` 直接变更请求返回 409。

`/api/cluster/receipt` 使用原 `id`、`actor` 在原发起节点核对。结果含 `found`、`result`、`message`。结果为 `partial` 时先检查已生效的成员列表并重新预览剩余步骤。没有确切回执不能仅凭后来达成相同的目标判定本次成功。

业务提交超时、失主或连接中断时，向当前可写主节点 `/api/operations/receipt` 提交 `id`、`actor`、`request_hash`。摘要为后端 API 路径（不含查询串）、一个换行符及实际提交的请求体字节依次拼接后的 SHA-256 小写十六进制值。须核对 `found`、`matched`、`revision`。缺少请求摘要的旧回执只供人工核对。未查到不能推断失败。

## 节点存储

接口均需内部签名，只访问指定节点。`GET /api/status` 中的 `storage.schema=1` 标明支持，摘要包含 SQLite 版本、采样时间及按库区分的告警。时间为 Unix 秒，容量以字节传输。`audit_pending` 表示实时队列，回填另计。

| 路径 | 说明 |
|---|---|
| `GET /api/storage` | 返回 `databases`、`disk`、`queue`、`receipts`、`inspections`、`migrations`、`backups` 及告警。读取已采样结果 |
| `POST /api/storage/preview` | 提交 `id`、`actor`、`action`、`database`。重试还需 `event_id`。返回摘要、提醒及有效 120 秒的单次 `token` |
| `POST /api/storage/execute` | 原请求加预览令牌。核对节点、操作者、参数和业务状态。每个节点同时只执行一项维护 |
| `POST /api/storage/receipt` | 提交同一 `id`、`actor`，核对该节点的执行结果。返回 `id`、`result`、`message` |

`inspect`、`deep` 和 `reclaim` 针对 `business`、`audit` 或启用的 `raft`。`reindex` 支持业务和审计两库。`retry` 指定审计库的隔离事件。`archive` 用于业务库的主备冲突归档。`backup` 支持 `business`、`audit` 或 `all`。文件保存在目标后端，恢复只能通过[本机命令](STORAGE.md)执行。

长任务返回 HTTP 202 和 `running`。结果为 `unknown` 时保留原操作 ID 并核对节点状态。成功和失败分别为 `success`、`failed`。过期预览、节点变化或操作标识冲突返回 409。业务提交成功但解析发布失败时，写入响应会明确标记 `committed=true` 和 `result=partial`，应先核对回执，避免重复提交。

## 批量变更范围与有效期

- 域名记录与常用记录的 `replace` 只接受一种范围。选择项使用不重复的 `ids`。当前筛选先以相同业务版本、搜索和筛选条件执行 `query` 的 `ids` 模式，再将全部匹配的 ID 作为变更范围。用户主动指定全库时才单独传 `all: true`。预览与提交绑定相同的 ID、范围、版本和请求内容。
- 域名记录的 `expiry` 及访问策略的 `expire` 传 `extend_seconds` 和 `anchor` 表示延期，分别为延长秒数（1 秒至 3650 天）和本次预览固定的 Unix 秒值。域名记录仍接受 `days` 和 `anchor`，允许 7、30、90、180、365 天。屏蔽规则的 `expire` 使用 `days` 和 `expires_at` 表示延长天数和基准时间。基准时间应使用后端当前时间，提交时沿用预览值，允许最多早 1 小时或晚 30 秒。
- 延期时永久项保持不变，其他项按原到期日与基准时间的较晚者累加。重新设置时，域名记录及访问策略传 `expires`，屏蔽规则传 `expires_at`，填写未来 Unix 秒值或 0（永久），不得同时指定延期。批量预览中的 `expiry_impact` 含 `extended`（延长）、`shortened`（缩短）、`to_temporary`（永久转临时）、`to_permanent`（转为永久）和 `unchanged`（不变）。未产生变更时不提交。

## 删除和恢复

沿用各资源的 `query`、`preview` 和 `apply`，写入要求有效操作者、操作 ID、基础版本及后端确认的预览令牌。

- `records`、`common_records`、`blocks` 通过 `mode=recycle` 查询快照。依次用 `recover`、`recycle_restore`、`undelete` 指定 1 至 200 个互异的 `ids`，每批一起校验和提交。批量恢复沿用原范围、期限和启停状态。缺失视图、过期的启用域名或需要决定的关联请先单独处理。屏蔽规则单条恢复可传 `restore_expiry`，省略保留期限，0 表示永久，未来的 Unix 秒表示新到期时间。
- 调整各自保留期的预览返回 `cleanup`，包括原天数 `days`、预计永久清理数 `count` 及最多 200 个对象摘要 `examples`。保留期适用于整个对应回收站，清理范围变化须重新预览。
- `zones`、`views`、`policies` 和 `routing` 查询使用 `mode=deleted` 查看当前缺失对象，`mode=restored` 查看同 ID 仍存在的对象。附 `expected` 和从 1 开始的 `page`，策略的 `kind` 为 `source` 或 `domain`，转发为 `group` 或 `forward`。每个对象取审计保留范围内最近一次删除，先过滤再按每页 25 条返回 `items` 和 `more`。
- 恢复删除项时传 `event`、`target` 和相同的类型参数。区域、视图、策略使用 `action=restore_deleted`。上游组和条件转发仅传恢复依据，不能附加 `config`。后端核对原始删除事件、当前状态、身份与依赖，保留原 ID。已存在对象请先比较当前配置，再通过对象变更历史回退。
