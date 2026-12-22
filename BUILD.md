# QDC507 早期分组件部署记录

> **构建当前 DJ4G-Agent 请使用[集成版构建指南](docs/dj4g-agent/BUILD.md)和[IPK 安装指南](docs/dj4g-agent/INSTALL.md)。** 下文保留早期独立进程的版本、安装路径和防火墙示例，勿直接套用到当前 IPK。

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

## 自建组件（本仓库 `components/` 下，均有独立 go.mod）

| 组件 | 路径 | 说明 |
| --- | --- | --- |
| dj4g-agent | `components/dj4g-agent` | 直连模组 AT/短信（替换 hideck） |
| mu300voice | `components/mu300voice` | App 协议桥（8575） |
| cloud-media | `components/cloud-media` | 云端媒体桥（relay WSS ↔ PCM） |
| relay-shim | `components/relay-shim` | relay HTTPS 门面 + 命令快轮询 + 状态注入 |
| api-shim | `components/api-shim` | 推送注册改写、长轮询转发 |
| recorder | `components/recorder` | 三段式录音（混音/对方/自己，按天归档） |
| airsimtls | `components/airsimtls` | App 的 TLS 入口（9544） |

各自构建（在对应目录内）：

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o <名字> .
```

## 云端 relay 端口（19446）防火墙

`/etc/init.d/airsim-relay-shim` 的 `sync_firewall()` 维护 `AIRSIM_SHIM` 链，
只放行 127.0.0.1、路由器自身、当前 WAN IP。**必须再加局域网段**，
否则在家连 Wi-Fi 时 App 走云端模式（relay_url = airsim.example.com:19446，
局域网 DNS 解析到 192.168.31.1）会被 DROP：

```sh
iptables -A AIRSIM_SHIM -s 192.168.31.0/24 -j ACCEPT
```

已写入 init 脚本，重启保留。
