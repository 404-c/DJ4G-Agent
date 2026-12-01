package gatewayd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 与 404-c/DJ4G-Agent 真实 ipk（build-ipk.sh 生成）的 control 一致，只省略动态字段。
const testUpdateControl = "Package: dj4g-agent\nVersion: 0.1.1-r2\nDepends: libc, luci-base, rpcd, ca-bundle\nSection: utils\nPriority: optional\nArchitecture: aarch64_cortex-a53\nInstalled-Size: 16844\nMaintainer: DJ4G-Agent contributors\nDescription: DJ4G-Agent - AirSIM telephony gateway for OpenWrt + DJI 4G module\n"
const testUpdateIPKAsset = "dj4g-agent_0.1.1-r2_aarch64_cortex-a53.ipk"
const testUpdateIPKPath = "/tmp/" + testUpdateIPKAsset

func TestUpdateInstallTransactionFailsClosed(t *testing.T) {
	for _, mode := range []string{"success", "control-failure", "wrong-package", "wrong-version", "wrong-arch", "busy", "opkg-failure", "installed-version-mismatch", "list-installed-failure"} {
		t.Run(mode, func(t *testing.T) {
			var phases []string
			applied, preflightCalled := 0, false
			run := func(_ context.Context, name string, args ...string) ([]byte, error) {
				switch name {
				case "sh":
					script := `tar -xzOf "$1" ./control.tar.gz | tar -xzO ./control`
					if len(args) != 4 || args[0] != "-c" || args[1] != script || args[2] != "sh" || args[3] != testUpdateIPKPath {
						t.Fatalf("unexpected control read: %s %v", name, args)
					}
					if preflightCalled || applied != 0 || len(phases) != 1 || phases[0] != "verifying" {
						t.Fatal("read package metadata out of order")
					}
					if mode == "control-failure" {
						return nil, errors.New("tar failed")
					}
					control := testUpdateControl
					switch mode {
					case "wrong-package":
						control = strings.Replace(control, "Package: dj4g-agent", "Package: luci-app-airsim", 1)
					case "wrong-version":
						control = strings.Replace(control, "Version: 0.1.1-r2", "Version: 0.1.0-r1", 1)
					case "wrong-arch":
						control = strings.Replace(control, "aarch64_cortex-a53", "aarch64_generic", 1)
					}
					return []byte(control), nil
				case "opkg":
					if len(args) == 0 {
						t.Fatal("empty opkg call")
					}
					switch args[0] {
					case "install":
						if !preflightCalled || applied != 0 || len(phases) != 2 || phases[1] != "installing" {
							t.Fatal("installed before verification/preflight")
						}
						if len(args) != 3 || args[1] != "--force-reinstall" || args[2] != testUpdateIPKPath {
							t.Fatalf("unsafe install arguments: %v", args)
						}
						applied++
						if mode == "opkg-failure" {
							return nil, errors.New("opkg failed")
						}
						return nil, nil
					case "list-installed":
						if applied != 1 {
							t.Fatal("queried installed version before apply")
						}
						if mode == "list-installed-failure" {
							return nil, errors.New("opkg failed")
						}
						if mode == "installed-version-mismatch" {
							return []byte("dj4g-agent - 0.1.0-r1\n"), nil
						}
						return []byte("base-files - 1.0\n" + updatePackageName + " - 0.1.1-r2\n"), nil
					}
				}
				t.Fatalf("unexpected command: %s %v", name, args)
				return nil, nil
			}
			e := applyUpdatePackage(context.Background(), run, func() error {
				if len(phases) != 1 || phases[0] != "verifying" {
					t.Fatal("preflight before package metadata verification")
				}
				preflightCalled = true
				if mode == "busy" {
					return errors.New("busy")
				}
				return nil
			}, func(phase, _ string) { phases = append(phases, phase) }, testUpdateIPKPath, "v0.1.1-r2")
			if (e == nil) != (mode == "success") {
				t.Fatal(mode, e)
			}
			if applied > 1 {
				t.Fatal("install retried")
			}
			if mode == "control-failure" || strings.HasPrefix(mode, "wrong-") {
				if preflightCalled || applied != 0 {
					t.Fatal("invalid package reached preflight/install")
				}
			}
		})
	}
}

