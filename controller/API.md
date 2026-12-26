# 控制器 API

[返回控制器说明](README.md)

`GET /api/version` 无需登录，受控制器来源网段限制，仅返回程序版本 `version` 和前端资源标识 `build_id`。响应禁止缓存，读取不会创建或续期登录会话。

以下接口由浏览器通过控制器登录会话访问，管理员、运维及只读用户均可读取。自动采集和读取指标不延长无操作登录期限。节点内部密码不提供给浏览器。

接口 | 用途
---|---
`GET /api/summary` | 最新样本 `latest`、最多 10 条最近事件 `events`，以及缓存滚动窗口汇总 `cache_window`
`GET /api/trend` | 单个或全部节点的请求速率趋势，不包含每个历史样本的完整指标和节点状态
`GET /api/history` | 完整保留窗口内的样本及事件；兼容完整历史读取，管理页面使用上述轻量接口

## 常用记录

通过 `/api/node` 使用 `scope=management` 和所选管理对象的 `node`、`group`，将 `path` 指向 `/api/state`。读取时，`common_records` 为常用记录列表，`records[].common_record_id` 指向对应的 `id`，`value` 为实际记录值。空列表或未关联时可省略对应字段。

管理员修改时使用 `POST /api/preview` 对应的管理路径预览变更，返回的 `affected_records` 为同步更新的关联记录数量。确认后通过 `PUT /api/state` 对应的管理路径提交完整状态及 `id`、`expected`。删除最后一项时明确发送 `common_records: []`。解除关联时移除 `common_record_id` 并保留原值。

控制器接口 `POST /api/common_records/import/preview` 接收 `node`、`group` 和 `data`。文件对象 `data` 包含 `format`（`hmengine-dns-common-records/1`）和 `common_records` 数组。相同 ID 更新，缺少 ID 时新增；重复 ID 会被拒绝。预览不会写入数据。

## 控制器备份

以下接口仅供管理员使用。查询参数 `node` 和 `group` 分别取自 `GET /api/sync-status` 的管理对象 `anchor` 和 `key`。控制器按组校验归属。文件操作还需提供清单中的 `name`，不接受自定义路径。

接口 | 用途
---|---
`GET /api/backups` | 读取定时设置、设置版本、目录、控制器时区、任务状态及按最新保存顺序排列的文件清单
`PUT /api/backups/settings` | 提交 `revision` 和完整的 `settings`。版本冲突时重新读取再修改
`POST /api/backups/run` | 提交 `{}`，在控制器保存当前管理对象的全局手动备份，返回更新后的状态和文件清单
`GET /api/backups/file` | 下载已登记且通过完整性校验的 JSON 文件
`DELETE /api/backups/file` | 删除所选文件。修改请求使用 `Content-Type: application/json`

保存设置示例

```json
{
  "revision": 0,
  "settings": {
    "enabled": true,
    "every": 1,
    "unit": "day",
    "at": "02:00",
    "keep": 30,
    "retry_count": 3,
    "retry_minutes": 10,
    "catch_up": true
  }
}
```

`unit` 支持 `hour` 和 `day`。按天调度的 `at` 使用北京时间（UTC+8），格式为 `HH:MM`。时间字段 `last`、`next`、`retry_at` 和文件的 `created` 使用 Unix 秒，0 表示未设置。重试时以 `retry_at` 为准。恢复仍通过管理对象的备份预览及恢复接口校验内容和业务版本。控制器日志记录设置修改、执行、读取、删除与恢复操作。

## 趋势参数

参数 | 用途 | 默认值与限制
---|---|---
`node` | 纳管节点名称 | 与 `all=1` 二选一，例如 `backend-1`，不存在返回 404
`all` | 同时读取全部网关和后端 | 仅支持 `1`，不可同时指定 `node`
`points` | 每个节点的返回点数上限 | `600`，可选 2 至 1200 的整数
`from` | 起始时间，包含边界 | 结束时间减去 `history_retention`，可填写 RFC3339 时间
`to` | 结束时间，包含边界 | 当前时间，可填写 RFC3339 时间，不得早于 `from`

示例：`GET /api/trend?node=backend-1&points=600`。

单节点响应包含 `node`、`points`、降采样前点数 `total`、是否降采样 `downsampled`、`from` 和 `to`。使用 `GET /api/trend?all=1&points=600` 可一次获取全部节点，响应包含按节点名称索引的点数组集合 `series`、采集间隔 `interval_ms` 及统一的 `from` 和 `to`。

每个点包含 `time`、`qps` 及可选的采集错误 `error`。原始样本间隔达到两倍配置采集间隔时，下一个代表点携带 `break_before: true`，绘图时从该点重新起线。无数据的节点返回空数组。

超过点数上限时按连续采样桶取代表点：桶内存在采集错误时保留错误点，否则选择 QPS 最大的样本。异常桶使趋势折线中断；降采样不改变内存中的完整历史。参数格式或范围不合法返回 400，未登录返回 401。

## 缓存滚动窗口汇总

`/api/summary` 的 `cache_window` 只汇总已纳管网关提供的有效统计，不包含后端，也不依赖控制器是否已保留 24 小时历史。窗口固定为滚动 86400 秒，采样精度 10 秒。

字段 | 含义
---|---
`window_seconds` | 固定为 `86400`
`available` | 是否至少存在一个有效网关结果
`complete` | 所有纳管网关均提供有效的完整窗口时为 true
`expected` / `reporting` | 应采集网关数、提供有效窗口的网关数
`covered_seconds` | 有效结果中最短的实际覆盖时长
`cache_hits` / `stale` | 有效网关窗口次数之和，十进制字符串；无有效结果时为空字符串
`blocked` / `blocked_reporting` | 最近 24 小时屏蔽请求总数及提供该指标的网关数。无有效样本时省略 `blocked`
`nodes` | 各网关的 `name`、`available`、`complete`、`covered_seconds` 及可选的 `reason`

窗口使用网关原始累计计数的差值计算，原累计指标保持不变。节点采集异常、结果过期、身份不符、缺少窗口、没有有效基线或格式无效时不参与求和，页面显示缺失或不可用；有效的零次仍显示为零。超过三倍采集间隔加 10 秒的旧样本失效，此阈值至少 30 秒、最多 2 分钟。网关窗口时间与本次采样时间差不得超过 1 分钟。

网关重启后覆盖不足时返回部分窗口并标明覆盖秒数。控制器重启不清除网关窗口；网关也不持久化这些统计。多个独立控制器读取同一网关时使用相同口径，具体数值随各自采集时间刷新。完整指标历史继续遵循 `history_retention`。

## 域名屏蔽

管理员通过公共配置的 `blocks` 字段管理屏蔽规则。`POST /api/blocks/import/preview` 接收 `node`、可选的 `group` 和 `data`。文件对象 `data` 包含 `format`（`hmengine-dns-blocks/1`）和 `blocks` 数组。预览返回合并后的 `state`、`added`、`overwritten`、`changed`。确认时按预览版本提交完整公共状态。

`POST /api/diagnose` 的 `block_supported` 表示所选后端是否提供规则详情。支持时，`view` 为查询匹配的视图，`block` 为命中的规则名和规则视图，未命中时为 null。
