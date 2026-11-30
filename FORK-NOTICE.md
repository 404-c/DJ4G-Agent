# 个人自用声明与来源

本仓库是作者**个人自用**的分支（fork）自用版，不是上游官方发布，也不对外提供商业分发或支持。

- **用途**：仅用于作者本人的 OpenWrt 路由器 + 大疆 4G 模块 + AirSIM 客户端这一套自建设备；
- **性质**：基于下列上游公开源码的分支自用版；对上游代码的修改仅服务于本机部署，不承诺通用兼容；
- **不背书**：本分支不代表任何上游项目、商标或官方渠道；不得用于暗示官方认可；
- **可撤回**：若上游作者提出要求，本分支可随时停止分发/删除；
- **非商业**：作者本人不以此牟利；如需商业使用，请按各上游项目的许可另行取得授权。

## 上游来源与许可

| 上游项目 | 来源 | 许可证 | 本分支的使用方式 |
| --- | --- | --- | --- |
| AirSIM（iOS/Android 客户端 + Agent） | <https://github.com/kai-wu-cortex/AirSIM>（固定 commit 见 `SOURCES.md`） | PolyForm Noncommercial 1.0.0（源可用，非 OSI 开源） | 客户端协议、VoWLAN/CallKit、Agent 基线；本分支的设备端适配基于它 |
| AirSIM for MU300 | <https://github.com/kai-wu-cortex/airsim-mu300> | PolyForm Noncommercial 1.0.0 | 本分支的直接上游：OpenWrt 集成、LuCI 插件、音频/恢复流程 |
| mu300-linux | <https://github.com/dikeckaan/mu300-linux> | 以上游仓库声明为准 | 依赖已安装的平台/AT/短信服务，不分发系统镜像 |
| mu300-audio | <https://github.com/dikeckaan/mu300-audio> | 内核模块 GPL-2.0；脚本/工具 MIT | 音频内核模块与工具；源码镜像保留原始归属 |
| DSP 固件 | <https://github.com/dikeckaan/mu300-audio-firmware> | 上游未声明（保留所有权利） | 仅缺失时按固定 SHA-256 回退，不在本项目授权范围内 |
| 随行号（Suixinghao） | 上游项目 `deploy/unraid/`（MIT，Copyright 2026 Suixinghao contributors） | MIT | `third_party/qdc507-tools` 的语音路由脚本与助手（原样保留哈希） |
| OpenWrt / LuCI | <https://openwrt.org> / <https://github.com/openwrt/luci> | GPL-2.0 及混合 / Apache-2.0 | 运行平台与 Web 管理框架 |
| alsa-lib / alsa-utils | <https://www.alsa-project.org> | LGPL-2.1+ / GPL-2.0+ | PCM 采集/播放 |
| Go 标准库与依赖 | 见 `go.mod` / `vendor/modules.txt` | BSD/MIT/Apache 等 | Agent 运行时 |

> 精确版本、补丁与哈希：`SOURCES.md`、`third_party/sources.lock.json`、`go.mod`、`vendor/modules.txt`；
> 完整许可文本随发布包与 `licenses/` 一起保留。
