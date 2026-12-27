# DJ4G-Agent 维护交接

**2026-12-27　[版本 r56](R56.md)**　核对设备 ID、原有配对、单卡线路和通知详情。联调时分别记录运营商提交、推送回执和手机同步结果，避免因推送失败而重复提交短信。

**2026-12-27　[版本 r55](R55.md)**　升级后在维护页核对构建来源，确认已有录音、配对和三路音量保留。诊断时结合帧间断和本机缓冲统计，不能据此推断对端听感。

**2026-12-26　[版本 r54](R54.md)**　配套更新网关、网页语音服务和 LuCI。复查断线恢复是否保持原通话，录音是否正确关联，并在短信页确认通知隐私状态。回退前先关闭云端短信推送。

**2026-12-25　[版本 r53](R53.md)**　验证“打开项目 Release”时请分别检查发布列表和有效版本详情。浏览器仍使用旧链接时先强制刷新。

**2026-12-25　[版本 r52](R52.md)**　设备概览使用三条滑杆。升级时保留旧增益和网页站点配置，确认网页麦克风没有叠加 App 增益。正式包的真实通话听感仍需按设备验证。

**2026-12-25　[版本 r51](R51.md)**　概览接听和拨号共用现有 HTTPS 站点，网页语音需单独启用。升级前备份来源文件和 Nginx 配置。录音增益只作用于新导出文件，迟到帧处理沿用上行缓冲开关。

