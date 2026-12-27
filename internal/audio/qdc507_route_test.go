package audio

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestQDC507RouteLegacyADB(t *testing.T) {
	old := qdc507ADB
	t.Cleanup(func() { qdc507ADB = old })
	qdc507ADB = filepath.Join(t.TempDir(), "adb")
	if err := os.WriteFile(qdc507ADB, []byte(`#!/bin/sh
[ "$1" = -s ] && [ "$2" = usb:fixture ] && [ "$3" = shell ] || exit 2
[ "$VOICE_WEB_MODULE_ASSETS" = /fixture/assets ] || exit 2
printf '%s\r\n' "$REPLY"
exit "$EXIT"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRSIM_ADB_SERIAL", "usb:fixture")
	t.Setenv("AIRSIM_MODULE_ASSETS", "/fixture/assets")
	for _, tc := range []struct {
		reply, exit string
		want        bool
	}{
		{"", "0", false}, {"MISSING", "0", false}, {"NOT_QDC507_ROUTE_READY", "0", false},
		{"QDC507_ROUTE_READY", "1", false}, {"QDC507_ROUTE_READY", "0", true},
	} {
		t.Setenv("REPLY", tc.reply)
		t.Setenv("EXIT", tc.exit)
		if got := qdc507RouteRunning(t.Context()); got != tc.want {
			t.Errorf("reply=%q exit=%s ready=%t", tc.reply, tc.exit, got)
		}
	}
}

func TestQDC507ModuleProbe(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FIXTURE", dir)
	script := strings.NewReplacer("/proc/", "$FIXTURE/proc/", "/run/", "$FIXTURE/run/", "/sys/", "$FIXTURE/sys/").Replace(QDC507RouteProbe)
	write := func(path, value string) {
		t.Helper()
		name := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name string, want bool) {
		t.Helper()
		out, err := exec.Command("sh", "-c", script).Output()
		if got := err == nil && QDC507RouteConfirmed(out); got != want {
			t.Errorf("%s ready=%t err=%v out=%q", name, got, err, out)
		}
	}
	check("cold boot", false)
	write("run/suixinghao-voice-route.pid", "42 77")
	write("proc/42/stat", strings.Repeat("0 ", 21)+"77")
	const enable = "sys/class/android_usb/f_audio/audio_enable"
	const capture = "proc/asound/card0/pcm4c/sub0/status"
	const playback = "proc/asound/card0/pcm4p/sub0/status"
	write(enable, "1")
	write(capture, "state: RUNNING")
	check("missing playback", false)
	write(playback, "state: RUNNING")
	check("duplex", true)
	write(capture, "state: CLOSED")
	check("missing capture", false)
	write(capture, "state: RUNNING")
	write(enable, "0")
	check("disabled", false)
	write(enable, "1")
	write("run/suixinghao-voice-route.pid", "42 76")
	check("pid reused", false)
}

func TestWaitQDC507Route(t *testing.T) {
	attempts := 0
	if !WaitQDC507Route(t.Context(), func(context.Context) bool { attempts++; return attempts == 2 }) {
		t.Fatal("did not wait for the bridge")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if WaitQDC507Route(ctx, func(context.Context) bool { return false }) {
		t.Fatal("accepted canceled probe")
	}
}

func TestQDC507RouteWritersSerialized(t *testing.T) {
	release, err := LockQDC507Route(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := LockQDC507Route(ctx); err == nil {
		t.Fatal("two route writers entered at once")
	}
}
