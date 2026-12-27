# 控制器前端许可说明 / Controller web notices

## 中文

控制器的浮动消息参考了 HMengine-Flow 桌面客户端的消息实现。该客户端的 `client-gui/package.json` 声明 `GPL-3.0-or-later`。下表标明相关范围，沿用该实现的部分保留上游许可，见 [GNU GPL 第 3 版原文](licenses/GPL-3.0.txt)。

| 控制器文件 / Controller file | 相关内容 / Scope | 上游文件 / Upstream file |
|---|---|---|
| [web/app.js](web/app.js) | 消息计时、关闭、淡出与悬停处理 / Timing, dismissal, fading and hover handling | `client-gui/src/renderer.cjs` |
| [web/style.css](web/style.css) | `#message` 相关样式与消息动画 / Message styles and animations | `client-gui/src/style.css` |
| [web/index.html](web/index.html) | `#message` 消息区域的结构 / Message markup | `client-gui/src/index.html` |

2026-12-17，HMengine-DNS 将消息处理适配到控制器的页面结构和弹窗交互。表中各文件的 HMengine-DNS 原创部分依 [AGPL-3.0-only](LICENSE) 发布。两种许可第 13 条规定了组合分发与远程网络交互的条件。针对本项目原创代码的另行许可不自动涵盖上游材料。

## English

The controller's floating messages draw on the HMengine-Flow desktop client. Its `client-gui/package.json` declares `GPL-3.0-or-later`. The table identifies the relevant parts. Material taken from that implementation retains its upstream license. See the [GNU GPL version 3 text](licenses/GPL-3.0.txt).

On 2026-12-17, HMengine-DNS adapted message handling to the controller's page structure and dialogs. Original HMengine-DNS portions in these files are licensed under [AGPL-3.0-only](LICENSE). Section 13 of each license addresses combined distribution and remote network interaction. Separate terms for original HMengine-DNS code do not automatically cover upstream material.
