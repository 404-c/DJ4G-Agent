# DJ-4G Agent 容器镜像（运行时）
#
# 先在仓库根目录交叉编译二进制（CGO_ENABLED=0，无需在镜像里装 Go），
# 再从仓库根目录构建（build context = 仓库根，镜像只拷需要的文件）：
#   GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=vendor -trimpath \
#     -ldflags "-s -w" -o deploy/docker/DJ4G-Agent ./cmd/airsim-integrated
#   docker build -f deploy/docker/Dockerfile -t dj4g-agent:local .
#
# 注意：QDC507 助手（qdc507pcm / usb-audio / 模组 assets）只有 arm64/armv7 版本，
# 镜像请在 arm64 主机上运行；x86 需要先重新编译这些助手。
FROM debian:bookworm-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates alsa-utils adb bash iproute2 procps tzdata usbutils \
 && rm -rf /var/lib/apt/lists/*

COPY deploy/docker/DJ4G-Agent /usr/local/bin/DJ4G-Agent
COPY deploy/docker/entrypoint.sh /entrypoint.sh
COPY third_party/qdc507-tools /opt/qdc507-tools

RUN chmod +x /usr/local/bin/DJ4G-Agent /entrypoint.sh \
 && mkdir -p /opt/airsim/data /opt/airsim/recordings /root/dj4g

ENV AIRSIM_PROFILE=qdc507 \
    AIRSIM_QDC507_UAC=1 \
    AIRSIM_BIND_PORTS=8580,8681,8682 \
    AIRSIM_DATA_DIR=/opt/airsim/data

ENTRYPOINT ["/entrypoint.sh"]
