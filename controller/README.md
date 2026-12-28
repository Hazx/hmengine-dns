# HMengine-DNS 控制器

控制器提供 Web 管理台，统一管理域名解析、网关和后端。它自动发现后端 master 并转发公共配置写入。

[返回项目介绍](../README.md)

以下构建与验证命令均在本目录执行。Web 静态资源通过 Go embed 打包，无需 Node.js 参与镜像构建；本目录单独复制后即可测试和构建。

# 组件版本

- 本组件版本：`1.33-r0`
- 默认镜像：`hazx/hmengine-dns:controller-1.33-r0`

- Go 语言基线：1.24
- DNS 协议库：`github.com/miekg/dns v1.1.68`，用于解析诊断
- YAML：`go.yaml.in/yaml/v3 v3.0.4`
- 密码处理：`golang.org/x/crypto` bcrypt，版本见 `go.mod`
- 编译与运行基础镜像：`ubuntu:resolute-20261123`

依赖版本和校验值由本组件 `go.mod`、`go.sum` 独立维护，不依赖后端的 Go 模块、SQLite 或 Raft 依赖。

# 使用镜像

程序和运行镜像统一使用北京时间（UTC+8），无需挂载宿主机时区文件。

复制 `config.example.yaml` 为部署配置，填写所有后端和网关的名称、API 地址，设置与这些节点一致的 `internal_password`，并通过 `admin_password` 配置内置管理员的登录密码。后端名称需与后端自身 `name` 一致，便于 master 发现和连接。

```shell
docker run -d \
    --name dns-controller-1 \
    -v /path/to/hmengine-dns/config-controller.yaml:/etc/hmengine-dns/config.yaml:ro \
    -v /path/to/hmengine-dns/data-controller:/var/lib/hmengine-dns \
    --network host \
    --restart unless-stopped \
    hazx/hmengine-dns:controller-1.33-r0
```

默认通过 `http://服务器地址:8080` 登录。需要 HTTPS 时配置 `http.cert`、`http.key` 并挂载相应文件。

控制器更新后，已打开的页面会自动检测版本变化并重新加载。使用反向代理时，请保留静态资源 URL 的查询参数，遵循控制器的缓存响应头，避免缓存网页入口和 `/api/` 接口。

路径或端口 | 用途
---|---
`/etc/hmengine-dns/config.yaml` | 控制器独立配置
`/var/lib/hmengine-dns` | 控制器持久化数据根目录，整体读写挂载
`/var/lib/hmengine-dns/events.db` | 控制器本地事件库，随数据根目录一同持久化
`/var/lib/hmengine-dns/backup` | 默认备份子目录，随数据根目录一同持久化
`8080/TCP` | Web 页面与控制器 API

## 数据目录

控制器写入磁盘的持久化数据统一存放在 `/var/lib/hmengine-dns` 下。请为每个控制器实例准备独立的宿主机目录，**读写挂载整个数据根目录**。仅挂载 `backup` 子目录会使其他数据在重建容器时丢失。配置文件、证书和私钥单独只读挂载。

```text
/var/lib/hmengine-dns/
├── events.db          # 运行事件和恢复记录
└── backup/
    └── <管理对象标识>/
        ├── schedule.json    # 定时设置、执行状态和文件清单
        └── dns-bk-all-*.json  # 手动及自动备份
```

按上面的挂载示例，备份保存在宿主机的 `/path/to/hmengine-dns/data-controller/backup/` 下。重建容器时沿用原宿主机目录，确保控制器进程有读写权限。备份包含内部域名和公共配置，请限制其他用户对数据目录的访问。

# 配置参数