**2026-12-23　[版本 r50](R50.md)**　更新通话时序、短信持久化、双模式切换和推送隐私。按[安装指南](INSTALL.md)核对依赖与原有配置，尤其注意单独部署的维护脚本、未收齐的短信分段和自建推送地址。硬件验收范围见[验证记录](R50.md#验证范围)。

**2026-12-22　[版本 r49](R49.md)** 已同步通话保护、短信与云端回执、上行缓冲和维护检查。部署前核对[安装指南](INSTALL.md)与[构建指南](BUILD.md)。以下旧版本记录仅供追溯，请勿据此推断当前设备状态。

- 2026-12-21：核对 GitHub 上游并适配：AirSIM v0.9.12（`fa53a1db`，iOS 220 / Android 160；Linux Agent 仍 v0.4.7，module-agent 无变化）只涉及客户端/relay-worker/docs；`airsim-mu300` v0.1.0-r31（`f479d547`）的 R29–R31 多为 U30 专用（6.18 双内核、5V 充电、手动心跳、更新下载），本机不适用、未移植。移植了 iOS 0.9.11+ 直连配对必需的 `registration_proof`（`/pair/v1/claim` 用 HMAC 绑定原始加密注册字节，配单测），并合并豆包 r47（短信重复清理/空槽位修复）；发布 r48。基线 pin/来源/文档同步到 v0.9.12。
- 2026-12-20：r46 修正提交地址。国内手机号补 +86，短号保留本地编码，未验证真实投递。
- 2026-12-20：r45 修正短信 PDU 的十六进制编码和 SMSC 字段，并返回明确的发送错误。
- 2026-12-16：接电话双方很卡：App 在 14:29 同时有来电 + 回拨占线（两路 live），模组单 PCM 音频被搅乱（通话前 14s 下行字节忽 0 忽 32KB，另外一路结束后恢复 16.3KB/s 稳定）；r44 防多路：拨号前/预热后实时 CLCC 清槽、多路并存拒绝接听、定向挂断按槽位 CHLD=1x+forceEndTarget、snapshot active 优先已接通；init 补传音频 env。
- 2026-12-15：r42 回退后日志仍 fast rebuild→prewarm not ready 2.5s；分析录音：r38 唯一真实运营商提示音是“重建路由后再预热”；r43 拨号顺序固定为 stop 旧预热→同步重建路由→新预热→拨号，空闲不再 stop，早媒体等 6s。
- 2026-12-15：把 guard/voice/early_media 三个文件整体回退到 r34（固件升级前、提示音正常时的实现），仅保留 arecord/aplay 回退；r42 不再自己猜时序。
- 2026-12-15：r40 仍无提示音根因=guard 空闲分支每250ms POST /prewarm/stop，把拨号入口刚同步起好的预热立刻杀掉；r41 空闲分支不再 stop（旧预热由下次拨号先清）。
- 2026-12-15：r39 后仍有提示音缺失：guardRouteReady 在 f_audio 活跃时误判→拨号时无谓重建 5s+，且旧预热可能静音；r40 拨号先 stop 旧预热→直接起新预热（0.2s），失败才重建路由。
- 2026-12-15：r38 空号已能听提示音，但自呼/拒接仍丢：guard 在拨号瞬间重建路由杀掉刚起的预热；r39 预热就绪时跳过重建（不保留空闲预热），早媒体等 6s。
- 2026-12-15：r37 的空闲预热实际拿到静音（跳过重建导致提示音消失），r38 回退为空闲不预热、拨号时重建路由后接管预热，早媒体等待 2.5→6s。
- 2026-12-15：修复早媒体提示音丢失：空闲保持预热、已有预热时不再重建路由、早媒体等待 2.5→4s；r37。
- 2026-12-15：固件升级丢了 `alsa-utils`，UAC 通话 after-answer 下行 `arecord` 缺失（对方无声）→ ipk 内置 `arecord`/`aplay` 并加 `alsa-lib` 依赖，r35 已修。
- 2026-12-15：发送长短信改为 PDU 模式 + UDH concat（GSM7 153 字/条、UCS2 67 字/条，接收方合并为一条）；LuCI 输入上限 70→1000 字；`/api/sms/send` 返回实际分片数。
## 历史交接记录

> 给接手这个项目的另一个对话/agent 看：先读完本文，再按第 8 节的顺序读代码和验证。
> 初始记录于 2026-12-01，后续版本以页首链接为准。

## 0. 一句话

把插在 **Xiaomi BE10000 路由器**上的**大疆 4G 模块**接成 AirSIM 电话网关的设备端 Agent（Go），
包含 LuCI 插件、ipk 打包、一键部署、CI/Release 和通话录音分析工具。项目为**个人自用分支**（非上游官方发布）。

- 2026-12-13：上游基线已同步到 AirSIM v0.9.10（`b259ccb9`）；本次上游只改 iOS/Android 客户端与文档，`module/module-agent` 与 v0.9.9 逐文件一致，Linux Agent 仍 v0.4.7，设备端 r32 无需变更。

## 1. 仓库与链接

| 内容 | 地址 |
| --- | --- |
| 主仓库（源码+文档+Release） | https://github.com/404-c/DJ4G-Agent |
| 最新 Release（ipk） | https://github.com/404-c/DJ4G-Agent/releases |
| 本地工作目录 | `~/DJ4G-Agent` |
| 已归档的旧文档仓库 | https://github.com/404-c/dj4g-agent-archive（只读） |
| 上游项目（来源声明） | [AirSIM](https://github.com/kai-wu-cortex/AirSIM) 与 [MU300 历史来源](../../FORK-NOTICE.md) |

分支 `main`；CI 在每次 push 跑（编译/单测/脚本检查/构建 ipk/校验包结构），打 `v*` tag 自动发版。

## 2. 设备与凭据（**不要写进仓库**）

- 路由器：Xiaomi BE10000（Wi-Fi 7，ipq95xx，iStoreOS/QWRT 25.12.2，内核 5.4.213，aarch64），LAN `192.168.31.1`；
- 模块：大疆 4G 模块（DJI Cellular，USB product `Baiwang`）；
- SSH：`root@192.168.31.1`，**密码不入库**，由项目所有者私下提供。
  设备 dropbear 对**短时间大量新建连接**会短暂限速（表现为 `Connection reset` / `Permission denied`，约 1 分钟后恢复）；
  仓库脚本已通过 `scripts/ssh-lib.sh` **复用单条 SSH 连接**（ControlMaster/ControlPersist）规避；手敲 ssh 时也建议加
  `-o ControlMaster=auto -o ControlPath=/tmp/.dj4g-ssh.$(id -u).sock -o ControlPersist=180`；
- 证书：`/etc/ssl/acme/<域名>.fullchain.crt|.key`、Relay 证书在 `/etc/acme/<域名>_ecc/`；
- 配对/推送/Relay 凭据：`/opt/airsim/data/`（`vowlan-clients.json`、`push.json` 等，**不要外传**）。

## 3. r48 参考设备历史快照（2026-12-21）

- 设备上通过 opkg 安装了 `dj4g-agent 0.1.2-r48`（二进制 md5 `adf083b5...`），服务 `DJ4G-Agent`（procd）运行中，`/usr/bin/DJ4G-Agent`；
- 在线更新通道已改为本仓库 404-c/DJ4G-Agent 的 ipk，并在 GitHub API 限流时自动回退 `releases/latest` 302 重定向（不消耗 API 额度）（rpcd `updates`/`update_install` → 本机 7581 管理接口 → detached worker：停服务 → `opkg install --force-reinstall` → 核对版本 → 拉起服务），已在设备上实测 0.1.2-r1→r3→r4→r5（首次签名校验）→r6 在线升级成功；发布签名（Ed25519）与维护页/更新入口均已启用；不再使用上游 airsim-mu300 的 APK/pem 通道；
- 推送注册：App 回写的 http relay URL 会规范成 `AIRSIM_RELAY_PUBLIC_URL` 的 https 地址；每 2 分钟重放 `/v1/devices/register`，短信推送失败会补注册；
- 外网录音：nginx `example-admin.conf` 已加 `/airsim-recordings/` → `192.168.31.1:8790` 反代，LuCI 在 HTTPS 下自动用同源地址播放；
- 双模式：`/usr/libexec/airsim-mode set airsim|suixinghao`（或 LuCI 维护页）在 AirSIM 与随行号原厂后端之间二选一，切换会断开当前通话；详见 INSTALL.md「双模式」。
- 音频后端：**默认厂商路由**（`AIRSIM_AUDIO_BACKEND` 为空），`/etc/airsim/pcm-gain.conf`：下行 0 dB / **上行 0 dB**（2026-12-01 起；此前 +4 dB 时约 24% 上行样本触发限幅）；
- TLS：`AIRSIM_TLS_CERT/KEY`、Relay 参数在 `/etc/airsim/agent.env`（conffile，升级保留）；
- 已验证：来电/去电、早期媒体、双向通话、短信收发与推送（push 202）、录音；
- 交接前状态检查命令：

```sh
ssh root@192.168.31.1 'curl -s -o /dev/null -w "%{http_code}\n" http://127.0.0.1:7581/status; opkg list-installed | grep dj4g'
```

## 4. 代码结构地图

| 路径 | 内容 |
| --- | --- |
| `cmd/airsim-integrated/` | 集成版主程序（AT/短信/通话/语音/PCM/录音/TLS/Relay/推送/守护），部署为 `/usr/bin/DJ4G-Agent` |
| `internal/audio/` | 音频桥：QDC507 路由与 UAC 两种后端、早期媒体、增益/限幅 |
| `internal/gateway/` | AirSIM 网关协议（签名、PCM/watch/early media 会话、健康接口） |
| `internal/gatewayd/` | 独立网关入口（旧部署/对照） |
| `components/` | 拆分组件（dj4g-agent/mu300voice/cloud-media/relay-shim/api-shim/recorder/airsimtls） |
| `packaging/openwrt/` | LuCI 插件（视图/菜单/ACL/rpcd，已与设备同步） |
| `packaging/ipk/` | ipk 构建（`build-ipk.sh`，gzip tar 容器 + control/data） |
| `scripts/deploy-dj4g.sh` | 全新/完整部署 |
| `scripts/audio-quality.sh` | 对最近一通三段录音做客观指标分析（可选 PESQ） |
| `cmd/testresponder/` | 单机测试应答器（**当前不可用**，见第 7 节） |
| `deploy/device/` | 参考设备实际在用的运维脚本（脱敏） |
| `docs/dj4g-agent/` | ARCHITECTURE / INSTALL / BUILD / TROUBLESHOOTING / WORKLOG |
| `.github/workflows/` | `ci.yml`（push/PR）、`release.yml`（tag） |

## 5. 日常命令

```sh
cd ~/DJ4G-Agent
make push ROUTER=root@192.168.31.1 ROUTER_PASS='***'   # 改代码后：构建→更新设备→重启→查 status（复用单连接）
ROUTER=root@192.168.31.1 ROUTER_PASS='***' scripts/push-binary.sh   # 同上，不经 make
scripts/install-ssh-config.sh                # 手敲 ssh 也复用连接（之后 `ssh dj4g`）
ROUTER=root@192.168.31.1 ROUTER_PASS='***' scripts/ssh-shell.sh   # 交互 shell（复用连接）
make deploy ROUTER=... GEN_CERT_CN=...                 # 空设备完整部署（二进制+助手+init）
make ipk                                                # 从 VERSION 读取版本
# 仅在版本、隐私、构建和发布授权均确认后，推送对应的新标签
make test / make doctor / make clean
ROUTER=root@192.168.31.1 ROUTER_PASS='***' scripts/audio-quality.sh   # 分析最近一通录音
```

## 6. 协议与端口

- 8580 配对 / 8581 控制 / 8582 PCM（局域网）；9543/9544/9545 公网 TLS（配对/控制/媒体）；19446 Relay；8790 录音；8575 语音服务（仅 127.0.0.1）；
- App 请求签名：`X-AirSIM-VoWLAN-Version/Nonce/Timestamp/Signature`，HMAC-SHA256，±30s，nonce 防重放；
- 通话 id：`mu300-at<slot>-<ms>-<seq>`（**保留旧前缀，勿改**）；PCM：8 kHz/mono/S16LE，320 字节 20ms 帧；
- 音频路径：App → 8582 → 8682（网关）→ 7580（语音服务）→ 模组（厂商路由 `usb-audio/pcm` 或 UAC `hw:CARD=Baiwang`）。

## 7. 已知问题与边界（交接重点）

1. **纯 UAC 后端**：厂商路由（`f_audio`）占用时切 UAC 会导致整通无声；删 `AIRSIM_AUDIO_BACKEND` 重启即恢复（实测，见排障 11.5）。UAC 下早期媒体提示音不可用。
2. **testresponder 注入不可用**：注入的 WAV 在网关侧完全干净（录音验证），但对方听到失真——真 App 会驱动模组侧 Android 语音运行时，假会话等价不了；该设备上 Android 代理注册返回 409（见排障 11.6）。单机质量测试请用 App + 三段录音。
3. **App 侧问题**（issue https://github.com/kai-wu-cortex/AirSIM/issues/57）：锁屏/蜂窝下拒接请求发不出、CallKit 重复事务（`incomingcall 2`/`requesttransaction 4/5`）——设备端修不了。
4. **Docker 镜像**未实际构建/通话验证；x86 需重编 host 侧助手。
5. ipk 架构固定 `aarch64_cortex-a53`，换设备要改 `ARCH_PKG/GOARCH`。
6. 隐私：仓库不含配对凭据、证书私钥、录音、日志；`deploy/device/` 已脱敏。

## 8. 接手 agent 的建议步骤

1. 读：`README.md` → `docs/dj4g-agent/ARCHITECTURE.md` → `docs/dj4g-agent/TROUBLESHOOTING.md`；
2. 本地验证：`make test`、`make agent`；改代码后 `make push` 上设备，再 `curl 127.0.0.1:7581/status`；
3. 设备健康：`opkg list-installed | grep dj4g`、`/etc/init.d/DJ4G-Agent status`、`logread | grep -E "lan-ip:|audio backend|relay"`；
4. 改动前先看 `git log --oneline -10` 和 CI 状态；提交前跑 `make test`；
5. 需要通话质量对比：`scripts/audio-quality.sh`（录音三段）；真实听感以对方/10086 识别为准。

## 9. 合规

个人自用分支（PolyForm Noncommercial 1.0.0，非 OSI 开源）；上游来源与许可见 `FORK-NOTICE.md` / `THIRD_PARTY.md`；
分发/引用需保留许可与声明，不得暗示上游背书。
