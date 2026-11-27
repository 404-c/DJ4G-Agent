# 构建与部署（QDC507）

## 网关 airsimd

```sh
cd ~/airsim-mu300-fork
GOFLAGS=-mod=vendor GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -trimpath -ldflags "-s -w -X main.version=0.1.0-r29" -o airsimd ./cmd/airsim-mu300d
scp airsimd root@192.168.31.1:/tmp/airsimd-new
# 路由器上：备份 /opt/airsim/bin/airsimd 后替换并 /etc/init.d/airsimd restart
```

启动参数：`--interface br-lan --data /opt/airsim/data --pcm-uplink-gain-db 6`
环境变量：`AIRSIM_PROFILE=qdc507 AIRSIM_QDC507_UAC=1 AIRSIM_BIND_PORTS=8580,8681,8682`

## 其他自建组件（不在本仓库）

| 组件 | 源码位置 | 说明 |
| --- | --- | --- |
| dj4g-agent | ~/dj4g-agent | 直连模组 AT/短信（替换 hideck） |
| mu300voice | ~/Doubao/chats/2026-11-26/new-chat-1/mu300voice | App 协议桥（8575） |
| cloud-media | ~/cloud-media | 云端媒体桥 |
| relay-shim | ~/relay-shim | relay HTTPS 门面 + 命令快轮询 |
| api-shim | ~/api-shim | 推送注册改写 |
| recorder | ~/recorder | 三段式录音 |
