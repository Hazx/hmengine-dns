# 第三方声明 / Third-party notices

各组件独立维护依赖清单和随附许可。下表的链接指向组件目录，复制单个组件时请保留其中的 `LICENSE`、声明文件和 `licenses/` 目录。

Each component contains its own dependency list and license texts. When copying a component, keep its `LICENSE`, notices and `licenses/` directory together.

| 组件 / Component | 声明 / Notices | 许可材料 / License files |
|---|---|---|
| 网关 / Gateway | [gateway](gateway/THIRD-PARTY-NOTICES.md) | [gateway/licenses](gateway/licenses/) |
| 后端 / Backend | [backend](backend/THIRD-PARTY-NOTICES.md) | [backend/licenses](backend/licenses/) |
| 控制器 / Controller | [controller](controller/THIRD-PARTY-NOTICES.md) · [前端 / Web](controller/WEB-NOTICES.md) | [controller/licenses](controller/licenses/) |

## 适用范围 / Scope

- 本项目[授权说明](LICENSING.md)仅涉及权利人有权许可的内容。第三方材料依各自的许可使用，原始版权、许可文本与例外条款继续适用。
- 分发包含 MPL-2.0 代码的后端程序时，请向接收者说明如何获取对应版本的受许可源码，包括对这些文件的修改。原始依赖的版本和源码位置见后端声明。
- 容器内的操作系统包另有各自的许可。可从对应镜像的 `/usr/share/doc/<package>/copyright` 和 `/usr/share/common-licenses/` 查阅相关信息。再分发镜像时请据实际版本、架构和各层内容核对所需声明及源码。

- The [project licensing guide](LICENSING.md) applies to material the rights holder is entitled to license. Third-party materials retain their own copyright notices, licenses and exceptions.
- When distributing a backend binary containing MPL-2.0 code, tell recipients how to obtain the corresponding covered source, including modifications to those files. The backend notices identify the upstream versions and sources.
- Operating system packages in containers carry their own licenses. Consult `/usr/share/doc/<package>/copyright` and `/usr/share/common-licenses/` in the relevant image. For redistribution, check the required notices and sources against the actual versions, architecture and layers.
