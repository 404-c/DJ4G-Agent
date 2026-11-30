# HANDOFF · 早期媒体 / 通话音频（2026-11-30）

本文件用于交接当前设备的早媒体与通话音频修复状态，可直接粘贴到新会话作为开场上下文。

## 环境与部署

- 仓库：`/Users/xocen/airsim-mu300-fork`（Go，AirSIM/DJ4G 设备端 Agent）
- 路由器：`192.168.31.1`，`root` / `REDACTED`（SSH 常限速，失败等 5~10 秒重试）
- 编译：`GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=vendor -trimpath -ldflags "-s -w" -o /tmp/agent ./cmd/airsim-integrated`
- 部署：`scp` 到 `/tmp/agent` → `cp /tmp/agent /root/DJ4G-Agent && chmod 755` → `/etc/init.d/DJ4G-Agent restart`（约 12 秒）
- 当前运行二进制 md5：`5af74196fafb69f7bd644897a19441fa`（提交 `269286b`）
- 服务：`/etc/init.d/DJ4G-Agent`；状态 `curl http://127.0.0.1:7581/status`；通话 `curl http://127.0.0.1:8575/api/calls/status`
- 调试旁路（默认关闭，需要时用 init 脚本 env 打开）：`AIRSIM_EARLY_DUMP=/tmp/early.raw`（每路早媒体实际转发帧，文件名带时间戳）、`AIRSIM_PREWARM_TAP=/tmp/prewarm.raw`（预热采集原始帧）

## 已修复（按提交）

1. `7b0b0c1` 早媒体修复：预热排空旧帧、下行 -12dB、只转发运营商接通前语音
   - 预热期间持续排空采集管道，接管时停读并清 deadline：不再把 arecord 打开瞬间的旧帧/满幅 burst 转发给 App
   - 早媒体下行固定 -12 dB（`AIRSIM_DOWNLINK_ATTEN_DB`，-40..0），App 峰值 30070 → 8231
   - 去掉早媒体开头本地回铃音叠加：只转发运营商真实接通前语音（本地音会在播报提前开始时被截断）
   - 本地回铃音兜底保留（450Hz、1 秒响/4 秒静），仅预热实在不可用时使用
   - 恢复非 QDC507 硬件的既有早媒体采集路径 + 回铃音节拍单测
2. `b4dad5c` 通话质量与长通话稳定性
   - **看门狗误杀长通话**：`lastUplinkAt` 从未在上行循环刷新，任何通话 ~45–50 秒被当作卡死强制回收；新增 `lastAudioAt`（上行/下行每帧刷新），看门狗据此判断。实测 112 秒通话不再断
   - 双向通话下行同样 -12 dB 衰减：App 峰值 30070 → 8231，设备端 `downlink_limited_samples` 26688 → 0
   - 早媒体打开时最多等 1.5 秒预热再兜底
3. `82705a7` 早媒体等待预热延长到 2.5 秒，覆盖守护"路由重建+预热完成"约 2 秒的边界
4. `269286b` 拨号并发与假 call id 修复
   - `handleDial` 增加 `dialMu` 串行化，避免快速重拨/双通道拨号互相挂断
   - 拨号前用实时 `AT+CLCC` 确认旧 slot 清空（最多 2 秒）
   - 只按完整号码从通话簿取 call id；网络立即拒绝（无效短号）时返回拨号失败，不再返回 `mu300-at1` 之类假 id
   - 同一 operation_id 重试幂等

## 关键行为与证据

- 早媒体音频源：QDC507 模块 UAC 采集。预热在守护检测到通话后启动；媒体通路由 `module-route.sh`/mavopcm 维持。
- 模组 UAC 语音电平偏高（活动段 RMS ≈ -9 dBFS、约 7–12% 样本超过 -2.5 dBFS），早媒体和双向通话下行都做固定 -12 dB 再软限幅。
- 运营商播报通常在早媒体建立后 0.5–1.4 秒开始；之前是数字静音。
- `AIRSIM_EARLY_GAIN_DB` 已由 `AIRSIM_DOWNLINK_ATTEN_DB` 取代（共用）。
- 最近实测：App verbose 日志中早媒体/通话 `downlink_peak` 应为 8231（无 30070/32768）；设备端 `downlink_limited_samples` 应接近 0；长通话不应出现 `[pcm] watchdog: releasing stuck audio endpoint`。
- 已知限制：若守护路由重建/预热特别慢（>2.5 秒），早媒体仍会兜底本地回铃音；正常 11 位号码拨号不受无效短号问题影响。

