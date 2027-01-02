// qmivoice.go：QMI 通道（短信 WMS 事件 + VoLTE 拨号）。
//
// 短信：这个模组（MU300/QDC507）实测不上报 +CMTI，AT 层只能靠轮询，最坏要等
// 一个扫描周期；通话期间串口归语音路由，更是只能堆在存储里等通话结束。
// 走 QMI WMS 的 New SMS 指示就没有这些问题——事件里自带 PDU，可直接解码入库，
// 不占串口、通话中也能收。ModemManager 对 QMI 类模组也是这个做法。
//
// 语音：电路域（ATD）通话在接通前没有下行媒体，运营商提示音（关机/通话中）听不到；
// 随行号/hideck 的实测做法是走 QMI VOICE 的 VOICEDial（VoLTE），媒体在振铃阶段
// 就已经存在，配合守护的模块语音路由，UAC 采集即可拿到提示音。
// 这里只接管「拨号」：接听/挂断/状态仍走 AT（ATA/CHUP/CLCC 对 VoLTE 通话有效），
// 集成面最小、失败可回退 ATD。
//
// 两者共用同一个 QMI 管理器：NoDial 表示只开服务、不做 WDS 拨号，不碰数据面。
package main

import (
	"bytes"
	"context"
	"log"
	"sync"
	"time"

	"github.com/iniwex5/quectel-qmi-go/pkg/manager"
)

var (
	qmiMu     sync.Mutex
	qmiMgr    *manager.Manager
	qmiInitAt time.Time
	qmiCallID uint8
	qmiFails  int
)

// ensureQMI 打开 QMI 服务（NoDial：只开服务，不拨 WDS，不碰数据连接）。
func ensureQMI() error {
	qmiMu.Lock()
	defer qmiMu.Unlock()
	return ensureQMILocked()
}

// qmiReady 报告 QMI 通道是否可用（供扫描循环决定是否重试初始化）。
func qmiReady() bool {
	qmiMu.Lock()
	defer qmiMu.Unlock()
	return qmiMgr != nil
}

// ensureQMILocked 调用方需持有 qmiMu。失败后最多每 60 秒重试一次，
// 其余时间直接让上层回退到 AT。
func ensureQMILocked() error {
	if qmiMgr != nil {
		return nil
	}
	if !qmiInitAt.IsZero() && time.Since(qmiInitAt) < 60*time.Second {
		return errQMINotReady
	}
	dev := manager.ModemDevice{
		ControlPath:  "/dev/cdc-wdm0",
		NetInterface: "wwan0",
		USBPath:      "1-1.2",
		VendorID:     0x2c7c,
		ProductID:    0x0125,
		DriverName:   "qmi_wwan_q",
		ATPort:       envOr("AIRSIM_AGENT_SERIAL", "/dev/ttyUSB2"),
	}
	cfg := manager.Config{
		Device:         dev,
		NoDial:         true,
		DisableWMSInd:  false, // 短信：打开 WMS 事件指示
		DisableIMSAInd: true,  // IMS 指示保持关闭，不动 VoLTE 现状
	}
	m := manager.New(cfg, nil)
	m.OnEvent(handleQMIEvent)
	if err := m.Start(); err != nil {
		qmiInitAt = time.Now()
		log.Printf("qmi init failed: %v", err)
		return err
	}
	qmiMgr = m
	qmiInitAt = time.Now()
	log.Printf("qmi ready (sms wms events + voice)")
	return nil
}

// qmiDrainMu 串行化 QMI 短信列举，避免多个指示同时触发重复读取。
var qmiDrainMu sync.Mutex

// handleQMIEvent 接收 QMI 指示。带 PDU 的直接解码入库；只带索引的走一次
// 列举（不动 AT 串口，通话中也能收）。
func handleQMIEvent(e manager.Event) {
	switch e.Type {
	case manager.EventVoiceCallStatus:
		voiceBook.Load().observeVoice(e.VoiceCalls)
	case manager.EventNewSMSRaw:
		log.Printf("qmi sms ind: storage=%d index=%d format=%d pdu_len=%d",
			e.StorageType, e.SMSIndex, e.SMSFormat, len(e.Pdu))
		if e.SMSFormat == 0 && len(e.Pdu) > 1 {
			go ingestQMIPdu(e.StorageType, e.SMSIndex, e.Pdu, false)
			return
		}
		go drainQMISMS("qmi new sms raw")
	case manager.EventNewSMS:
		log.Printf("qmi sms ind: storage=%d index=%d", e.StorageType, e.SMSIndex)
		go drainQMISMS("qmi new sms")
	}
}

