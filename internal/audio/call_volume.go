package audio

import (
	"encoding/json"
	"os"
)

// AppPCMHello is confined to the integrated gateway's loopback connection.
// The signed App protocol, watch and webphone handshakes stay unchanged.
const AppPCMHello = "AIRSIMAPP1\n"

// UseCallVolume is called once, before accepting connections.
func (b *Bridge) UseCallVolume(path string) bool {
	if !qdc507Profile() {
		return false
	}
	b.volumePath = path
	return true
}

type callVolume struct{ down, app, web int }

// rpcd atomically replaces this small file. Each new stream gets one snapshot.
// An absent or damaged file falls back to bounded startup settings.
func (b *Bridge) callVolume() (callVolume, bool) {
	if b.volumePath == "" {
		return callVolume{}, false
	}
	data, err := os.ReadFile(b.volumePath)
	if err != nil || len(data) > 1024 {
		return callVolume{}, false
	}
	var fields map[string]*int
	if json.Unmarshal(data, &fields) != nil || len(fields) != 3 {
		return callVolume{}, false
	}
	down, app, web := fields["downlink_gain_db"], fields["uplink_gain_db"], fields["web_uplink_gain_db"]
	for _, v := range []*int{down, app, web} {
		if v == nil || *v < -5 || *v > 10 {
			return callVolume{}, false
		}
	}
	return callVolume{*down, *app, *web}, true
}

// Called with b.mu held. Before the first save, do not apply the old
// shared uplink gain a second time to the browser's microphone.
func (b *Bridge) volumeLocked() callVolume {
	if v, ok := b.callVolume(); ok {
		return v
	}
	return callVolume{b.downlinkDB, b.uplinkDB, -4}
}

func (b *Bridge) qdcGains(app bool) (down, up *pcmGain) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.volumePath != "" {
		volume := b.volumeLocked()
		db := 0 // Browser mic trim and limiting happen in its AudioWorklet.
		if app {
			db = volume.app
		}
		return newPCMGain(volume.down, 8000), newPCMGain(db, 8000)
	}
	return newPCMGain(b.downlinkDB, 8000), newPCMGain(b.uplinkDB, 8000)
}
