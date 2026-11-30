# Verbose 调试接口（/api/debug）

App 的「设置 → 日志 → Verbose 日志调试 → 手动读取安卓日志」并不读取 logcat，
而是请求：

```text
GET /api/debug?after=<sequence>&limit=<n>
```

只有 **已验证的 VoWLAN 直连** 才可用（App 侧 `verboseDiagnosticsAPI`），
不经过 Relay，也不会自动轮询。请求链路：

```text
App → 192.168.31.1:8581（兼容层 shim，记录 HTTP 事件）
    → 192.168.31.1:8681（gateway，HMAC 鉴权）
    → 127.0.0.1:8575（voice server，/api/debug handler）
    → 进程内环形缓冲 agentDebug
```

## 响应

字段与 `internal/cloudagent` 的 debugStatus 一致，App 用
`ModuleDebugSnapshot` 一步解码，缺少任一字段或 `events` 为 `null` 都会失败：

| 字段 | 内容 |
| --- | --- |
| `debug` | `latest_sequence` / `returned_events` / `stored_bytes` / `max_events` / `max_stored_bytes` |
| `agent` | `version`（`0.1.0-r28-qdc507+integrated`）、uptime、goroutine、堆 |
| `at` | 当前串口设备、最近一次成功时间、连续传输层失败、reopen 次数 |
| `traffic` | 暂无独立计数接口，保持 `null` |
| `modem` | 已缓存的 IMEI/ICCID/IMSI/固件/制式/频段/运营商/SIM 状态 |
| `calls` | 当前 active 通话（与 `/api/calls/status` 同形）、历史条数 |
| `sms` | 本地入库条数、最近一次短信轮询错误 |
| `voice` | 语音运行时状态 |
| `events` | 调试事件数组（见下） |

事件结构：

```json
{"sequence":12,"timestamp":"2026-11-30T04:02:35.152Z","category":"at",
 "direction":"response","summary":"AT+CMGF=0","payload":"OK","fields":{"cmd":"AT+CMGF=0"}}
```

App 把 `direction=error` 或 `fields.status >= 400` 显示为红色；`fields.trace_id`
会显示成 `#trace`，可与 App 本机链路对上。

## 记录范围

- **AT**：成功只记录非轮询命令（拨号/短信/CPIN/网络设置等），CLCC/CSQ/CMGL
  等轮询成功不记录；所有写入失败、超时、模组 ERROR 都记录（同类 10 秒节流）。
- **通话**：新通话、状态/号码变化、结束（含 missed）、拨号/接听/挂断/拒接结果。
- **短信**：收到、发送成功/失败；号码脱敏（`+86****5678`），不记录正文。
- **云端**：Relay 命令的到达与结果（`cloud-command`），cloudagent 的
  推送/云端通话/蜂窝恢复事件经 `SetDebugSink` 并入（成功且快速的 8576
  HTTP 轮询被过滤）。
- **VoWLAN**：非 GET 或 4xx/5xx 的控制请求（`category=vowlan`，含状态、耗时、
  `trace_id`）；成功的 GET 轮询由 App 本机链路记录，服务端不重复灌入。
- **语音路由**：`/api/debug/end` 之外的语音路由重建成功/失败。

上限：2000 条 / 2 MiB / 单条 payload 32 KiB；超出从最旧淘汰。`sequence`
在清空后仍单调递增，避免 App 的 `after` 游标把新事件过滤掉。

## 验证

设备本机：

```sh
curl -s "http://127.0.0.1:8575/api/debug?after=0&limit=5"     # 真实快照
curl -s -o /dev/null -w '%{http_code}\n' \
  "http://127.0.0.1:8581/api/debug?after=0&limit=5"           # 401 = 鉴权链路正常
```

App：打开 Verbose → 手动读取安卓日志，`Agent 通道` 应显示
`0.1.0-r28-qdc507+integrated · seq N`，`Agent 事件` 出现 AT/通话/短信/云端事件。

## 限制

- 不是系统 logcat；AT/通话/短信/Ota 事件来自本进程和 cloudagent。
- `traffic` 恒为 null；`reopen_count` 为 0（当前实现不重开 AT 端口）。
- 号码虽脱敏，AT 响应/PDU 仍可能包含号码或短信内容，分享前按 App 提示检查。
