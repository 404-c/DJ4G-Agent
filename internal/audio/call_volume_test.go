package audio

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func volumeFixture(t *testing.T) (*Bridge, func(string)) {
	t.Helper()
	t.Setenv("AIRSIM_PROFILE", "qdc507")
	b := &Bridge{}
	path := filepath.Join(t.TempDir(), "call-volume.json")
	if !b.UseCallVolume(path) {
		t.Fatal("profile")
	}
	if err := b.ConfigureGain(1, 2); err != nil {
		t.Fatal(err)
	}
	return b, func(s string) {
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCallVolumeBoundsAndRouting(t *testing.T) {
	b, write := volumeFixture(t)
	for db := -5; db <= 10; db++ {
		write(fmt.Sprintf(`{"downlink_gain_db":%d,"uplink_gain_db":%d,"web_uplink_gain_db":%d}`, 5-db, db, db))
		status := b.Status()
		if status["web_uplink_gain_db"] != db || status["downlink_gain_db"] != 5-db || status["uplink_gain_db"] != db {
			t.Fatal("wrong status")
		}
		for _, app := range []bool{false, true} {
			down, up := b.qdcGains(app)
			expectedUp := db
			if !app {
				expectedUp = 0
			}
			for _, c := range []struct {
				gain *pcmGain
				want int
			}{{down, 5 - db}, {up, expectedUp}} {
				packet := gainPCM(1000, -1000, 32767, -32768)
				c.gain.apply(packet)
				for i := 0; i < 4; i++ {
					n := int16(binary.LittleEndian.Uint16(packet[2*i:]))
					if i < 2 {
						want := int16(math.Round(1000 * math.Pow(10, float64(c.want)/20)))
						if i == 1 {
							want = -want
						}
						if n != want {
							t.Fatalf("app=%v gain %d: %d expected %d", app, c.want, n, want)
						}
					} else if c.want > 0 && (math.Abs(float64(n)) > gainCeiling || (i == 3) != (n < 0)) {
						t.Fatal("limiter overflow")
					}
				}
			}
		}
	}
}

func TestCallVolumeNextStream(t *testing.T) {
	b, write := volumeFixture(t)
	write(`{"downlink_gain_db":0,"uplink_gain_db":-3,"web_uplink_gain_db":-4}`)
	d, u := b.qdcGains(true)
	write(`{"downlink_gain_db":10,"uplink_gain_db":-5,"web_uplink_gain_db":0}`)
	dn, un := b.qdcGains(true)
	if d.factor != 1 || u.factor != newPCMGain(-3, 8000).factor || dn.factor != newPCMGain(10, 8000).factor || un.factor != newPCMGain(-5, 8000).factor {
		t.Fatal("per-session snapshot changed")
	}
}

func TestCallVolumeInvalidFallback(t *testing.T) {
	b, write := volumeFixture(t)
	for _, x := range []string{"", "{}", "null", "0.5", "-6", "11", `"-3"`, `0,"extra":7`, `0}{}`} {
		if x != "" {
			write(`{"downlink_gain_db":0,"uplink_gain_db":-3,"web_uplink_gain_db":` + x + "}")
		}
		if _, ok := b.callVolume(); ok {
			t.Fatal("bad volume accepted")
		}
		d, u := b.qdcGains(true)
		if d.factor != newPCMGain(1, 8000).factor || u.factor != newPCMGain(2, 8000).factor {
			t.Fatal("legacy gains lost")
		}
	}
	if len(AppPCMHello) != len("AIRSIMPCM1\n") {
		t.Fatal("local greeting length")
	}
}

func TestCallVolumeBeforeFirstSave(t *testing.T) {
	b, _ := volumeFixture(t)
	for _, pair := range [][2]int{{0, -3}, {11, 12}, {-5, 0}} {
		if err := b.ConfigureGain(pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
		down, app := b.qdcGains(true)
		_, web := b.qdcGains(false)
		if down.factor != newPCMGain(min(10, pair[0]), 8000).factor || app.factor != newPCMGain(min(10, pair[1]), 8000).factor || web.factor != 1 || b.Status()["web_uplink_gain_db"] != -4 {
			t.Fatal("fallback mismatch or duplicate gain")
		}
	}
}
