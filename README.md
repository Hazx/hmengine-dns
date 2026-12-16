# HMengine-DNS

HMengine-DNS 是用于内网的 DNS 解析与管理系统，提供互联网 DNS 转发、缓存加速、内网域名管理、后端高可用和 Web 运维管理。

# 项目组成

模块 | 用途 | 模块说明
---|---|---
gateway | TCP/UDP DNS 入口、轮询转发、缓存与后端心跳检测 | [网关说明](gateway/README.md)
backend | 内网解析、上游查询、SQLite 持久化、Raft 集群与管理 API | [后端说明](backend/README.md)
controller | Web 管理、节点控制、指标采集与历史展示 | [控制器说明](controller/README.md)

三个组件均为自包含的独立 Go 项目，各自提供源码、`go.mod`、`go.sum`、配置示例、Dockerfile 和 `build.sh`。可单独复制任一组件目录进行测试、编译和镜像构建，不依赖本仓库其他组件或根目录的构建文件。

部署时将组件目录的 `config.example.yaml` 复制为 `config.yaml`，按中文注释填写必填项。模板列出各组件的配置项及默认值，空列表的成员字段以注释示例提供。

# 项目说明

网关监听 TCP/UDP 53，通过后端心跳接口选择健康节点并轮询请求。缓存按原始客户端与后端来源隔离，支持正负缓存、热点请求合并、预刷新及按域名、区域、记录类型清理。所有后端心跳失联时，保留缓存并使用已有过期记录响应；至少一个后端心跳恢复后重新按 TTL 查询刷新。

网关默认缓存预算为 `128MB`，可通过 `cache_memory` 调整。缓存容量不足时淘汰最久未使用的记录。容量使用 `MB`、`GB`，按 1024 进位。

后端将内网域名记录加载到内存，支持解析区域、解析视图、条件转发、上游组、域名策略和临时记录。业务与审计使用独立 SQLite 数据库，重要变更通过同事务审计事件可靠转存。Raft 集群自动选举 master，仅 master 接受公共业务变更，其他节点仍提供解析与本地控制接口。

控制器包含 Go API 服务与内嵌管理页面，浏览器只调用控制器 API。支持管理员、运维操作员、只读用户，提供域名与分类备注管理、配置预览、节点暂停/恢复/刷新、解析诊断、审计查询和备份恢复。平台标题可通过“平台备注”区分部署环境。三个组件在各自 `config.yaml` 中配置一致的 `internal_password`，内部 API 双向签名认证，后端 Raft 连接使用双向 TLS；内置 `admin` 登录密码通过控制器配置中的 `admin_password` 设置，网页不能修改该账户。

指标历史保存在各控制器内存中，默认保留 6 小时；控制器实例彼此独立。全部控制器离线不影响网关和后端解析、心跳、选举或同步。

各组件默认基于 `ubuntu:resolute-20261123` 构建 Docker 镜像，基础镜像可由对应 `build.sh` 配置。镜像名称通过 `--image` 指定，构建及部署方法见各模块说明。

镜像构建使用清华 Ubuntu 软件包镜像和 `goproxy.cn` 下载依赖，保留 APT 签名和 Go 模块校验。

镜像归档默认导出至与“代码”目录同级的 `output/`，各组件构建脚本中的默认路径为 `${project_dir}/../../output`；可通过 `OUTPUT_DIR` 或 `--output` 配置导出位置。

# 镜像与版本

三个组件默认版本均为 `1.0-r0`，共用镜像路径 `hazx/hmengine-dns`：

组件 | 默认镜像
---|---
gateway | `hazx/hmengine-dns:gateway-1.0-r0`
backend | `hazx/hmengine-dns:backend-1.0-r0`
controller | `hazx/hmengine-dns:controller-1.0-r0`

镜像路径和 tag 在各组件独立的 `build.sh` 前部配置。程序启动日志输出实际版本，Web 页面展示控制器与各节点版本；版本默认不随构建或修改自动递增。
