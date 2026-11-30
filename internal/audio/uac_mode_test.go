package audio

import (
	"os"
	"testing"
)

func TestUACOnlySwitch(t *testing.T) {
	t.Setenv("AIRSIM_AUDIO_BACKEND", "")
	t.Setenv("AIRSIM_QDC507_UAC", "")
	if UACOnly() {
		t.Fatal("backend unset must not enable UAC-only")
	}
	if qdc507UAC() {
		t.Fatal("qdc507UAC must stay off when nothing is set")
	}

	// 只开 QDC507_UAC 仍保留厂商路由（默认路径不能被改变）。
	t.Setenv("AIRSIM_QDC507_UAC", "1")
	if UACOnly() {
		t.Fatal("QDC507_UAC alone must not enable UAC-only")
	}
	if !qdc507UAC() {
		t.Fatal("QDC507_UAC=1 should select ALSA capture")
	}

	// 显式 backend=uac 才跳过 adb/DSP 路由，并隐含 UAC 采集。
	for _, v := range []string{"uac", "UAC", " uac "} {
		t.Setenv("AIRSIM_AUDIO_BACKEND", v)
		if !UACOnly() {
			t.Fatalf("backend %q should enable UAC-only", v)
		}
		if !qdc507UAC() {
			t.Fatalf("backend %q should imply UAC capture", v)
		}
	}
}

func TestUACOnlyCheckTools(t *testing.T) {
	t.Setenv("AIRSIM_AUDIO_BACKEND", "uac")
	have := map[string]bool{"arecord": true, "aplay": true, "/bin/bash": true}
	lookup := func(name string) (string, error) {
		if have[name] {
			return "/usr/bin/" + name, nil
		}
		return "", os.ErrNotExist
	}
	if err := checkTools(lookup); err != nil {
		t.Fatalf("uac-only tools should pass: %v", err)
	}

	delete(have, "aplay")
	if err := checkTools(lookup); err == nil {
		t.Fatal("missing aplay must be reported in uac-only mode")
	}
}

func TestUACOnlyDiscover(t *testing.T) {
	t.Setenv("AIRSIM_AUDIO_BACKEND", "uac")
	t.Setenv("AIRSIM_PROFILE", "")
	d, err := Discover()
	if err != nil {
		t.Fatalf("UAC-only discover should not need sprdphone: %v", err)
	}
	if d.Capture == "" || d.Playback == "" {
		t.Fatalf("UAC-only devices incomplete: %+v", d)
	}
}
