# alsa-utils (arecord / aplay)

- Version: 1.2.11-r1 (aarch64_cortex-a53, musl)
- Source: ImmortalWrt 24.10.5 packages feed,
  `http://mirrors.pku.edu.cn/immortalwrt/releases/24.10.5/packages/aarch64_cortex-a53/packages/alsa-utils_1.2.11-r1_aarch64_cortex-a53.ipk`
- License: GPL-2.0-or-later (alsa-utils); dynamically linked against alsa-lib (installed separately).
- 保留原因：固件升级后 `alsa-utils` 包可能丢失，UAC 音频路径的 arecord/aplay
  缺失会导致通话接通后读取不到模组下行（对方无声）。随 ipk 一起安装保证可用。
