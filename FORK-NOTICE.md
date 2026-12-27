# 个人自用声明与来源

本项目是作者**个人自用**的非官方维护分支，不对外提供商业分发或兼容承诺。

- 本项目用于作者自建的 OpenWrt 路由器、大疆 4G 模块和 AirSIM 客户端。
- 本仓库基于 AirSIM for MU300 与 [AirSIM](https://github.com/kai-wu-cortex/AirSIM) 的公开源码，包含设备端源码、LuCI、打包脚本与部署文档。
- 本项目不代表任何上游项目、商标或官方渠道。请勿暗示官方认可。
- 若上游作者提出要求，维护者可随时停止分发或删除本项目。
- 作者本人不以此牟利。AirSIM 采用 PolyForm Noncommercial 1.0.0，属于源码可用的非商业许可。商业用途需另行取得授权。非商业转发或引用请保留 LICENSE、NOTICE 与第三方许可文本。

## 设备端源码与历史来源

[DJ4G-Agent](https://github.com/404-c/DJ4G-Agent) 的代码基线和本地改动见[补丁记录](PATCHES.md)，快照与依赖哈希见 [SOURCES.md](SOURCES.md) 和 [sources.lock.json](third_party/sources.lock.json)。

2026-12-22 核对时，[AirSIM 主仓库](https://github.com/kai-wu-cortex/AirSIM)仍可公开访问，AirSIM for MU300 原地址 `kai-wu-cortex/airsim-mu300` 对公开访问返回 HTTP 404。仅凭此响应无法确认仓库是否已删除，参见 [GitHub 关于 404 的说明](https://docs.github.com/en/rest/using-the-rest-api/troubleshooting-the-rest-api#404-not-found-for-an-existing-resource)。同日核对时，`dikeckaan/mu300-audio` 和 `dikeckaan/mu300-audio-firmware` 也返回 404。下表保留这些历史地址以便追溯。

核对 MU300 的 `v0.1.0-r31` 时，可参考 [woniudaxia 的历史副本](https://github.com/woniudaxia/airsim-mu300/tree/f479d547a5e099be1c7b9fe488acf69ed1d4b09c)或 [StarryGuli 的历史副本](https://github.com/StarryGuli/airsim-mu300/tree/f479d547a5e099be1c7b9fe488acf69ed1d4b09c)。两个链接均固定到提交 `f479d547a5e099be1c7b9fe488acf69ed1d4b09c`，仅供源码比对。DJ4G-Agent 的安装、[离线构建](docs/dj4g-agent/BUILD.md)和 LuCI 更新均不依赖这些副本。

## 用到的上游项目与来源

| 上游项目 | 来源 | 许可证 | 本项目用它做什么 |
| --- | --- | --- | --- |
| AirSIM（iOS/Android 客户端 + Agent） | <https://github.com/kai-wu-cortex/AirSIM> | PolyForm Noncommercial 1.0.0 | iPhone 端 CallKit/PushKit、VoWLAN 协议、设备端 Agent 基线 |
| AirSIM for MU300 | `https://github.com/kai-wu-cortex/airsim-mu300`（历史地址） | PolyForm Noncommercial 1.0.0 | 自用分支的直接上游（OpenWrt/LuCI/音频/恢复） |
| mu300-linux | <https://github.com/dikeckaan/mu300-linux> | 以上游仓库声明为准 | 模块的 Linux/OpenWrt 平台、AT、短信服务 |
| mu300-audio | `https://github.com/dikeckaan/mu300-audio`（历史地址） | 内核模块 GPL-2.0；脚本/工具 MIT | 音频内核模块与工具（源码镜像保留归属） |
| DSP 固件 | `https://github.com/dikeckaan/mu300-audio-firmware`（历史地址） | 上游未声明（保留所有权利） | 仅缺失时按固定哈希回退，不在本项目授权范围 |
| 随行号（Suixinghao） | 上游项目 `deploy/unraid/`（MIT） | MIT | QDC507 语音路由助手脚本；模组侧厂商二进制单独说明 |
| OpenWrt | <https://openwrt.org> | GPL-2.0 及混合 | 运行平台（procd、rpcd、uclient、防火墙） |
| LuCI | <https://github.com/openwrt/luci> | Apache-2.0 | Web 管理框架 |
| alsa-lib / alsa-utils | <https://www.alsa-project.org> | LGPL-2.1+ / GPL-2.0+ | PCM 采集/播放 |
| Go 标准库与依赖 | 见 `go.mod` / `vendor/modules.txt` | BSD/MIT/Apache 等 | Agent 运行时 |
| Tailscale（可选） | <https://tailscale.com> | BSD-3-Clause | 可选配对/管理链路，不内嵌 |

完整清单与依赖许可证见 [THIRD_PARTY.md](THIRD_PARTY.md)。

## r51 网页通话和音频处理

本维护版新增的 [LuCI 网页语音服务](cmd/airsim-webphone)、[Nginx 模板](deploy/webphone)、录音导出和上行缓冲调整仅用于本仓库的路由器端集成。上游客户端和代码基线未变。[配置与验证范围](docs/dj4g-agent/R51.md)

## r50 本机服务适配

切换前的本机检查使用随行号 server-v0.2.0 的 [上游客户端和 MIT 许可](cmd/suixinghao-check/README.md)。其 YAML 依赖和许可独立保留。未包含 HiDeck 或随行号服务程序及用户配置。

## r52 通话音量

[三路音量控制](docs/dj4g-agent/R52.md)、网页麦克风峰值保护和 QDC507 本机音频来源识别由本仓库维护。未改动 AirSIM 手机客户端和上游源码基线。

## r53 项目链接

[LuCI 维护页与备用设置页](docs/dj4g-agent/R53.md)中的链接现在指向本仓库。上游项目的作者、许可和源码来源记录保持不变。

## r54 网页通话与短信

[网页语音重连、网页分轨录音、通话记录、音频诊断与短信通知设置](docs/dj4g-agent/R54.md)由本仓库在网关和 LuCI 侧实现。保留原版 AirSIM 客户端和上游来源，已配对设备的通知加密能力取决于客户端和中继支持。

## r55 音频与录音管理

[自适应缓冲、通话质量统计、分轨回放和录音保留策略](docs/dj4g-agent/R55.md)由本仓库在路由器端实现。沿用现有 AirSIM 客户端。

## r56 短信线路与推送回执

[原卡校验、通知详情和 DJ4G 设备识别](docs/dj4g-agent/R56.md)在本仓库的路由器端实现。沿用原版 AirSIM 客户端，线路信息仅表示当前模块的单张实体 SIM。
