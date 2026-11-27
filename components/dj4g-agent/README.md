# dj4g-agent

直连 QDC507 模组的 AT/短信服务（替代 hideck），监听 127.0.0.1:7577。

## 短信：收用 PDU（可重组长短信），发用文本模式

参考实现：
- 接收 + 分片重组：hideck `pkg/smscodec`（warthog618/sms 库 + UDH concat）
- 发送：AIRSIM `module/module-agent/sms.go`（文本模式）

### 接收（PDU 模式，CMGF=0）

- 常驻串口收 `+CMTI: "SM",<idx>` → `AT+CPMS="<mem>"` + `AT+CMGR=<idx>`（PDU hex）
- `decodeATDeliver`：SMSC 前缀裁剪 → 按声明长度裁剪 TPDU → GSM7 填充位归一化 →
  warthog618 `Unmarshal` + `Decode`
- 长短信：按 `(sender, UDH ref)` 分组，齐了按 seq 拼接成一条再入库；
  10 分钟未齐的按已有分片兜底合并
- 启动 `AT+CMGL=4` 全量校准（SM+ME），每 60 秒兜底

### 发送（文本模式，CMGF=1）

- `AT+CMGF=1` + `AT+CSCS="UCS2"` + `AT+CSMP=17,167,0,8`
- 按 UCS2 70 字符切片，`AT+CMGS="<UCS2 hex 号码>"` → 等 `>` → hex + Ctrl-Z
- 发完切回 `AT+CMGF=0` 给接收用

### 删除

短信保留在模组存储里直到 App ack；ack 后对合并消息的所有分片槽位执行 `AT+CMGD`。

## 串口

常驻独占 `ttyUSB2`（`+CMTI` 只从该口上报），读循环同时处理命令响应和 URC，`ATE0` 关回显。

## 构建

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o dj4g-agent .
```

部署：替换 `/root/dj4g-agent`，`/etc/init.d/dj4g-agent restart`。