## 待办 / 验收

- [ ] 10 通空号 + 10 通无人接听：全部有运营商提示音、无杂音、无本地"嘟嘟"（除兜底情况）
- [ ] 正常接听 ≥90 秒：双向声音清晰、接通速度不变、不断线
- [ ] 云端 / 自动 / VoWLAN 三种模式的通话链路复查（进行中，见下次提交/文档）
- [ ] 无效短号（如 123456）拨号：App 应显示拨号失败，不再出现 `dial 123456 -> mu300-at1` / 假 call id

## 工作方式约定

- 一次只改一处，部署前 `go build` 通过、必要时 `node --check`；每步用 App 拨号实测并导出 verbose 日志。
- 不改 WAN 暴露面；成功路径能不出声时不要动。

## 2026-11-30 全量模式审查（云端 / 自动 / VoWLAN）

用两个只读子代理分别审查云端与 VoWLAN/自动模式，以下为要点（完整清单见会话记录）：

### 云端（cloud/relay）
- P0-1 relay 重投递的旧 `call_control` 命令无 expires_at 校验、本地 ATA/ATH 不校验 call_id → 旧命令可接起/挂断当前无关通话。本轮已加命令过期拒绝；call_id 归属校验待做。
- P0-2 云端媒体桥按"当前唯一 active 通话"猜映射，连续通话/快速重拨可能桥错 PCM（串音）。未修，需按方向+StartedAt+uuid 严格绑定。
- P1 来电阶段不读媒体 WS（媒体通道 answer/end 丢失）、一次瞬态错误即 ended 无重连、HTTP 200+error 被当成功、媒体 WS 无心跳、PCM 归属只在会话开始判一次等。
- P1 已修：`runCloudMedia` 主循环无 sleep 导致 100% 占一个核（实测路由器负载升高）。

### VoWLAN / 自动模式
- P0-1 AT+CLCC 查询失败被当成"通话消失"，连续两轮（约 1 秒）即写假 ended，App 拆链路。本轮已改为：查询失败不更新通话簿；缺失确认窗口按状态 10 秒/4 秒。
- P0-2 挂断/拒接不校验目标 call_id，迟到/跨通道旧命令会挂断当前新通话。未修，需按新鲜 CLCC + 本地映射校验。
- P1 answer 双写只在同 call_id 内幂等、CLCC 槽位复用合并新通话、号码格式变化导致拨号匹配失败、operation_id 不持久、自动模式双通道拨号互相 CHUP、云端媒体归属默认 cloud 抢 PCM 等。
- 已修：拨号回执与网关签名兼容（失败/幂等回执带 identity 字段）、号码归一化匹配 + 新呼出记录认领、云端命令 expires_at 校验、CLCC 失败不判结束、缺失窗口按状态放宽。

### 未修待排期（建议顺序）
1. P0：hangup/answer/relay 命令的 call_id/归属校验（需本地 App call_id ↔ 本地 call id 映射，跨 relay/VoWLAN 两条通道）。
2. P0：云端媒体桥身份绑定（禁止"当前唯一 active"猜测）。
3. P1：自动模式双通道拨号去重（同方向+同号码窗口内返回同一 call_id，不再 CHUP 重拨）。
4. P1：媒体 WS 心跳/重连/来电阶段读控制、云端媒体单会话重试。
5. P2：watch direct v2 健康宣告与后端缺失、空号码来电推送、/api/events 300ms 短信查询等。