参数 | 功能说明 | 参数值 | 默认值
---|---|---|---
`platform_remark` | 平台备注 | 字符串 | 空，标题为 `HMengine-DNS`
`backup_dir` | 备份子目录 | `/var/lib/hmengine-dns` 下的绝对路径 | `/var/lib/hmengine-dns/backup`
`event_retention_days` | 事件保留天数 | 1 至 3650，0 使用默认值 | `30`
`event_max_entries` | 事件保留条数上限 | 1 至 1000000，0 使用默认值 | `100000`
`history_retention` | 原始指标历史保留时间 | 时间字符串 | `6h`
`collect_interval` | 指标与节点状态采集间隔 | 至少 `1s` | `10s`
`sync_interval` | 后端数据同步状态检查间隔 | 至少 `1s` | `2s`
`sync_timeout` | 每轮后端同步状态检查总超时 | 至少 `1s` | `2s`
`error_rate_threshold` | 区间 DNS 错误率告警阈值 | 0 至 1 的小数 | `0.05`
`cache_latency_alert_ms` | 网关缓存命中普通阈值 | 毫秒 | `20`
`cache_latency_critical_ms` | 网关缓存命中严重阈值 | 毫秒 | `100`
`local_latency_alert_ms` | 后端本地解析普通阈值 | 毫秒 | `20`
`local_latency_critical_ms` | 后端本地解析严重阈值 | 毫秒 | `100`
`upstream_latency_alert_ms` | UDP、TCP 上游和引导 DNS 普通阈值 | 毫秒 | `300`
`upstream_latency_critical_ms` | UDP、TCP 上游和引导 DNS 严重阈值 | 毫秒 | `1500`
`encrypted_upstream_latency_alert_ms` | DoH、DoT 上游普通阈值 | 毫秒 | `800`
`encrypted_upstream_latency_critical_ms` | DoH、DoT 上游严重阈值 | 毫秒 | `2000`
`upstream_error_rate_threshold` | 单个上游请求失败率阈值，含超时 | 大于 0 且不超过 1 | `0.05`
`forward_latency_alert_ms` | 网关转发端到端普通提醒阈值 | 毫秒 | `2000`
`forward_latency_critical_ms` | 网关转发端到端严重阈值 | 毫秒 | `2500`
`forward_latency_min_samples` | 仅按 P95 触发严重告警时每周期最少完成的转发请求数 | 正整数 | `10`
`forward_latency_critical_consecutive` | 仅按 P95 触发严重告警时所需连续超限周期数 | 正整数 | `2`
`latency_alert_ms` | 未提供分类指标的节点整体普通阈值 | 毫秒 | `250`
`latency_critical_ms` | 未提供分类指标的节点整体严重阈值 | 毫秒 | `1500`
`latency_alert_consecutive` | 普通延迟及上游失败率告警所需连续有效超限周期数 | 正整数 | `3`
`latency_recovery_consecutive` | 解除延迟告警的连续正常周期数 | 正整数 | `2`
`http.listen` | 页面与 API 监听地址 | IP:端口 | `0.0.0.0:8080`
`http.cert` / `http.key` | HTTPS 证书与私钥 | 文件路径 | 空
`http.allowed_cidrs` | 允许访问平台的来源网段 | CIDR 列表 | 内网及回环
`backends` | 所有纳管后端，包含名称、URL | 节点列表 | 必填
`gateways` | 所有纳管网关，包含名称、URL | 节点列表 | 空
`internal_password` | 与纳管网关、后端一致的内部连接密码 | 24 至 1024 字节 | 必填
`admin_password` | 内置 admin 账户的登录密码 | 12 至 72 字节 | 必填
`session_idle_timeout` | 登录后无操作的超时时长 | 至少 `1s`，可使用 `30m`、`24h` 等时长 | `72h`（3 天）
`users` | 其他平台用户、角色和密码来源，不包含内置 admin | 用户列表 | 空


可用 `platform_remark` 区分部署环境。例如设置为 `上海机房` 后，浏览器标签页标题为 `HMengine-DNS（上海机房）`。修改后重启控制器生效。

# 用户与权限

内置账户名固定为 `admin`，密码由本控制器 `config.yaml` 的 `admin_password` 配置，启动时生成 bcrypt 哈希。网页和管理 API 不提供修改、重命名或删除该账户的入口；修改密码须编辑配置文件并重启控制器，原进程会话随重启失效。`users` 中不允许重复定义 admin（不区分大小写）。

```yaml
internal_password: "replace-with-one-shared-internal-password"
admin_password: "replace-with-your-admin-password"
users: []
```

控制器自动签名内部 API 请求并校验节点响应，内部密码不发送给浏览器。浏览器登录继续使用会话 Cookie，与组件间认证分别处理。

角色 | 权限
---|---
`admin` | 查看、修改公共配置、备份恢复及节点操作
`operator` | 查看及节点刷新、暂停、恢复、缓存清理
`readonly` | 只读查看与解析诊断

