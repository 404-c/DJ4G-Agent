# 架构与数据流

本文说明 DJ4G-Agent 在设备端的组成、端口、协议与关键状态机。实现以 `cmd/airsim-integrated`（集成版单进程）为准；
`components/` 下是同一套能力的独立组件版本，供拆分部署或对照排查。

## 1. 组件

| 组件 | 集成版位置 | 职责 |
| --- | --- | --- |
| 模块 Agent | 进程内 | 串口 AT/URC、短信、QMI VoLTE、通话状态（CLCC） |
| 语音服务（mu300voice） | `:8575`（127.0.0.1） | 拨号/接听/挂断、早期媒体、PCM 启停 |
| App 协议桥 | `:8581` | `/api/calls/*`、`/api/sms/*`、签名校验、会话 |
| PCM 桥 | `:8582` | 音频采集/播放（App 侧 8 kHz；默认厂商路由内部 48k/16k 采集后重采样），增益与录音 |
| TLS 前端 | `:9543/:9544/:9545` | 公网直连入口，反向代理到 8580/8581/8582 |
| Relay/云端 | `:19446` | 命令通道、状态心跳、媒体 WS、推送 |
| 录音服务 | `:8790` | 录音列表/试听/下载（token 保护） |
| 网页语音（可选） | `/var/run/airsim-webphone/phone.sock` | [LuCI 同源 WSS](R51.md#可选配置)，核对 HTTPS 来源及会话权限后连接本机网关 |
| LuCI 插件 | `/www/luci-static/...` | 状态看板、配对、短信、录音、设置 |

## 2. 三种控制链路

```
① 局域网 VoWLAN      iPhone ──(mDNS/固定 IP)──▶ :8581 / :8582
② 公网 TLS 直连      iPhone ──TLS──▶ :9544 ──▶ 192.168.31.1:8581（媒体 :9545 ──▶ :8582）
③ 云端 Relay         iPhone ──HTTPS──▶ Relay ──命令/事件──▶ 设备 :19446（媒体走 WSS）
```

客户端会按网络变化在 ①/②/③ 之间切换；设备端三种入口最终都落到同一套 `/api/calls/*` 处理与同一个通话簿。

## 3. 控制 API（App 协议）

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/api/calls/status` | 当前通话 + 历史 + revision |
| GET | `/api/calls/events?after=` | 通话事件长轮询 |
| POST | `/api/calls/resolve` | 推送来电身份绑定（含 `local:` 展示身份） |
| POST | `/api/calls/dial` / `answer` / `reject` / `hangup` / `dtmf` | 通话控制 |
| POST | `/api/calls/audio/host/warmup` / `register` | 接听前预热、音频宿主登记 |
| GET/POST | `/api/sms`、`/api/sms/ack`、`/api/sms/send` | 短信 |
| POST | `/api/push/register`、`/api/push/mode` | 推送注册与模式 |
| GET | `/api/events` | Agent 事件长轮询（调试/状态） |
| GET | `/api/debug?after=&limit=` | App「Verbose 调试」读取设备事件 |

**签名**：请求头 `X-AirSIM-VoWLAN-Version: 1`、`-Nonce`、`-Timestamp`、`-Signature`。
签名内容为 `METHOD\nPATH\nsha256(body)\nts\nnonce` 的 HMAC-SHA256；时间戳窗口 ±30s，nonce 进重放缓存（约 61s）。
校验失败一律 401，不区分“没带”和“签名错”。

## 4. 通话身份

- 设备侧 call id：`mu300-at<slot>-<毫秒时间戳>-<seq>`，由通话簿在发现新通话时生成，**贯穿通话生命周期不变**；
- App 侧展示身份：`local:<base64(agent_id)>:<generation>:<uuid>`，只在客户端内部使用；
- `/api/calls/resolve` 的匹配顺序：
  1. 与设备 call id 完全一致 → 200；
  2. `local:` 形式 → 解出 agent，校验归属后按**当前唯一响铃来电**绑定（1.5s 内重查 CLCC，多通不猜）；
  3. 其余 → 409（`call not found` / `call identity mismatch`）。
- 通话簿保留瞬时缺失的确认窗口。查询失败不更新缺失状态。拒接或挂断后，只有连续两次有效查询均找不到目标才将其记为结束。
- 拨号前和预热后复查通话列表、通话簿与媒体状态。若拨号结果不明，不切换到 ATD 补拨。最近 32 个带操作 ID 的拨号请求可在进程内去重，重启后清空。
- 接听、拒接和挂断按完整通话 ID 串行执行。仅本机非云端接听、当时恰有一通响铃来电时，可兼容客户端省略 ID 的请求。

## 5. 语音与早期媒体

r51 的上行缓冲在播放中遇到空队列时最多等到当前计划时刻后 14 毫秒。统计区分启动填充、运行填充和补到帧。录音导出时按本地音量选择固定增益，依据相加后的实际峰值限制整段混音，详见[通话与录音](R51.md#通话与录音)。

QDC507 上行默认直通。启用 `AIRSIM_UPLINK_JITTER=1` 后，手机送来的音频按 20 毫秒帧缓冲。目标从 2 帧起步，最高 5 帧，队列上限 12 帧。`audio.last_uplink_session` 记录帧间隔、欠载、丢弃及成功写入的帧数。下行可独立开启 `AIRSIM_DOWNLINK_PACER=1`，用 `AIRSIM_PACER_TARGET` 指定起始帧数。两种缓冲均默认关闭，详见 [r50 说明](R50.md)。

接通时先交接早期媒体和声卡占用。没有预热任务时跳过额外等待。有规律的短缺帧可用上一帧的语音周期平滑衔接，最长 40 毫秒。长时间中断不会循环播放旧语音。诊断只保留最近 48 个相对时间事件和数值统计。

设备端有两条音频后端，默认走第一条：

```
① 默认（厂商路由，已验证）
   运营商 ──VoLTE──▶ 模组(Android 3.18.44)
        ──adb/mavo-pcm-bridge──▶ qdc507pcm / usb-audio ──▶ PCM 桥(:8582) ──▶ App(8 kHz)
② 纯 UAC（实验，AIRSIM_AUDIO_BACKEND=uac）
   运营商 ──VoLTE──▶ 模组 ──标准 USB 音频(/dev/snd, Baiwang)──▶ PCM 桥 ──▶ App(8 kHz)
```

- 默认路径需要 adb 与模组侧路由助手，**接通前提示音**（空号/忙/被挂断）也从这条路走；
- 纯 UAC 路径本身不启动 adb/路由，但**只负责“取音频”，不负责让模组产生音频**：QDC507 的 VoLTE PCM 必须由模组侧 `mavo-pcm-bridge --voice-route-session` 打开 `hw:0,4` 并写入 USB UAC（`f_audio=1`），主机 `hw:CARD=Baiwang` 才有通话音频（CellBridge 架构文档同样描述：mavo-pcm-bridge → f_audio → 主机 hw:0,0）。2026-12-01 实测：停掉厂商路由后，即使 `f_audio=1`，App 下行 `downlink_peak` 全程为 0（仅噪声底），上行正常；因此**纯 UAC 只在厂商路由已就绪时可用，不能单独作为日常后端**；
- 接通前（早期媒体）只下行转发运营商提示音；未接通不发计时、不上行；
- 预热（prewarm）在拨号/来电时启动，接管时排空旧帧，避免“提示音变杂音/满幅噪声”；
- 下行基础衰减与用户增益分开处理。QDC507 会话启动时读取[三项音量](R52.md)，下行共用，上行按来源处理。已认证 App 的双向语音在本机回环连接使用 `AIRSIMAPP1` 标识，外部协议保持不变。网页在 AudioWorklet 中处理麦克风，网关对这一路不重复增加上行增益。
- r54 在本机 7580 使用独立的网页握手 `AIRSIMWEB1`，带服务端确认的通话标识。录音器只接收与当前录音标识一致的完整 PCM 帧。网页重连沿用原标识。写盘走独立队列，最多容纳 100 帧。存储阻塞时跳过超出容量的录音帧，避免拖慢实时语音。客户端和手表协议保持不变。
- [r56](R56.md) 在发现、配对、状态及中继心跳中统一设备信息。短信保存来源线路，回复和指定线路的命令在提交前检查当前 SIM。通知重试独立于运营商短信提交。
- [r55](R55.md) 将录音写入队列用于直连、中继和网页通话。队列溢出或写盘失败时保留原始轨道，跳过不完整的导出。按组清理仅处理成功导出并带管理标记的录音。诊断统计以通话标识关联，重连后合并。
- 录音分三段：`*-out-*.wav`（混音）、`-remote`（对方）、`-local`（自己），按天归档到 `/opt/airsim/recordings/`；
- 云端媒体传输协商：Agent 只宣告 `legacy_pcm`（`internal/cloudagent/push.go`），App 请求 `webrtc` 时会按能力列表回退到 `legacy_pcm`（`media_health.go`），不会假装支持未实现协议；要新增 WebRTC 属于独立功能。

## 6. 推送与 CallKit

```
新来电 → 通话簿生成 call id → POST <relay>/v2/events/call
      → Relay → APNs(VoIP) → iPhone PushKit → CallKit 上报
```

- 集成版**只保留设备端一条来电推送**；云端 agent 从 Android/Telecom 侧再推一次会产生第二个 `call_uuid`，
  客户端会二次上报 CallKit（`incomingcall 2`）并引发出按钮 `requesttransaction 4/5`；
- 推送去重键是 call id，失败可重试；
- App 的 `resolve` 用于把推送身份绑定到设备通话；绑定成功后才有 `PUSH_IDENTITY_BOUND`。

## 7. 云端 Relay

云端命令转到本机后，必须核对 HTTP 状态和具体操作的成功字段，例如拨号的 `dialing`、短信的 `sent`。出错或回执缺失时不报告成功。

- 设备主动连 Relay：命令通道（WebSocket + 轮询兜底）、状态心跳、媒体 WS；
- 命令带 `command_id`、过期时间与归属校验；重复/迟到命令按幂等或拒绝处理；
- 云端媒体桥按顺序组装 320 字节的 PCM 帧。声卡侧已控制节拍时，不再叠加额外的播放等待。重连时复核当前通话归属。
- 转发到明确配置的 HTTPS 上游，拒绝自动跳转。日志省略推送正文、凭据及私有地址。

## 8. TLS 前端（公网直连）

- 9543 配对、9544 控制、9545 媒体；反向代理使用 LAN 地址出站，复用网关的私网配对校验；
- 控制端口禁用 HTTP/2（避免网络切换后把控制 POST 复用到失效连接）；
- 控制类 POST **与客户端连接解绑**：先读完小请求体，再用 `WithoutCancel`+30s 上限转发。
  这样 App 在命令到达后被 iOS 挂起（`client-gone`）也不会撤销已经到达的拒接/挂断；
- 证书热加载：默认 `/etc/ssl/acme/<域名>.fullchain.crt` + `.key`，可用 `AIRSIM_TLS_CERT` / `AIRSIM_TLS_KEY` 覆盖；
  Relay 侧证书用 `AIRSIM_RELAY_TLS_CERT` / `AIRSIM_RELAY_TLS_KEY`。
- 换网段时请核对实际探测到的 LAN 地址和手动指定的 PCM 地址，见[安装配置](INSTALL.md)。

## 9. 短信

- 集成版 QDC507 接收和发送均使用 PDU 模式。按 SIM、发件人、分片引用和时间窗口重组。先持久化，再复核 SIM 及槽位内容。写入失败时保留原槽位。
- LuCI 通过本机维护接口读取与集成版相同的短信库。单条操作使用稳定标识，批量清空在写入前重新比对整份列表。
- 发送时只查询当前 SIM 的短信中心。只读查询最多两次，失败则停止。提交命令不会因此重发。
- 每一分段收到有效的 `+CMGS` 引用和 `OK` 才计入已提交段数。接受提交不代表已投递。
- App 侧使用 `/api/sms`、`/api/sms/ack` 和 `/api/sms/send`，与通话共用签名和设备归属检查。

## 10. 状态与落盘

| 路径 | 内容 |
| --- | --- |
| `/root/dj4g/sms.json` | 已保存的短信，备份时按隐私数据处理 |
| `/root/dj4g/sms.json.pending` | 未收齐的分段和短期去重记录，权限 0600 |
| `/opt/airsim/data` | 配对、推送注册、云端媒体凭据等 |
| `/opt/airsim/recordings/<date>/` | 录音 |
| `/var/lib/mu300voice.revbase` | 事件 revision 基线（重启后保持单调） |
| `/run/airsim-*` | 运行时标记（answer source、cloud media 凭据、音频宿主） |

## 11. 失败与恢复原则

- 模组状态不可靠或目标身份不明确时，暂停控制并提示重查。已确认结束的目标可以返回 `already_ended`。重复命令不得作用于下一通电话。
- 本机 `GET http://127.0.0.1:8575/maintenance/idle` 检查控制锁、短信提交、模组通话、通话簿、媒体和预热状态。只有 HTTP 204 表示本次确认空闲。检查结果不保证设备在稍后仍然空闲。
- 后端切换与实际维护共用互斥锁。切入随行号前确认组件可用，切回 AirSIM 前用[本机检查工具](../../cmd/suixinghao-check/README.md)复核设备与通话状态。检查结果不明确时停止切换。
- 完整性守护每分钟检查一次，只采用与记录摘要相符的本机副本。若有随行号标记或维护暂停标记，暂缓恢复。运行中的 Agent 还必须确认空闲。
- 调试事件遮盖通话号码。媒体日志不输出带凭据的完整 URL。提交排障材料前仍须删除个人信息和凭据，旧日志不会随升级清除。
