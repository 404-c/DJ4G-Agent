// qmivoice.go：VoLTE（IMS）拨号。
//
// 电路域（ATD）通话在接通前没有下行媒体，运营商提示音（关机/通话中）听不到；
// 随行号/hideck 的实测做法是走 QMI VOICE 的 VOICEDial（VoLTE），媒体在振铃阶段
// 就已经存在，配合守护的模块语音路由，UAC 采集即可拿到提示音。
// 这里只接管「拨号」：接听/挂断/状态仍走 AT（ATA/CHUP/CLCC 对 VoLTE 通话有效），
// 集成面最小、失败可回退 ATD。
package main

import (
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

// qmiDial 用 QMI VOICE 服务发起 VoLTE 拨号（仅首次初始化 QMI 管理器）。
func qmiDial(number string) (uint8, error) {
	qmiMu.Lock()
	defer qmiMu.Unlock()
	if qmiMgr == nil {
		// 初始化失败后最多每 60 秒重试一次，其余时间直接回退 ATD。
		if !qmiInitAt.IsZero() && time.Since(qmiInitAt) < 60*time.Second {
			return 0, errQMINotReady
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
		cfg := manager.Config{Device: dev, NoDial: true, DisableWMSInd: true, DisableIMSAInd: true}
		m := manager.New(cfg, nil)
		if err := m.Start(); err != nil {
			qmiInitAt = time.Now()
			log.Printf("qmi voice init failed: %v", err)
			return 0, err
		}
		qmiMgr = m
		log.Printf("qmi voice ready (VoLTE dialing)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	id, err := qmiMgr.VOICEDialCall(ctx, number)
	if err != nil {
		qmiFails++
		log.Printf("qmi dial %s failed: %v (fails=%d)", number, err, qmiFails)
		return 0, err
	}
	qmiCallID = id
	log.Printf("qmi dial %s -> call id %d (VoLTE)", number, id)
	return id, nil
}

type qmiNotReady struct{}

func (qmiNotReady) Error() string { return "qmi voice not ready" }

var errQMINotReady = qmiNotReady{}