其他用户的密码可以通过 `password_env` 指定环境变量，也可通过 `password_hash` 保存 bcrypt 哈希。环境变量密码至少 12 字符。生成哈希的方式：

```shell
docker run --rm \
    -e HM_DNS_PASSWORD=替换为至少12字符的密码 \
    hazx/hmengine-dns:controller-1.33-r0 -hash-password
```

将结果填入用户的 `password_hash`，不同时设置 `password_env`。登录使用 HttpOnly、SameSite=Strict 会话 Cookie，HTTPS 下增加 Secure。服务端检查角色，修改请求执行来源和内容类型检查。

登录闲置时限通过 `session_idle_timeout` 配置，默认 3 天，修改后重启控制器生效。

# 全局备份与定时备份

管理员在「备份与恢复」中选择管理对象，启用定时备份并保存设置。按小时从启用或修改周期的时刻起算。按天首次在下一个指定时刻执行，之后每隔指定天数执行一次。备份调度、文件名、管理页面的时间显示和记录到期时间输入均使用北京时间（UTC+8）。

参数 | 默认值 | 可选范围
---|---|---
启用定时备份 | 关闭 | 关闭后保留设置和已有文件
备份周期 | 每 1 天 | 每 1 至 365 小时或天
执行时间（北京时间） | `02:00` | 按天执行时使用，24 小时制
自动备份保留份数 | 30 | 1 至 10000
失败重试次数 | 3 | 0 至 10，0 表示不重试
重试间隔 | 10 分钟 | 1 至 1440 分钟
启动后补备份 | 开启 | 启动时将错过的多次任务合并为一次，关闭时跳到下个周期

`backup_dir` 只控制备份子目录的位置。更换子目录时保持数据根目录挂载不变，重启控制器后生效。控制器自动创建缺失的目录，写入失败时报告错误。需要沿用已有任务和备份时，请在停机期间将原备份子目录的全部内容迁移到新位置。

在「全局备份」中点击「立即备份」，控制器将当前管理对象的公共配置、域名记录、常用记录及其关联、屏蔽规则及其分类、来源和导入批次、三类回收站及各自的保留期限保存到备份目录。关闭定时任务时也可执行。请单独备份节点专属配置。

手动和自动备份均从已确认的可写主节点导出，文件名分别形如 `dns-bk-all-manual-20261224-153012-b7d921.json` 和 `dns-bk-all-auto-20261224-020000-a3f8c2.json`。自动备份校验和登记成功后，控制器才清理超出保留份数的自动备份。手动备份需自行删除。

在「备份文件」列表中下载或恢复已保存的 JSON 文件，也可以在「恢复备份」中选择本地文件。恢复请求受 8 MB 上限约束，请在确认前核对管理对象及变更预览。

# 管理功能

- 「访问策略 → 来源访问控制」支持单个 IPv4、IPv6 地址及 CIDR，批量新增时每行一项。新部署默认允许。仅允许指定网段时，先添加允许规则，再把未匹配来源的默认动作改成拒绝。多个网段覆盖同一地址时，最长前缀优先。管理 API 仍使用各自配置文件的 `http.allowed_cidrs`。
- 「域名访问策略」可按名称、视图和查询类型选择动作。在「默认策略」中设置全局或特定视图的默认动作。设为拒绝前先明确放行所需名称，用「策略匹配检查」核对来源、别名和预计转发路径。保存后通过同步详情核对各节点。
- 访问策略随全局备份保存。单独导入只合并所选类别的规则，来源默认动作需单独设置。统计来自网关内存，按分钟滚动，网关重启后重新累计。

