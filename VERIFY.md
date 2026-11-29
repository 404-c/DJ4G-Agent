# 验收清单（2026-11-28）

## 服务与端口

```
airsimd 8681/8682/8580(+8598 预热)   airsimtls 9544/9545
airsim-api-shim 8581                airsim-recorder 8582/8593
mu300voice 8575                     dj4g-agent 7577
airsim-cloud-media                  airsim-relay-shim 19446
airsim-cloud-agent 8576
```

## 功能自检

- [x] 本地拨号：`/api/calls/dial` 返回 call_id；挂断后 `active=null`（立即）
- [x] 云端拨号：relay 命令 → 本地 ATD → 里程碑五帧 → 音频启动
- [x] 云端媒体：`media owner=cloud` 接管；下行 60ms 缓冲 + 20ms 匀速
- [x] 短信发送：`{"sent":true}`
- [x] 短信接收：+CMTI → PDU 解码 → 长短信合并 → 入库（模组槽位立即释放）
- [x] 短信推送：`last_sms_id` 持续更新（APNs delivered）
- [x] 录音：每通三件套 `call-HHMMSS[-remote|-local].wav`
- [x] 云端状态：`/v1/devices/status` → device_name=DJ-4G、signal_dbm、sim_slots
- [x] 推送注册：call_push_ready / message_push_ready = true

## 启动脚本持久化项

- dj4g-agent `-serial /dev/ttyUSB2`
- mu300voice `-hideck http://127.0.0.1:7577`
- airsim-relay-shim 防火墙放行 `192.168.31.0/24`
- airsimd `AIRSIM_BIND_PORTS=8580,8681,8682` + `--pcm-uplink-gain-db 6`

## 已知限制（App 侧，无法从服务端修）

- 设备详情「电量」行（App 写死）
- 服务号（10086）在通话列表显示「SIM 未记录」（App infoLine 逻辑）
- 详情页「SIM 1」重复一行
- 挂断时偶发「Agent 未确认通话已结束」提示（通话已正常结束，约 0.3s 确认竞态）

## 架构合并（2026-11-28）

mu300voice 已合并进 dj4g-agent：单进程同时监听 7577（AT/短信）与 8575（App 协议），
AT 走进程内直连，不再有 HTTP 跳转。`/etc/init.d/mu300voice` 已 stop+disable，
`/root/rollback-to-dj4g.sh` 已同步更新为合并版。

## 集成版（DJ4G-Agent，单进程）

- 服务名 `DJ4G-Agent`，二进制 `/root/DJ4G-Agent`，开机 `S90DJ4G-Agent`
- 一个进程包含：agent(7577/8575)、网关(8580/8681/8682/8598)、TLS(9543/9544/9545)、
  兼容层(8581)、录音器(8582/8593)、云端命令/心跳(19446)、云端媒体桥、cloud-agent(8576)、
  语音路由守护（进程内）
- 旧服务 airsimd/airsimtls/api-shim/recorder/relay-shim/cloud-media/dj4g-agent(旧)/
  cloud-agent 均已 stop+disable，源码与 init 保留在磁盘可回退
- 推送链路自测点：短信入库 → POST /v1/events/sms；新来电 → POST /v2/events/call
- 已禁用 cloud-agent 自带的 cloudCommandLoop（与 relay-shim 命令队列竞争）
- 守护与 cron 看门狗共用 /var/run/airsim-ensure-voice-route.lock

## 更换 relay 上游（自建服务器准备，2026-11-29）

relay 上游地址已可配置，默认仍是 `https://118.178.109.247`：

1. 环境变量：`AIRSIM_RELAY_UPSTREAM=https://your.relay`（procd env）
2. 或配置文件：`/opt/airsim/data/relay-upstream`（一行地址，支持 # 注释）

改完重启 `DJ4G-Agent` 生效。切换范围：命令 WS/轮询、call-state、云端媒体桥、shim 代理。
App 侧无需改动（App 始终连 `airsim.example.com:19446` 的 shim）。

注意：APNs 推送仍由 relay 持有 App 签名团队的 Apple 推送密钥发出；
自建 relay 若没有该 bundle 的 APNs 密钥，只能支持控制/媒体，锁屏推送需要原维护者 relay。

## 跟随 App 的 Relay 设置（2026-11-29 修复）

原版 agent 的设计：App 在「设置 → 云端 Relay」保存地址后会重新注册，
设备端跟随该地址。集成版曾因转发层需要强制把 relay_url 改写为
`https://airsim.example.com:19446`，导致 App 的改动无法生效。

现在的规则：

- App 仍用默认 `118.178.109.247` → 改写为我们的转发层（信号/电量/SIM 注入与命令处理依赖它）
- App 在设置里换成自定义 relay → **尊重 App 的选择**，push.json 保持该地址
- 设备端 `deviceRelayBaseURL()`：push.json 里的地址不是转发层时直接跟随它
  （命令 WS/轮询、call-state、云端媒体桥、短信/来电推送全部生效）
- `/opt/airsim/data/relay-upstream` 与 `AIRSIM_RELAY_UPSTREAM` 仅作为默认回退

因此：**只改 App 的 Relay 地址即可整体切换**；路由器配置不是必需步骤。
APNs 推送仍需 relay 持有该 App 签名团队的推送密钥。

## AirSIM ⇄ 随行号 一键切换（2026-11-29）

模块原本跑的是「随行号 + hideck」方案，两者不能同时运行（争用模块串口/ADB/USB 音频）。

| 脚本 | 作用 |
| --- | --- |
| `/root/switch-to-suixinghao.sh` | 停 AirSIM（含看门狗暂停）→ 构建镜像（缺失时）→ 启动 hideck + 随行号容器 |
| `/root/switch-to-airsim.sh` | 停随行号容器 + hideck → 恢复 AirSIM 看门狗 → 启动 DJ4G-Agent |

- 看门狗通过 `/run/suixinghao-mode` 标志暂停，切回时自动清除
- 随行号镜像：`suixinghao:0.1.14-1c59328-qwrt`（由 /root/suixinghao/Dockerfile 本地构建，135MB，已缓存）
- 随行号 web：127.0.0.1:7581；hideck web：7575
- 已实测往返切换：随行号容器 healthy、切回后蜂窝 registered、云端在线

## 运营商提示音（早媒体）修复过程与结论（2026-11-29）

**最终可用方案**（对齐随行号/hideck 的实测做法）：

1. **拨号走 QMI VoLTE**（`VOICEDial`，quectel-qmi-go / MIT），电路域 ATD 没有接通前媒体
2. **拨号前**建立模块语音路由（mavo-pcm-bridge + f_audio）并预热采集
3. **早媒体复用预热管道**：不能杀掉预热重开采集——新采集拿到的是未初始化音源（高频杂音）。
   日志 `[early] reuse prewarmed capture`
4. ALSA 参数与随行号 voice-web `media.go` 完全一致：
   采集 `--period-time=20000 --buffer-time=500000`；播放 `--period-time=20000 --buffer-time=80000 --start-delay=40000`
5. 录音代理下行**透明透传**（原 ticker 队列空时重复上一帧、满时丢帧，必然杂音）
6. 守护路由重建**冷却 5 秒** + 会话期间禁止重建（否则打断正在播放的提示音）

**验证**：空号 `12345678` 的早媒体下发帧主频 269Hz（人声基频）、连续 7.14 秒，App 听到清晰提示音。

**遗留说明**：拨打本机号码在 VoLTE 下会接通自身形成回环啸叫（网络行为，随行号因路由不同未复现）。
