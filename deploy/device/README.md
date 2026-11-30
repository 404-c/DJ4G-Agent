# 参考设备的部署脚本（device glue）

这些脚本是参考部署（**Xiaomi BE10000 / iStoreOS-QWRT / ipq95xx**）上实际在用的运维脚本，
不是 ipk 的一部分，也不是通用安装步骤。它们说明了真实设备上是怎样把这些服务拼起来的，
供移植到同类设备时参考；里面的路径/接口/IP 都按参考设备写死，用之前改成你自己的。

> 已做脱敏：个人域名替换为 `airsim.example.com`；不含令牌、号码、密码。

| 文件 | 作用 | 依赖（不在本仓库） |
| --- | --- | --- |
| `airsim-ensure-voice-route.sh` | cron 每 2 分钟确保模组语音路由存在；adb 离线（路由占用中）直接退出，绝不打断通话 | `/root/suixinghao/native/adb-wrapper.sh`（已在 `third_party/qdc507-tools/` 提供） |
| `airsim-watchdog.sh` | cron 每 2 分钟健康检查：`/api/status` 失败重启服务；连续 3 次未注册重启模组 | `/root/modem-restart.sh`（平台脚本） |
| `airsim-uac` | 开机加载 `snd-usb-audio` 等内核模块（设备固件未内置时用） | `/root/uac-modules/*.ko`（对应内核构建产物） |
| `airsim-tls-extra` | 额外的 TLS 入口 9446 → 局域网 8580，给需要独立端口的场景 | `/root/tlsproxy`（由 `components/airsimtls` 构建） |
| `airsimwan` | WAN 辅助进程 | `/opt/airsimwan/bin/airsimwan`（设备本地构建产物，源码未收录） |
| `switch-to-airsim.sh` | 从随行号/hideck 模式切回 DJ4G-Agent | 随行号 docker 部署 |
| `rollback-to-dj4g.sh` | 重启 DJ4G-Agent 并列出关键端口 | — |
| `pcm-gain.conf` | 通话音量（下行/上行 dB），被 init 读取 | — |

## 参考设备的 crontab（节选）

```cron
*/2 * * * * /root/airsim-ensure-voice-route.sh
*/2 * * * * /root/airsim-watchdog.sh
```

## 说明

- 这些脚本只服务于“同一台设备上还装着随行号/hideck”的双模式场景；纯净部署（只装 ipk）不需要它们；
- `airsim-uac`、`airsim-tls-extra`、`airsimwan` 依赖的 `.ko`/二进制是设备本机构建产物，仓库未收录，
  换设备请按自己内核/需求重新构建或去掉。