- 管理域名记录、解析区域、视图、上游和转发规则。可按类型、视图、负责人和有效期筛选记录，使用 `domain:api.example.com`、`ip:192.0.2.0/24`、`owner:张三`、`project:项目A` 精确查询。
- 批量替换按类型和原值精确匹配，跳过常用记录关联项。请在预览中核对作用范围，长按 3 秒提交。记录详情可查询当前后端保留的变更历史，管理员可预览并恢复指定版本。
- 控制器按北京时间显示有效期，在到期前 7 天和记录到期时分别提醒。续期从当前时间和原期限中的较晚者起算，1 年按 365 天计算。
- 「记录详情」的「解析关系」展示本地解析链和引用关系。复制时继承原启停状态与有效期。编辑发生冲突时，请核对服务器与草稿的差异再提交。
- 管理员可在「回收站」恢复记录及配置保留期限。默认 30 天，可选 1 至 3650 天，按原删除时间计算。缩短保留期前请核对超期清理提示。
- 查看节点状态和指标，按需刷新或暂停后端、清理网关缓存，并使用解析诊断和操作审计排查问题。
- 导入记录前可预览变更。域名、视图、记录类型和解析值均匹配时覆盖原记录。管理员导出时优先使用勾选范围，未勾选时导出全部筛选结果，无筛选时导出全部。
- 「常用记录」可为复用的记录值设置名称。通过 `domain:api.example.com` 反查关联，点击关联数量可批量迁移或解除。停用只禁止新增引用，解除关联保留域名当前值。
- 修改或恢复常用记录值会同步更新当前关联的域名。请核对影响范围后长按 3 秒确认。合并只适用于类型和值相同的条目，保留所选启用项的管理信息。
- 在未关联的域名详情中可创建常用记录，或在常用记录详情中选择同类型同值的域名建立关联。停用常用记录仅禁止新增关联，已有域名继续跟随其值更新。
- 批量替换可按记录类型和原值匹配。A 和 AAAA 还支持在相同地址族、相同前缀长度的网段间迁移，保留主机位。预览时请区分即时改值、间接引用和仅管理调整。
- 被删除、合并的常用记录进入独立回收站，默认保留 30 天，可配置 1 至 3650 天。恢复条目不会自动迁回域名。恢复域名时可按原关联状况选择同时恢复常用记录、关联到合并保留项或保留独立值。
- 常用记录按 ID 合并导入。普通域名记录的导出文件只携带实际记录值，跨环境保留关联关系请使用全局备份。

- 「域名屏蔽」支持精确域名、仅子域名（`*.example.com`）及本域与所有子域名（`**.example.com`）。精确例外只放行该名称，其他访问策略与 CNAME 目标仍单独检查。可用「匹配检查」按客户端 IP 核对本地规则。
- 在「导入规则」选择 JSON、CSV、纯域名、Hosts 或 dnsmasq 文件，也可直接粘贴名单。默认保留同一视图、同一模式的本地设置。通过「更多 → 更新来源名单」比较完整名单，默认保留新版移除项。按批次撤销时，后续修改过的规则需要单独处理。
- 规则到期由网关和后端自行判断。命中统计取自网关内存，重启后重新积累。屏蔽规则回收站默认保留 30 天，可单独设置 1 至 3650 天。

## 节点管理

- 纳管同组全部后端以及对接这些后端的网关。后端连接数来自心跳，转发就绪数还考虑规则同步。查看详情可核对最后成功心跳、规则版本、运行资源和集群写入资格。程序摘要只在同类组件间比较。
- 重载仅更新目标节点的内存解析数据。暂停或维护前检查每台网关剩余的转发能力。所有后端心跳都不健康时，网关可使用已有过期缓存，未命中的查询将返回 `SERVFAIL`。未纳管的网关无法纳入影响计算。
- 维护模式可填写原因和北京时间，按需开启自动恢复。维护期间保留管理接口和数据同步。恢复解析后，网关在下次有效心跳后重新纳入节点。
- 选择一个或多个网关，先预览清理条件及预计条数。全量清理需明确选择「全部缓存」并长按 3 秒确认。故障期间清除过期缓存可能直接减少可解析的名称。
- 管理员可在「设为主节点」核对双方版本、摘要和分类差异。发生冲突时，输入要保留数据的节点名并长按确认，另一节点的业务数据将被覆盖。
- 批量指令在当前页面按节点依次提交。操作历史保存在本控制器的数据目录中。超时或结果不确定时先核对回执，避免重复执行。运行资源复用指标采集周期和保留时间。Linux 上的 CPU 按单核 100% 计量，进程常驻内存、Go 堆和可读取的容器限额分别显示。

## 公共配置与解析规则

公共配置页面自动连接所选管理对象的主节点。纳管多组后端时，通过「管理对象」选择集群或独立后端。主节点不可用时，可查看同组可用节点的数据，页面显示只读原因。解析诊断和节点审计在各自页面选择目标节点。

