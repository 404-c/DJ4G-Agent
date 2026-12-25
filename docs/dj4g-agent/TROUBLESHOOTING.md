# 排障与已知边界

现场先分清四层：**模块（AT/QMI）→ 音频（UAC）→ Agent（控制面）→ App（CallKit）**。
不要用“能上网”或“AirSIM 显示在线”替代任何一层。

## 0. 三条命令先看全局

```sh
# 1) Agent 状态（模块、信号、通话、音频）
curl -s http://127.0.0.1:7581/status

# 2) 服务是否都起来
logread | grep -E "voice server|airsim-tls|DJ4G|airsim-agent" | tail -30

# 3) 端口
netstat -tlnp | grep -E "8581|8582|9544|19446|8575"
```

App 的「Verbose 调试 → 手动读取安卓日志」读的就是 `/api/debug`，能拿到设备侧事件（`agent_events`）。

## 0.5 自动探测失败怎么查

```sh
logread | grep -E "lan-ip:|tls: using|tls: no certificate|relay disabled|relay-shim listening"
```

- `lan-ip` 不对：加 `AIRSIM_LAN_IP=<正确IPv4>`，或把 init 里的 `--interface` 改成正确接口；
- `tls: no certificate`：把证书放到 `/etc/ssl/acme/*.fullchain.crt`（私钥同名 `.key`），
  或显式设 `AIRSIM_TLS_CERT/AIRSIM_TLS_KEY`；只跑局域网可忽略；
- `relay disabled`：确认 `/opt/airsim/data/push.json` 存在（或设 `AIRSIM_RELAY_UPSTREAM`）且证书可用；
  `AIRSIM_RELAY_DISABLE=1` 会强制关闭。

## 0.6 推送报 `airsim.example.com` 失败

日志：

```
call push attempt 3 failed: Post "https://airsim.example.com:19446/v2/events/call": EOF
```

含义：设备把推送发到了**示例域名**（没有配置真实 relay），所以来电/短信推送全失败。
原因通常是 `push.json` 里的 `relay_url` 还是默认值（例如在没设 `AIRSIM_RELAY_PUBLIC_URL` 时注册过），
或 `AIRSIM_RELAY_PUBLIC_URL` 没配。

修复：

```sh
# 设备上，把示例域名换成你的公网 relay
sed -i 's#https://airsim.example.com:19446#https://<你的域名>:19446#g' /opt/airsim/data/push.json
/etc/init.d/DJ4G-Agent restart
```

并确认 init/agent.env 里有 `AIRSIM_RELAY_PUBLIC_URL=https://<你的域名>:19446`、`AIRSIM_RELAY_OUR_HOSTS=<你的域名>`。

## 0.7 SSH 报 `Connection reset` / `Permission denied`（高频连接限速）

设备 dropbear 对短时间大量新建 SSH 连接会短暂拒绝（约 1 分钟后恢复），表现为
`Connection reset by ... port 22` 或 `Permission denied`。

- 用仓库脚本（`make push` / `scripts/deploy-dj4g.sh` / `scripts/audio-quality.sh` / `scripts/push-binary.sh`）：
  它们通过 `scripts/ssh-lib.sh` 复用**一条** SSH 连接（ControlMaster + ControlPersist=180），不会触发；
- **手敲 ssh 一键复用**：`scripts/install-ssh-config.sh`（写入 `~/.ssh/config` 的 `Host dj4g/192.168.31.1` 块），
  之后直接 `ssh dj4g`；第一次输密码，180 秒内再次连接复用同一条 TCP，**和仓库脚本共用同一个 master**。
  交互登录也可用 `ROUTER=root@192.168.31.1 ROUTER_PASS='***' scripts/ssh-shell.sh`；
- 已经被限速：等 30~60 秒再试，脚本内部也会指数退避重试（`DJ4G_SSH_TRIES`/`DJ4G_SSH_DELAY` 可调）；
- 不要并行跑多个各自建连的 ssh/scp 脚本。

## 1. 来电不显示 / 推送不到

按顺序查：

