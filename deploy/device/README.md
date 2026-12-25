# 参考设备的部署脚本（device glue）

这些脚本是参考部署（**Xiaomi BE10000 / iStoreOS-QWRT / ipq95xx**）上实际在用的运维脚本，
不是 ipk 的一部分，也不是通用安装步骤。它们说明了真实设备上是怎样把这些服务拼起来的，
供移植到同类设备时参考；里面的路径/接口/IP 都按参考设备写死，用之前改成你自己的。

> 已做脱敏：个人域名替换为 `airsim.example.com`；不含令牌、号码、密码。

| 文件 | 作用 | 依赖（不在本仓库） |
| --- | --- | --- |
| `airsim-ensure-voice-route.sh` | cron 每 2 分钟确保模组语音路由存在；确认空闲后才尝试维护，状态未知则跳过 | `/root/suixinghao/native/adb-wrapper.sh`（已在 `third_party/qdc507-tools/` 提供） |
| `airsim-watchdog.sh` | 每两分钟核对注册状态，连续三次确认 SIM 就绪、未注册且空闲后才尝试恢复模组。使用本机空闲接口、jq 和 flock | `/root/modem-restart.sh`（平台脚本） |
| `airsim-uac` | 开机加载 `snd-usb-audio` 等内核模块（设备固件未内置时用） | `/root/uac-modules/*.ko`（对应内核构建产物） |
| `airsim-tls-extra` | 额外的 TLS 入口 9446 → 局域网 8580，给需要独立端口的场景 | `/root/tlsproxy`（由 `components/airsimtls` 构建） |
| `airsimwan` | WAN 辅助进程 | `/opt/airsimwan/bin/airsimwan`（设备本地构建产物，源码未收录） |
| `switch-to-airsim.sh` | 从随行号/hideck 模式切回 DJ4G-Agent | 随行号 docker 部署 |
| `rollback-to-dj4g.sh` | 重启 DJ4G-Agent 并列出关键端口 | — |
| `pcm-gain.conf` | 旧版下行和上行增益。r52 在[概览保存音量](../../docs/dj4g-agent/R52.md)后优先使用 `/etc/airsim/call-volume.json` | — |

## 部署前检查

r50 的两个巡检脚本共用服务锁。同一时刻启动时短暂排队，实际维护前再次核对占用。服务恢复和模组恢复合计最多尝试三次，前两次失败后分别至少等待 10 和 30 分钟，连续三次健康才清零。锁卡、搜网、无卡及注册被拒时不重置模组。

这两个 cron 示例依赖自 r49 提供的 `GET http://127.0.0.1:8575/maintenance/idle`，还需要核对 `jq`、`flock`、`curl`、`timeout` 和本机脚本路径。仅 HTTP 204 代表当次检查空闲。状态不明、随行号模式或存在维护暂停标记时，脚本会推迟相应维护。IPK 自带的完整性守护独立运行，安装 IPK 不会更新以下任务。

## 参考设备的 crontab（节选）

```cron
*/2 * * * * /root/airsim-ensure-voice-route.sh
*/2 * * * * /root/airsim-watchdog.sh
```

## 说明

- 这些脚本只服务于“同一台设备上还装着随行号/hideck”的双模式场景；纯净部署（只装 ipk）不需要它们；
- `airsim-uac`、`airsim-tls-extra`、`airsimwan` 依赖的 `.ko`/二进制是设备本机构建产物，仓库未收录，
  换设备请按自己内核/需求重新构建或去掉。