在「解析视图」按客户端来源网段区分同名解析结果。每行填写一个 IPv4、IPv6 地址或 CIDR。保存前核对规范化后的范围。通过「调整优先级」设置真实匹配顺序，网段较小的例外通常排在较大的网段之前。「建议排序」仅生成草稿。表头排序只改变列表显示。

「匹配预览」用客户端 IP 检查来源限制和命中顺序，单个 IP 可附加域名与记录类型。「视图对比」按所选视图对照本地记录、屏蔽、策略和预计转发去向，不会访问上游。视图导入按名称合并，默认保留已有优先级。删除已有引用的视图前须迁移关联，迁入默认范围会使部分规则作用于所有视图。

在「解析区域」创建完整接管的域名。若只需把公网域名下的个别地址解析到内网，请在「域名与记录」中添加记录。创建区域前使用「匹配预览」检查客户端视图和查询去向。停用、删除或更名时，原有记录继续保留，请检查缺失名称是否会重新转发至外部上游。

反向区域使用 CIDR 创建。IPv4 前缀长度为 8 的倍数，IPv6 为 4 的倍数，不自动扩大网段。可在 A 或 AAAA 记录中勾选同步 PTR，或手动维护独立 PTR。在「高级设置」填写 SOA 和 NS 前，先核对已有的同类记录。区域导入按名称和视图合并，仅包含区域定义。需要同时备份全部记录和关联时请使用全局备份。

在「上游与转发 → 上游服务器组」配置首选和备用地址。两级可混用 UDP、TCP、DoT、DoH，各级独立轮询。例如将 DoH 填入首选、UDP 填入备用。配置备用后，首选阶段、首选单次、备用单次时限默认分别为 `2s`、`1s`、`300ms`。所有尝试共用后端总查询时限，图中显示各节点的时间预算。只有首选时，单次时限可跟随总时限。

「条件转发」填写域名后缀并选择上游组。例如 `example.net` 同时匹配本域和它的子域。按最长后缀选择，视图留空适用所有视图。新建时相同后缀优先采用指定视图。根后缀 `.` 会接管其余查询。导入按后缀和视图合并，不删除列表外的规则。保存前可用「匹配预览」核对来源、视图、本地应答和预计转发去向，不会发出实际请求。

在「上游与转发 → 引导 DNS」选择「修改列表」，每行填一个 UDP 或 TCP 地址。仅用于解析 DoH、DoT 上游主机名。使用 IP 地址，端口默认 53，IPv6 加方括号。列表不能为空。保存后随公共配置生效并参与全局备份。

「运行状态」可查看当前管理对象或单个后端最近 15 分钟至 24 小时的统计。每次联系上游计一次尝试，超时计入失败。首选失败后由备用成功应答计一次备用挽回。并发限制拒绝单独统计。节点重启后按实际覆盖范围展示。

管理员可从指定后端测试已启用的地址或整组。测试会发出真实 DNS 查询，不计入业务统计。刷新引导地址仅作用于所选后端。上游配置的历史恢复受后端审计保留期限限制，恢复前可核对差异。


# 指标与离线行为

各控制器独立采集指标并在内存保留历史，默认保留 `6h`，重启后重新采集。每个控制器最多纳管 256 个节点，每节点最多保留 10000 个采样点。可调整 `history_retention` 和 `collect_interval` 控制历史数据量。

运行总览默认显示最近 1 小时的解析质量、上游和缓存统计。控制器在内存中另保留 24 小时的分钟汇总，超过原始采样保留期的趋势使用分钟数据。请求速率和解析成功率只统计网关客户端请求，重试后按最终结果计数。域名屏蔽和拒绝访问单独统计，正常的 NXDOMAIN 计入成功响应。控制器接口及趋势参数见 [API 说明](API.md)。

告警按网关缓存命中、后端本地解析及各上游协议分别判断。网关转发单独监测端到端延迟。总览上游统计包含全部尝试，按上游组、优先级及目标汇总，平均值按请求数加权，P95 取合并直方图的区间上界。上游延迟告警取成功请求的 P95 上界，失败率单独计算，即使备用上游成功也会保留首选上游的失败统计。

延迟阈值为正数，严重阈值不能低于普通阈值。默认连续 3 个有效周期普通超限时提醒，连续 2 个有效周期正常后解除。无样本时维持当前状态。节点重启或计数回退后重建采样基线。

