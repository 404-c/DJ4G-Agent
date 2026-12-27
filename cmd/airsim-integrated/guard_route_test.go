package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGuardLegacyADBRebuild(t *testing.T) {
	dir := t.TempDir()
	oldADB, oldNative, oldLock, oldTime := guardADBBin, guardNativeDir, guardRouteLock, lastRouteRebuild
	t.Cleanup(func() {
		guardADBBin, guardNativeDir, guardRouteLock, lastRouteRebuild = oldADB, oldNative, oldLock, oldTime
	})
	guardADBBin, guardNativeDir, guardRouteLock = filepath.Join(dir, "adb"), dir, filepath.Join(dir, "lock")
	lastRouteRebuild = time.Time{}
	t.Setenv("STATE", filepath.Join(dir, "loaded"))
	if err := os.Mkdir(filepath.Join(dir, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(guardADBBin, `
[ "$3" = shell ] || exit 3
case "$4" in
  *stop-route.sh*) [ -f "$STATE" ] || exit 0;;
esac
if [ -f "$STATE" ]; then printf 'QDC507_ROUTE_READY\r\n'; else echo NOT_READY; fi
exit 0
`)
	helper := filepath.Join(dir, "scripts", "module-route.sh")
	t.Setenv("AIRSIM_MODULE_ROUTE", helper)
	write(helper, "exit 1")
	if _, ready := guardPrepareRoute(); ready || routeRebuiltRecently(time.Minute) {
		t.Fatal("missing runtime was counted as a successful restart")
	}
	write(helper, `test "$1" = start && touch "$STATE"`)
	if method, ready := guardPrepareRoute(); !ready || method != "full" || !routeRebuiltRecently(time.Minute) {
		t.Fatal("complete cold reload did not arm the route")
	}
	if method, ready := guardPrepareRoute(); !ready || method != "fast" {
		t.Fatal("normal warm restart failed")
	}
	if _, err := os.Stat(guardRouteLock); !os.IsNotExist(err) {
		t.Fatal("lock leaked")
	}
}

func TestStartupRouteOnlyConfirmedColdAndIdle(t *testing.T) {
	dir := t.TempDir()
	oldADB, oldNative, oldLock := guardADBBin, guardNativeDir, guardRouteLock
	t.Cleanup(func() {
		guardADBBin, guardNativeDir, guardRouteLock = oldADB, oldNative, oldLock
	})
	guardADBBin, guardNativeDir, guardRouteLock = filepath.Join(dir, "adb"), dir, filepath.Join(dir, "lock")
	helper := filepath.Join(dir, "module-route.sh")
	state := filepath.Join(dir, "loads")
	t.Setenv("STATE", state)
	t.Setenv("AIRSIM_MODULE_ROUTE", helper)
	t.Setenv("AIRSIM_QDC507_UAC", "1")
	t.Setenv("AIRSIM_AUDIO_BACKEND", "")
	if err := os.WriteFile(guardADBBin, []byte(`#!/bin/sh
[ "$3" = shell ] || exit 2
if [ -s "$STATE" ]; then echo QDC507_ROUTE_READY; exit 0; fi
case "$4" in
  *QDC507_COLD*) printf '%s\r\n' "$COLD_REPLY";;
esac
exit 0
`), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ntest \"$1\" = start && echo start >> \"$STATE\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	allowed := true
	idle := func(ctx context.Context) bool { return allowed && ctx.Err() == nil }
	t.Setenv("COLD_REPLY", "")
	guardStartupRoute(idle)
	t.Setenv("COLD_REPLY", "QDC507_COLD")
	allowed = false
	guardStartupRoute(idle)
	allowed = true
	t.Setenv("AIRSIM_AUDIO_BACKEND", "uac")
	guardStartupRoute(idle)
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatal("attempted load without idle and cold confirmation")
	}
	t.Setenv("AIRSIM_AUDIO_BACKEND", "")
	guardStartupRoute(idle)
	guardStartupRoute(idle)
	if data, err := os.ReadFile(state); err != nil || string(data) != "start\n" {
		t.Fatalf("expected one boot repair, got %q err=%v", data, err)
	}
}