func TestUpdateDownloadBoundaries(t *testing.T) {
	for _, s := range []string{"https://github.com/owner/repo/file", "https://release-assets.githubusercontent.com/file?signature=x", "https://objects.githubusercontent.com/a"} {
		if !allowedReleaseDownload(s) {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"http://github.com/a", "https://github.com.evil.test/a", "https://user@github.com/a", "https://github.com:444/a", "file:///tmp/pkg", "https://127.0.0.1/a"} {
		if allowedReleaseDownload(s) {
			t.Fatal("unsafe redirect", s)
		}
	}
	dir := t.TempDir()
	if downloadUpdate(context.Background(), "file:///tmp/pkg", filepath.Join(dir, "pkg"), 10) == nil {
		t.Fatal("download accepted file URL")
	}
	if _, e := os.Stat(filepath.Join(dir, "pkg")); !os.IsNotExist(e) {
		t.Fatal("bad URL wrote a file")
	}
}

func TestUpdateChecksumAndPackageMetadata(t *testing.T) {
	h := strings.Repeat("a", 64)
	if got, e := checksumFor([]byte(h+"  "+testUpdateIPKAsset+"\n"), testUpdateIPKAsset); e != nil || got != h {
		t.Fatal(got, e)
	}
	for _, s := range []string{h + "  other.ipk", "bad  " + testUpdateIPKAsset, h + "  " + testUpdateIPKAsset + "\n" + h + "  " + testUpdateIPKAsset} {
		if _, e := checksumFor([]byte(s), testUpdateIPKAsset); e == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
	if e := validatePackageMetadata(testUpdateControl, "v0.1.1-r2"); e != nil {
		t.Fatal(e)
	}
	if e := validatePackageMetadata(strings.ReplaceAll(testUpdateControl, "\n", "\r\n"), "v0.1.1-r2"); e != nil {
		t.Fatal("CRLF control rejected", e)
	}
	for _, s := range []string{
		strings.Replace(testUpdateControl, "Version: 0.1.1-r2", "Version: 0.1.0-r1", 1),
		strings.Replace(testUpdateControl, "aarch64_cortex-a53", "aarch64_generic", 1),
		strings.Replace(testUpdateControl, "Package: dj4g-agent", "Package: unrelated", 1),
		"Package: dj4g-agent\n" + testUpdateControl,
		"",
	} {
		if validatePackageMetadata(s, "v0.1.1-r2") == nil {
			t.Fatal("wrong package metadata accepted")
		}
	}
}

func TestUpdateInstalledVersionMatch(t *testing.T) {
	list := "base-files - 1.0\n" + updatePackageName + " - 0.1.1-r2\n"
	if !installedVersionMatches(list, "0.1.1-r2") {
		t.Fatal("exact installed version not matched")
	}
	for _, tc := range []struct {
		list, want string
	}{
		{"", "0.1.1-r2"},
		{"dj4g-agent - 0.1.1-r2-extra\n", "0.1.1-r2"},
		{"dj4g-agent_0.1.1-r2 - 0.1.1-r2\n", "0.1.1-r2"},
		{"dj4g-agent - 0.1.0-r1\n", "0.1.1-r2"},
	} {
		if installedVersionMatches(tc.list, tc.want) {
			t.Fatalf("false version match: %q", tc.list)
		}
	}
}

func TestUpdatePlatformRequiresCapabilitiesNotReleaseNumbers(t *testing.T) {
	for _, tc := range []struct {
		name, arch, missing string
		queryError          bool
		ok                  bool
	}{
		{name: "aarch64-with-required-tools", arch: "aarch64\n", ok: true},
		{name: "wrong-architecture", arch: "x86_64"},
		{name: "unknown-architecture", queryError: true},
		{name: "missing-opkg", arch: "aarch64", missing: "opkg"},
		{name: "missing-tar", arch: "aarch64", missing: "tar"},
		{name: "missing-sha256sum", arch: "aarch64", missing: "sha256sum"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(_ context.Context, name string, args ...string) ([]byte, error) {
				if name != "uname" || strings.Join(args, " ") != "-m" {
					t.Fatalf("unexpected version query or device mutation: %s %v", name, args)
				}
				if tc.queryError {
					return nil, errors.New("unavailable")
				}
				return []byte(tc.arch), nil
			}
			lookup := func(name string) (string, error) {
				if name == tc.missing {
					return "", os.ErrNotExist
				}
				return "/usr/bin/" + name, nil
			}
			if e := validateUpdatePlatform(context.Background(), run, lookup); (e == nil) != tc.ok {
				t.Fatalf("platform result = %v, want allowed=%v", e, tc.ok)
			}
		})
	}
}

func TestUpdateServiceListening(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	url := srv.URL
	if !serviceListening(context.Background(), url) {
		t.Fatal("HTTP response not treated as running service")
	}
	srv.Close()
	if serviceListening(context.Background(), url) {
		t.Fatal("stopped service treated as running")
	}
}

func TestUpdateSelectionRequiresIPKAsset(t *testing.T) {
	var releases []githubRelease
	if e := json.Unmarshal([]byte(`[
	 {"tag_name":"v0.1.1-r2","assets":[{"name":"SHA256SUMS"},{"name":"dj4g-agent_0.1.1-r2_aarch64_cortex-a53.ipk"}]},
	 {"tag_name":"v0.1.1-r3","assets":[{"name":"dj4g-agent-0.1.1-r3_aarch64_cortex-a53.ipk"}]},
	 {"tag_name":"v0.1.1-r4","assets":[{"name":"dj4g-agent_0.1.1-r4_arm_cortex-a7_neon-vfpv4.ipk"}]},
	 {"tag_name":"v0.1.1-r5","assets":[{"name":"luci-app-airsim-0.1.1-r5.apk"}]},
	 {"tag_name":"v0.1.1-r6","prerelease":true,"assets":[{"name":"dj4g-agent_0.1.1-r6_aarch64_cortex-a53.ipk"}]}
	]`), &releases); e != nil {
		t.Fatal(e)
	}
	if r := selectRelease(releases, "0.1.1-r1", false); r["status"] != "available" || r["latest"] != "v0.1.1-r2" {
		t.Fatal("installable ipk asset not selected", r)
	}
	if r := selectRelease(releases, "0.1.1-r2", false); r["status"] != "current" {
		t.Fatal(r)
	}
	if r := selectRelease(releases, "0.1.1-r1", true); r["latest"] != "v0.1.1-r6" {
		t.Fatal("prerelease ipk asset not selected when previews enabled", r)
	}
}

func TestUpdateReleaseAssetName(t *testing.T) {
	for _, tag := range []string{"v0.1.1-r2", "0.1.1-r2"} {
		if got := releaseAssetName(tag); got != testUpdateIPKAsset {
			t.Fatalf("asset name for %q = %q", tag, got)
		}
	}
}

func TestUpdatePersistenceInterruptedJobAndCache(t *testing.T) {
	dir := t.TempDir()
	p, e := updatePolicyRead(dir)
	if e != nil || !p.Automatic || !p.Previews {
		t.Fatal("default check policy", e)
	}
	if e = updateWrite(dir, "update-policy.json", updatePolicy{}); e != nil {
		t.Fatal(e)
	}
	p, e = updatePolicyRead(dir)
	if e != nil || p.Automatic || p.Previews {
		t.Fatal("disable not persisted")
	}
	info, _ := os.Stat(filepath.Join(dir, "update-policy.json"))
	if info.Mode().Perm() != 0600 {
		t.Fatal("unsafe mode")
	}
	_ = updateWrite(dir, "update-job.json", updateJob{Phase: "installing", Target: "v0.1.1-r2"})
	lock, e := updateFileLock(dir, "update-install.lock")
	if e != nil {
		t.Fatal(e)
	}
	if !updateStatus(dir)["busy"].(bool) {
		t.Fatal("lost running job")
	}
	lock.Close()
	if updateStatus(dir)["job"].(updateJob).Phase != "interrupted" {
		t.Fatal("stale job shown as still installing")
	}
	_ = updateWrite(dir, "update-cache.json", updateCache{CheckedAt: time.Now(), Previews: true, Result: map[string]any{"status": "current", "latest": "v0.1.1-r2"}})
	r, e := checkUpdatesCached(context.Background(), dir, true, false)
	if e != nil || r["latest"] != "v0.1.1-r2" {
		t.Fatal("fresh cache not used", e)
	}
}

func TestUpdateRejectsUnsafeTagWithoutSpawning(t *testing.T) {
	for _, tag := range []string{"../../tmp/bad", "v0.0.0-r0", "v1.0.0-r1;reboot", "latest", ""} {
		if _, e := beginUpdate(t.TempDir(), tag); e == nil {
			t.Fatal("unsafe tag accepted", tag)
		}
	}
}