网关端到端延迟按每个网关完成的转发请求数判断，排除缓存命中和后台预刷新。默认 P95 连续 3 个有效周期超过 2000ms 时提醒。连续 2 个有效周期各至少完成 10 次转发且 P95 均超过 2500ms 时严重告警。同一请求耗时超过 2500ms 且最终失败时立即严重告警，不受样本量限制。其他解析路径仍在严重超限时立即告警。

运行总览会折叠同轮采集且有关联证据的转发失败和节点错误率告警。点击展开可查看原始事件，恢复记录单独分组。

“更多事件”查询本控制器保留的全部事件，独立于总览的时间范围。事件库使用 SQLite，各控制器应独立挂载可写的数据目录。超过保留天数或条数上限时分批清理最早的记录。事件历史不包含在 DNS 全局备份中。

缓存命中率随所选时段变化，包含过期缓存命中。屏蔽请求固定统计最近 24 小时，跨零点不重置。

全部控制器离线时，网关和后端继续提供 DNS 解析。

# 编译与打包

```shell
bash build.sh
bash build.sh --base-image ubuntu:resolute-20261123 --image your-registry/hmengine-dns:controller-1.33-r0
```

支持 `--base-image`、`--image-path`、`--image-tag`、`--image`、`--output`、`--source-url`，以及对应的 `BASE_IMAGE`、`IMAGE_PATH`、`IMAGE_TAG`、`IMAGE_REF`、`OUTPUT_DIR`、`SOURCE_URL` 环境变量。默认镜像为 `hazx/hmengine-dns:controller-1.33-r0`，归档默认导出至本组件 `build.sh` 同级的 `output/`。Docker 上下文只使用本目录，其中排除 `output/`。

构建阶段继承打包节点的大小写 HTTP 代理环境变量；基础镜像拉取由 Docker daemon/BuildKit 配置控制，构建代理不自动进入运行容器。


## 镜像路径、tag 与程序版本

`build.sh` 前部可直接配置：

```shell
IMAGE_PATH=${IMAGE_PATH:-hazx/hmengine-dns}
IMAGE_TAG=${IMAGE_TAG:-controller-1.33-r0}
```

支持 `--image-path`、`--image-tag`，以及对应环境变量；也可使用 `--image` 或 `IMAGE_REF` 指定包含 tag 的完整镜像引用。命令行按出现顺序覆盖环境中的对应配置。

tag 必须符合 `controller-大版本号.小版本号-r修订版本号`。程序版本从 tag 提取并在 Docker 编译阶段注入，镜像版本标签及导出文件使用同一版本；默认归档名为 `hmengine-dns-controller-1.33-r0-<架构>.tar.gz`。

默认版本保持 `1.33-r0`，不会因构建、提交或功能修改自动递增。程序启动日志输出版本，也可用 `hmengine-dns-controller -version` 单独查询；直接从源码试编译时，可通过 `-ldflags="-X main.Version=1.33-r0"` 显式指定版本。

## 源码归档与构建清单

在 Linux 上使用 Bash、Docker BuildKit、GNU tar、gzip 和 GNU coreutils。`build.sh` 将 `.dockerignore` 中逐项列出的文件打包，以同一份快照构建镜像。新增源码或随附文件时，请同步维护清单。不要将真实配置、密钥或备份写入交付文件。

每次构建在输出目录生成以下配套文件。

- `hmengine-dns-controller-1.33-r0-<架构>.tar.gz` 为 Docker 镜像，可交给 `docker load`。
- `hmengine-dns-controller-1.33-r0-source-<SHA256>.tar.gz` 为组件源码，解压后可在该目录运行 `bash build.sh`。
- `hmengine-dns-controller-1.33-r0-<架构>-build.json` 记录镜像 ID、源码信息、构建时间和两份归档的 SHA-256。重新构建相同 tag 会更新镜像归档和清单，可按 `source_digest` 区分源码。

`SOURCE_URL` 默认留空，也可在构建时指定用户可访问的 HTTP(S) 源码地址，命令行参数优先。该地址可通过 `-source` 和公开的 `/api/about` 查询，请使用固定版本的地址，不含账号、密码、查询参数或片段。