## 2026-11-30 11:56 第二批修复（未逐项实机验收）
- 拨号回执：失败返回 `operation_id`，网关对 error 回执原样透传（不再 502）；幂等重试补 android_id/backend_id。
- 拨号匹配：`sameDialedNumber` 归一化号码 + 本次拨号后新呼出记录认领；失败前清掉基带残留呼出。
- CLCC 查询失败不再当作通话消失；缺失窗口 dialing/ringing 10 秒、active 4 秒。
- relay 命令 `expires_at` 过期拒绝执行。
- `runCloudMedia` 空转循环补 100ms sleep。

## 2026-11-30 12:07 云端模式专项修复

注：同一仓库另有一条会话在提交「Verbose 调试日志」相关提交（42c2d67/b9c7c04/d79263f），
本次改动基于其最新提交之上，未覆盖其文件。

- relay 命令：用 /run/airsim-cloud-media.json 把 relay 的 call_uuid 解析成本地 call id；
  WS 与 legacy pull 两条路径都校验 expires_at；本地 API 的 HTTP 200+{"error"} 现在
  转为命令失败，不再假发 active/ended；answer 必须 answered/already_active，挂断类
  必须 hung_up/rejected/already_ended。
- 本地控制（answer/hangup/reject）：先取实时 AT+CLCC；无在途通话时挂断/拒接幂等
  返回"已结束"、绝不发 ATH；目标不在通话簿且不是唯一有效通话时拒绝；接听要求确实
  存在响铃中的来电，防止迟到命令接起下一通电话。
- 云端媒体：creds 增加 direction，映射本地 active 通话时方向不一致就放弃（降低串音）；
  媒体控制文本状态 reject→rejected、end/hangup→ended，失败回 action_error；
  补 X-AirSIM-Command-Source: cloud。
- 媒体 WS：20 秒 ping + 60 秒读超时 + 5 秒写超时，半开连接不再静默"仍在通话"。
- 来电推送：只有 relay 2xx 才记为已推送，失败允许后续状态刷新重试（原来一次失败
  就永久不推，锁屏收不到 CallKit）。

未修（建议下一步）：
1. 云端媒体桥仍保留"当前唯一 active 通话"兜底映射（快速连续通话可能桥错 PCM）。
2. 来电阶段不读媒体 WS（媒体通道的 answer/reject/end 与远端挂断事件会丢失）。
3. 云端媒体一次瞬态错误即 ended、无重连；媒体归属只在会话开始判定。
4. cloud early media v1（early_media_ready_v1）在集成版未实现/不可达。
5. relay 命令的 generation/tuple 严格匹配、operation 持久化等。

## 2026-11-30 12:14 云端模式收尾（本轮完成）

- 媒体 WS：连上即开始读（振铃阶段的 answer/reject/end、remote_ended 不再丢）；
  未接通时二进制上行帧丢弃；PCM 握手后才发 pcm_ready 并开放上行。
- 严格身份绑定：云端会话只桥接凭据里那条本地通话（方向+本地 id），移除
  "当前唯一 active 通话"猜测映射；连 PCM 前再核对一次身份。
- 瞬时错误重连：通话仍在且凭据未变时 500ms/1s/2s 重建会话（最多 3 次），
  终态错误才结束；通话结束主动发 remote_ended。
- 媒体归属每 5 秒复查，App 切 VoWLAN 接管时让出唯一 PCM 端点。
- 会话结束清理自己的 creds 文件；来电推送自己写 media creds（不依赖 relay-shim
  代理），推送只有 2xx 才记成功。
- 命令通道：显式 cloud_enabled=false 时停止拉 relay 命令；end 确认 CLCC 加超时，
  没有明确 OK 不谎报 modem_confirmed。
- downlinkStarted 每会话复位，pcm_first_frame 每通都会发。

明确不做/不适用：
- cloud early media v1（early_media_ready_v1）：当前客户端/集成走 legacy_pcm，
  未实现该协议；如后续 App 启用 v1 再补。
- relay generation/tuple 严格校验、commandSeen in-flight 顺序优化、
  watch direct v2 后端：已记录，风险低或不属于云端通话主链路。