// drainQMISMS 用 QMI 列出两处存储里的短信并逐条读 PDU 入库。
//
// 不用事件里给的 index：这个模组报的是相对指针（多次都是 index=0），两条短信
// 连着到会都指到最新一条，前一条就被跳过。列举拿的是真实槽位，不会漏。
func drainQMISMS(reason string) {
	qmiDrainMu.Lock()
	defer qmiDrainMu.Unlock()
	m := qmiManager()
	if m == nil {
		kickSMSRescan(200*time.Millisecond, reason+": qmi not ready")
		return
	}
	read := 0
	for _, storage := range []uint8{0, 1} { // 0=UIM(SM), 1=NV(ME)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		list, err := m.WMSListMessagesAuto(ctx, storage)
		cancel()
		if err != nil {
			log.Printf("qmi list storage=%d failed: %v", storage, err)
			continue
		}
		for _, it := range list {
			rctx, rcancel := context.WithTimeout(context.Background(), 8*time.Second)
			pdu, perr := m.WMSRawReadMessage(rctx, storage, it.Index)
			rcancel()
			if perr != nil || len(pdu) == 0 {
				log.Printf("qmi raw read %d/%d failed: %v", storage, it.Index, perr)
				continue
			}
			read++
			ingestQMIPdu(storage, it.Index, pdu, true)
		}
	}
	log.Printf("qmi drain: %d message(s) read (%s)", read, reason)
	if read == 0 {
		// 列举没拿到东西（模组标签状态异常，或短信还没落盘）：延迟 2 秒再让
		// AT 兜底扫一次，既不和刚到的写入抢，也不会把短信闷在存储里。
		kickSMSRescan(2*time.Second, reason+": empty drain")
	}
}

// ingestQMIPdu 把 QMI 拿到的 PDU 解码入库；解不开就退回 AT 扫描。
// 槽位也走 QMI 删除，整条链路都不碰串口。
func ingestQMIPdu(storage uint8, index uint32, pdu []byte, scanned bool) {
	if !acceptSMS(pdu, scanned, func(owner string) bool {
		if storage > 1 || callActiveFlag.Load() {
			return false
		}
		smsSlots.Lock()
		defer smsSlots.Unlock()
		mm := qmiManager()
		if mm == nil || callActiveFlag.Load() {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		current, err := mm.WMSRawReadMessage(ctx, storage, index)
		if err != nil || !bytes.Equal(current, pdu) || owner != scopeFromModem(at) || callActiveFlag.Load() || !sharedSMSSettings().get() {
			return false
		}
		if err := mm.WMSDeleteMessage(ctx, storage, index); err != nil {
			log.Print("qmi sms slot retained for next scan")
			return false
		}
		return true
	}) {
		kickSMSRescan(2*time.Second, "qmi sms pending")
	}
}

// qmiManager 返回已就绪的 QMI 管理器（未就绪时返回 nil）。
func qmiManager() *manager.Manager {
	qmiMu.Lock()
	defer qmiMu.Unlock()
	return qmiMgr
}

// qmiStorageName 把 QMI 存储类型映射成 AT 的存储名：0=UIM（即 SIM），其余按模组内存处理。
func qmiStorageName(t uint8) string {
	if t == 0 {
		return "SM"
	}
	return "ME"
}

// qmiDial 用 QMI VOICE 服务发起 VoLTE 拨号。
func qmiDial(number string) (uint8, error) {
	qmiMu.Lock()
	defer qmiMu.Unlock()
	if qmiMgr == nil {
		if err := ensureQMILocked(); err != nil {
			return 0, errQMINotReady
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	id, err := qmiMgr.VOICEDialCall(ctx, number)
	if err != nil {
		qmiFails++
		log.Printf("qmi dial unconfirmed (fails=%d)", qmiFails)
		return 0, err
	}
	qmiCallID = id
	log.Printf("qmi dial -> call id %d (VoLTE)", id)
	return id, nil
}

type qmiNotReady struct{}

func (qmiNotReady) Error() string { return "qmi voice not ready" }

var errQMINotReady = qmiNotReady{}
