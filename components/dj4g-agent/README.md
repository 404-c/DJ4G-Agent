# dj4g-agent

直连 QDC507 模组的 AT/短信服务（替代 hideck），监听 127.0.0.1:7577。

## 关键实现（2026-11-28 修复）

- **常驻串口**：独占一个 AT 口，用一条读循环同时处理命令响应和 URC；
  不再每条命令 fork `/root/atcmd`（那样会丢掉 +CMTI 新短信上报）。
- **URC 端口必须是 ttyUSB2**：模组的 `+CMTI` 只从 ttyUSB2 上报，
  指挥命令用 ttyUSB3 时永远收不到。启动参数 `-serial /dev/ttyUSB2`。
- **收到 +CMTI 只读/删对应槽位**：`AT+CMGR=<idx>` → 解码 → `AT+CMGD=<idx>`，
  不再“扫完全部槽位再清空”（会误删未解码消息）。
- **SM 索引从 0 开始**：兜底扫描范围 0..60。
- **命令回显**：启动发 `ATE0`，PDU 解析只接受纯十六进制行。
- **CMGS 长度**：按 3GPP 27.005 传 TPDU 长度（总量 - 1 - SMSC 长度），否则 `+CMS ERROR: 304`。

## 构建

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o dj4g-agent .
```

部署：替换 `/root/dj4g-agent`，`/etc/init.d/dj4g-agent restart`。
