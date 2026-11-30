# QDC507 语音路由助手（随行号 / Suixinghao）

Agent 在 QDC507（大疆 4G 模块，Android 侧内核 3.18.44，USB product 为 `Baiwang`）上做通话音频时依赖的助手工具集合。
这些文件原先散落在设备上的 `/opt/qdc507pcm` 与 `/root/suixinghao/native`，这里打包成一份，便于新设备/容器一次性部署。

## 文件

| 路径 | 架构 | 作用 |
| --- | --- | --- |
| `bin/qdc507pcm` | linux/arm64 | PCM 双工/拆分助手（host 侧） |
| `bin/route.sh` | shell | 不依赖 adb serial 的语音路由启停包装（按 USB 产品名校验） |
| `usb-audio/pcm` | linux/arm64 | USB PCM 拆分助手（host 侧） |
| `usb-audio/arecord` | shell | `arecord`/`aplay` 的 `-D sxh-usb` 包装 |
| `scripts/module-route.sh` | bash | **host 侧**：校验模组内核/身份后，把 assets 推到模组并启停路由 |
| `scripts/start-voice-route.sh` | sh | **模组内**执行：装载 `qdc507_aprv3.ko`、`qdc507_voice.ko`、启动 `mavo-pcm-bridge` |
| `scripts/stop-voice-route.sh` | sh | 模组内停止路由 |
| `scripts/module-voice.SHA256SUMS` | - | 模组侧 assets 的哈希清单（`module-route.sh` 推送前校验） |
| `assets/qdc507_aprv3.ko` | armv7 | 模组内核 3.18.44 的音频路由模块 |
| `assets/qdc507_voice.ko` | armv7 | 模组内核 3.18.44 的语音模块 |
| `assets/mavo-pcm-bridge.armv7` | armv7 | 模组内 PCM 桥 |
| `adb-wrapper.sh` | shell | 默认转发到 `/usr/libexec/hideck/adb`，可用 `AIRSIM_ADB` 覆盖 |

## 来源与许可

- 脚本与部署方式来自 **随行号（Suixinghao）项目**（MIT License，Copyright 2026 Suixinghao contributors）的
  `deploy/unraid/`，本目录保留其原始内容与哈希。
- `qdc507_aprv3.ko`、`qdc507_voice.ko`、`mavo-pcm-bridge.armv7` 是模块侧（Android 3.18.44）的厂商二进制，
  随行号项目只以哈希清单引用，**本仓库没有它们的源代码**；它们不在本项目的 PolyForm/MIT 授权范围内，
  请自行确认模块厂商的许可。与仓库里的 DSP 固件处理方式一致：固定哈希、按需使用。
- 所有文件可执行位与哈希见 `SHA256SUMS`，安装前可 `shasum -a 256 -c SHA256SUMS`。

## 安装

默认路径（与 Agent 的默认值一致）：

```sh
# host 侧
/opt/qdc507pcm/bin/{qdc507pcm,route.sh}
/root/suixinghao/native/{usb-audio/pcm,usb-audio/arecord,scripts/*.sh,assets/*}
/root/suixinghao/native/adb-wrapper.sh
```

用仓库脚本一键安装：

```sh
sudo scripts/install-qdc507-tools.sh            # 默认装到上面两个路径
sudo scripts/install-qdc507-tools.sh /custom/root   # 装到 /custom/root 下（配合环境变量）
```

## 环境变量覆盖（Agent 侧）

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `AIRSIM_QDC507_PCM` | `/opt/qdc507pcm/bin/qdc507pcm` | 双工助手路径 |
| `AIRSIM_USB_PCM` | `/root/suixinghao/native/usb-audio/pcm` | 拆分助手路径 |
| `AIRSIM_MODULE_ROUTE` | `/root/suixinghao/native/scripts/module-route.sh` | host 侧路由脚本 |
| `AIRSIM_MODULE_USB` | `/sys/bus/usb/devices/1-1.2` | 模组 USB sysfs 路径（按实际枚举改） |
| `AIRSIM_ADB` | `/usr/libexec/hideck/adb` 或 `/usr/bin/adb` | adb 可执行文件 |
| `AIRSIM_ADB_WRAPPER` | `/root/suixinghao/native/adb-wrapper.sh` | 守护脚本使用的 adb 包装 |
| `AIRSIM_ADB_SOCKET` | `localfilesystem:/root/hideck/.../adb.sock` | adb server socket |
| `AIRSIM_ADB_SERIAL` | `usb:1-1.2` | adb 目标 serial |
| `AIRSIM_NATIVE_DIR` | `/root/suixinghao/native` | 助手根目录（`module-route.sh` 的 cwd） |
| `AIRSIM_NATIVE_DATA` | `/root/suixinghao/data` | 随行号数据目录 |
| `AIRSIM_MODULE_ASSETS` | `/root/suixinghao/native/assets` | 模组侧 assets 目录 |

## 架构限制

- host 侧助手只有 **arm64** 版本；在 x86 NAS/软路由上需要重新编译（源码在随行号项目，module 侧 assets 是 armv7）。
- 模组侧要求：内核 `3.18.44`、USB product `Baiwang`、root shell；不满足时 `module-route.sh` 会直接拒绝，不会盲改设备。