```shell
bash build.sh --source-url https://example.org/releases/controller-1.33-r0/source/
```

在官方仓库中构建时，脚本核对工作区、远端跟踪引用和快照内容。能确认提交且未指定地址时使用该提交的 GitHub 目录。独立目录或存在本地修改时仍可构建，无法确认的提交号留空。脚本不会上传文件。分发前请核对实际源码获取渠道及第三方材料，`source_digest` 仅校验本次生成的源码包。

## 构建依赖镜像

编译和运行镜像安装系统包时，`amd64` 使用清华 Ubuntu 镜像，`arm64` 使用清华 Ubuntu Ports 镜像。APT 根据基础镜像的 Ubuntu 发行代号配置常规、更新、安全和 backports 仓库，继续验证 Ubuntu 官方签名。[Ubuntu 镜像](https://mirrors.tuna.tsinghua.edu.cn/help/ubuntu/) · [Ubuntu Ports 镜像](https://mirrors.tuna.tsinghua.edu.cn/help/ubuntu-ports/)

Go 模块通过 `https://goproxy.cn` 下载。校验数据经同一站点获取，继续使用官方校验签名和项目的 `go.sum`。镜像不可用或缺包时构建会报错。[Goproxy.cn](https://goproxy.cn/status/)

基础镜像由 Docker 引擎拉取。使用境内镜像仓库时，可通过 `BASE_IMAGE` 或 `--base-image` 指定对应的 Ubuntu 镜像。

## 构建代理

`build.sh` 自动读取当前进程已导出的 `http_proxy`、`https_proxy`、`no_proxy`，兼容 `HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY`，无需手工补充 Docker 构建参数。

- 小写变量优先，仅未设置时回退对应大写变量；显式空值保留。
- HTTPS 代理未设置时沿用 HTTP 代理，`no_proxy` 原样传递。
- 归一化后的大小写变量通过 Docker 预定义代理构建参数传入，供 APT、Go 模块下载等构建步骤使用；脚本不输出代理值，不将代理固化为运行镜像环境。
- 变量中的代理地址须能从构建容器访问。拉取基础镜像使用 Docker daemon/BuildKit 自身的网络与代理配置。

例如在执行构建入口的同一环境中设置：

```shell
export http_proxy=http://proxy.example.com:3128
export https_proxy=http://proxy.example.com:3128
export no_proxy=localhost,127.0.0.1,.internal.example
bash build.sh
```

# 离线查询

```shell
docker run --rm hazx/hmengine-dns:controller-1.33-r0 -about
```

用 `-version` 仅查看版本，`-build-info` 输出构建信息 JSON，`-license` 输出许可正文，`-notices` 输出第三方声明和许可材料，`-source` 查看源码获取方式。以上命令均支持双连字符，无需配置文件，不启动服务。

镜像内的 `/usr/share/doc/hmengine-dns/` 包含 [版权信息](COPYRIGHT)、[授权说明](LICENSING.md)、`LICENSE`、第三方声明、`licenses/` 和 `BUILD-INFO.json`，无需挂载。

`io.hmengine.dns.project-license` 标明项目原创部分的许可。`org.opencontainers.image.licenses` 汇总应用及所用 Go 模块的主要许可。文件级附加条款、例外和基础系统包的许可见各自声明。

登录页或侧栏底部可打开「关于 HMengine-DNS」，支持查阅中英文授权说明、下载许可、搜索第三方组件及访问项目仓库。已登录用户还可从「节点管理」的详情查看纳管节点的程序信息。旧节点无法提供授权材料时，其他节点信息仍可查看。

# 验证方法

```shell
go test ./...
go vet ./...
go test -race ./...
go build -o /tmp/hmengine-dns-controller .
```

试编译输出放在源码目录之外。race 检测需要对应平台支持及 C 编译器。

# 开源协议 / License

Copyright © 2026 Hazx

本组件的原创部分采用 [AGPL-3.0-only](LICENSE)。第三方材料保留各自许可。

Original portions of this component are licensed under [AGPL-3.0-only](LICENSE). Third-party materials retain their own licenses.

[第三方声明 / Third-party notices](THIRD-PARTY-NOTICES.md) · [前端声明 / Web notices](WEB-NOTICES.md) · [商业授权咨询 / Commercial licensing](mailto:hazx632823367@gmail.com)