1. 设备是否认为有新来电：`logread | grep 来电` 或 `/api/debug` 里 `voice/event 来电`；
2. 是否发出推送：`logread | grep "call push"`，失败会有 `call push attempt ... failed/rejected`；
3. 推送注册是否有效：`/api/push/status`，Relay 地址与 token 是否过期；
4. 手机侧是否收到 PushKit：App verbose 里 `收到 PushKit 来电` → `CallKit 系统来电上报成功`；
5. 如果前一通来电一直响着（没人接/拒接丢失），线路被占，后续来电可能不推送——这是已知边界，见第 4 节。

常见原因：Relay 地址填错、设备时间不对（推送过期）、上一通未结束、模块无 VoLTE。

## 2. 拒接/挂断没反应

看设备端有没有收到请求：

```sh
logread | grep "POST /api/calls/reject"
# 有 start 且 -> 200：请求到了并执行（可能带 client-gone）
# 完全没有：请求没到设备，看 App 侧
```

- 有 `start ... -> 200 (client-gone)`：App 在命令执行后断开了，但**命令已生效**；
- 缺少 `start` 时，检查客户端、所选连接链路和日志覆盖范围。锁屏后的后台执行限制见 [AirSIM #57](https://github.com/kai-wu-cortex/AirSIM/issues/57)。

## 3. CallKit 报错 2 / 4 / 5

| 错误 | 含义 | 处理 |
| --- | --- | --- |
| `incomingcall 2` | 同一 UUID 重复上报来电 | 检查是否两条来电推送（集成版已合并为一条）；App 侧也可能重复上报 |
| `requesttransaction 4` | 事务的 UUID 已不存在 | App 本地状态问题；拒接请求可能仍已发出 |
| `requesttransaction 5` | 用已存在的 UUID 发起通话 | 多出现在接听路径；设备端没有收到 answer 就说明是 App 本地失败 |

设备侧能做的：`/api/calls/resolve` 支持 `local:` 展示身份并返回 200，避免 App 因 409 二次上报；
日志里出现 `resolve ...: bound to active ringing incoming call` 表示绑定成功。

## 4. 来电一直响、线路被占

- 设备端不会自动挂断（按需求移除）；没人处理时呼叫方会一直听回铃，直到他自己挂断或运营商超时；
- 这期间线路被占，后续来电可能不显示/不推送；
- 处理：接到就接/拒；或重启服务释放（会结束当前通话，谨慎）。

## 5. 早期媒体：没声音 / 满幅噪声 / 提示音不对

- 确认预热是否发生：`logread | grep "\[early\]"`，正常应有 `grant issued` / `reuse prewarmed capture`；
- 满幅噪声：检查 `downlink_peak` 是否 32768；这类帧会被噪声门控替换为静音，若仍出现说明预热接管时序异常；
- 无声：检查 PCM 桥是否在跑（`[pcm] call active`）、UAC 设备名是否正确、浏览器是否允许使用麦克风。0 dB 表示原音量；
- 提示音只在接通前下行，接通后由通话音频接管；本地回铃音已移除。

## 6. 接通后没声音 / 只有一边有声

网页显示“通话请求格式无效”时，检查 LuCI、rpcd 脚本和主程序是否来自同一版本，刷新浏览器缓存。若只有网页无声，检查[来源、麦克风权限和私有套接字](R51.md#可选配置)。通话结果不明时先刷新状态，避免重复拨号。

音频断续时先确认哪一方听不清、发生在接通后多久。在下一通电话开始前，查看 LuCI 维护页的脱敏诊断。参数和本机查询命令见 [r50 语音说明](R50.md#声音断续和接通延迟)。

| 现象 | 先看哪些指标 |
| --- | --- |
| 对端听到断续 | `max_read_gap_ms`、`underflows` 和 `pipe_write_errors`。分别检查手机送帧、上行队列和模块播放写入 |
| 手机听到断续 | `max_capture_gap_ms`、`capture_gaps_80ms` 和 `downlink_pacer`。区分模块采集间隔与下行排队 |
| 接通开头缺音 | 核对 `prewarmed` 和 `events` 里的首次采集、首次上行时间。统计从媒体会话开始，不能当成拨号总耗时 |

若开启缓冲后明显变慢，恢复对应选项的原值，确认空闲后再重启电话服务。持续的 USB 或蜂窝断音需要另查设备和网络。

### 单向或完全无声

1. 看 `MEDIA_STATISTICS`：`downlink_bytes`/`uplink_bytes` 是否增长；
2. 检查音频路由（听筒/扬声器/蓝牙）与麦克风权限；
3. 在 **AirSIM → 设备概览 → 通话音量** 调整[对应方向](R52.md#调整音量)。只有网页声音大时，单独调低“网页上行”。看不到三条滑杆时，先强制刷新，再检查 LuCI、rpcd、网关是否同时升级。
4. 云端模式检查媒体 WS 是否连上、缓冲协商是否匹配；
5. App 侧音频引擎失败（日志 `START_ENGINE` 错误、`没有可用的麦克风输入设备`）属于客户端，重启 App 或切换扬声器重试。

## 7. 短信

- **长短信缺段**时先等分段收齐。若超过 10 分钟仍有缺失，检查 SIM 状态与存储空间。保留 `sms.json.pending`，勿把短信库上传至公开反馈区。
- **清空被取消**时刷新所有页面的条数。收到新短信、已有短信被删除或保存失败都会使确认失效。请先核对结果。
- **读取短信中心失败**时，r49 及后续版本会在提交前停止。先确认当前 SIM 注册状态和模组连接。请勿硬编码其他卡的短信中心。
- **发送结果未知或长短信只提交了一部分**时，先核对已提交段数和收件情况。重发整条可能导致对方重复收到已经提交的分段。
- **提示已提交但对方未收到**时，模组的 `+CMGS` 和 `OK` 仅确认提交。仍需核对目标号码、运营商限制和实际收件情况。
- **手机在输入阶段拒绝某个号码**时，先确认客户端是否已将请求发到网关。DJ4G-Agent 的更新无法改变独立客户端的号码输入规则。

## 8. 配对失败

- 端口：局域网 8581（配对 8580），公网 9543/9544；确认防火墙放行；
- 证书：公网直连必须证书有效（自签需在手机信任）；
- 时间：签名窗口 ±30s，设备与手机时间偏差大会 401；
- 配对码：一次性、有有效期，重新生成即可；
- 已配对设备可在 LuCI 查看指纹并移除。

## 9. 网络切换后控制超时

- 已在 TLS 前端禁用 HTTP/2、控制端口保持 keep-alive，并把控制 POST 与客户端连接解绑；
- 若仍超时，看设备端是否出现 `start`：没有就是请求没到（客户端网络栈），有就是设备/代理侧，继续看 `->` 耗时；
- 长轮询（`/api/calls/events`、`/api/events`）本身会占连接，属正常。

## 10. 升级、回退和维护

IPK 版本请用 `opkg status dj4g-agent` 核对，使用 `/usr/libexec/airsim-mode status` 查看模式。随行号模式下 DJ4G-Agent 停止、ALSA 看不到 `Baiwang` 可能是预期行为。请勿强行同时启动两个后端。

- LuCI 没有提示更新时，核对当前版本与[公开版本](https://github.com/404-c/DJ4G-Agent/releases)。相同版本的本地构建和签名发布包可能有不同摘要。
- r49 及后续版本的运行中维护检查未返回 HTTP 204 时，请等待通话、短信或音频任务结束，并检查模组状态。不要绕过空闲检查。
- 仅替换主程序后被恢复，通常是包内完整性守护检测到摘要变化。使用[包升级与回退流程](INSTALL.md)，同时备份配置和配对记录。
- 提示切换忙碌或状态未知时，先确认没有电话、短信任务或维护操作，再核对组件安装及本机检查工具。不要强行启动另一套服务。

## 11. 已知边界

- **音频**：本设备（Xiaomi BE10000）用 USB UAC + QDC507 助手，不使用 U30 Air 的专用音频扩展；换内核需重新验证 USB 声卡/串口与通话；
- **DSP 固件**：上游未声明许可，仓库只做固定哈希的离线回退，不主张授权；
- **锁屏拒接/接听**：受 iOS 挂起与 App CallKit 事务限制，设备端无法修复（issue #57）；
- **多运营商/多硬件**：仅参考平台完成过真机验证，其他组合需按 `HARDWARE_ADAPTATION.md` 重新验收；
- **隐私**：日志与发布物不得包含号码、短信正文、密钥；排障时注意脱敏。

## 11.5 切到纯 UAC 后整通没声音

**现象**：设了 `AIRSIM_AUDIO_BACKEND=uac` 后，App 打电话完全没声音（不只是提示音）。

**原因**：厂商语音路由（`f_audio`）还在占用模组 USB 音频时，切 UAC 后端会让通话音频两端都拿不到；
而且路由占用时 adb 被隐藏，cron 也重建不了它。

**处理**：删掉 `AIRSIM_AUDIO_BACKEND`（或设为空）→ `/etc/init.d/DJ4G-Agent restart`，回到默认厂商路由即可恢复。

## 11.6 用 testresponder 注入音频，对方听到杂音

现象：`cmd/testresponder` 注入的 WAV 在设备侧录音完全干净（与原始音频 rms/峰值一致，440Hz 音调过零频率准确），
但对方听到"吱吱响/像说话但有杂音"。**App 自己的通话是正常的**（对方能听清、10086 能识别）。

原因：真 App 会话会驱动模组侧 Android 语音运行时（`/api/calls/audio/host/register` 到 Android 代理）；
这台 OpenWrt 部署里该代理不跟踪通话（返回 409），所以"假会话"注入的音频在模组上行被处理坏。
结论：单机质量测试请用 App 自己打电话 + 网关三段录音，不要依赖假会话注入。

## 12. 纯 UAC 模式（实验）

**结论（2026-12-01 复测修正）**：纯 UAC 只有在厂商语音路由（`mavo-pcm-bridge` + `f_audio=1`）已经驻留时才有通话音频；如果按“释放厂商路由”的流程先停掉路由，再以 UAC 启动，App 端会全程听不到对端（`downlink_peak=0`，上行正常），录音只剩噪声底。原因不是早期媒体，也不是主机 ALSA：模组侧 VoLTE PCM 需要 mavo-pcm-bridge 打开 `hw:0,4` 并写入 USB UAC，主机 `hw:CARD=Baiwang` 才有声音（CellBridge 架构文档同结论）。
日常使用请保持默认厂商路由；**不要把纯 UAC 当作独立后端切换使用**。

`AIRSIM_AUDIO_BACKEND=uac` 的行为：

- 音频只走 `/dev/snd` 的标准 USB 音频（`hw:CARD=Baiwang`，宿主内核需 `snd-usb-audio`）；
- **不再** adb 进模组、不推 `qdc507_*.ko`/`mavo-pcm-bridge`、不跑 `module-route.sh`，也不检查 qdc507 助手；
- 默认**不开启**：只设 `AIRSIM_QDC507_UAC=1` 仍是原来的厂商路由路径（已验证）。

开启方式（设备上）：

```sh
# 编辑 /etc/init.d/DJ4G-Agent 的 procd_set_param env，追加一项：
#   AIRSIM_AUDIO_BACKEND=uac
/etc/init.d/DJ4G-Agent restart
logread | grep "audio backend=uac"
```

实测结果（2026-11-30）：

| 场景 | 结果 |
| --- | --- |
| 拨 10086，接通后 | ✅ 双向有声（对方能听到本机，本机也能听到对方） |
| 拨本机号码 / 空号 | ❌ 没有提示音 |
| 对方挂断 | ❌ 没有忙音/提示 |

设备日志显示早期媒体会话确实建立了（`[early] reuse prewarmed capture`），但 App 侧同一时间 `downlink_peak=0`——采到的是静音。

为什么不能靠 UAC 解决：模块 `f_audio` 打开后 adbd 会被隐藏，主机侧无法用 adb 把厂商路由停掉；设备上还有每 2 分钟一次的
`airsim-ensure-voice-route.sh` 会在 adb 可见时重建路由。也就是说这台设备上“纯 UAC”并不能真正脱离厂商路由，
测试时路由一直在，早期媒体仍然只走厂商路径。

如果你仍要验证自己的硬件：

1. 先确认 `arecord -D hw:CARD=Baiwang,DEV=0` 能录到声音；
2. 拨 10086 接听，确认双向有声、`MEDIA_STATISTICS` 的 `downlink_bytes`/`uplink_bytes` 都在增长；
3. 早期媒体在当前固件下**预期仍为空**；若你的固件能在 UAC 上承载接通前音频，这一项才算通过。

出现“有提示音、通话没声/单向”说明 UAC 节点只承载了早期媒体、没承载通话音频，同样属于固件边界，改回默认即可
（删掉 `AIRSIM_AUDIO_BACKEND`，不影响已验证路径）。
