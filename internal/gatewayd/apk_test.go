package gatewayd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestAPKChannel(t *testing.T) {
	var releases []githubRelease
	if err := json.Unmarshal([]byte(`[{"tag_name": "v0.1.2-r58", "assets": [{"name": "dj4g-agent_0.1.2-r58_aarch64_cortex-a53.ipk"}]}, {"tag_name": "v0.1.2-r57", "assets": [{"name": "dj4g-agent-0.1.2-r57.apk"}, {"name": "dj4g-agent-apk.pem"}, {"name": "SHA256SUMS"}, {"name": "SHA256SUMS.sig"}]}]`), &releases); err != nil {
		t.Fatal(err)
	}
	if got := selectReleaseFor(releases, "0.1.2-r55", false, true); got["latest"] != "v0.1.2-r57" || got["package_format"] != "APK" {
		t.Fatal(got)
	}
	if got := selectReleaseFor(releases, "0.1.2-r55", false, false); got["latest"] != "v0.1.2-r58" {
		t.Fatal(got)
	}
	for _, idx := range []int{0, 1, 2, 3} {
		r := releases[1]
		r.Assets = append(r.Assets[:idx:idx], r.Assets[idx+1:]...)
		if selectReleaseFor([]githubRelease{r}, "0.1.2-r55", false, true)["status"] != "no_release" {
			t.Fatal("incomplete APK offered", idx)
		}
	}
}
func TestAPKTransaction(t *testing.T) {
	for _, failure := range []string{"", "signature", "arch", "simulate", "busy", "install", "readback"} {
		t.Run("case-"+failure, func(t *testing.T) {
			installed := 0
			info := apkInfo{updatePackageName, "0.1.2-r57", updatePackageArch}
			bad := errors.New("blocked")
			run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
				s := strings.Join(args, " ")
				if name != "apk" || !strings.Contains(s, "--no-network") || strings.Contains(s, "allow-untrusted") {
					t.Fatal(s)
				}
				if !strings.Contains(s, "query") && !strings.Contains(s, "--keys-dir /tmp/test/keys") {
					t.Fatal(s)
				}
				switch {
				case strings.Contains(s, "verify"):
					if failure == "signature" {
						return nil, bad
					}
				case strings.Contains(s, "adbdump"):
					if failure == "arch" {
						info.Arch = "wrong"
					}
					return json.Marshal(map[string]any{"info": info})
				case strings.Contains(s, "--simulate"):
					if failure == "simulate" {
						return nil, bad
					}
				case strings.Contains(s, "--no-scripts add"):
					installed++
					if failure == "install" {
						return nil, bad
					}
				case strings.Contains(s, "query"):
					if failure == "readback" {
						info.Version = "0.1.2-r56"
					}
					return json.Marshal([]apkInfo{info})
				default:
					t.Fatal(s)
				}
				return nil, nil
			}
			err := applyUpdatePackage(context.Background(), run, func() error {
				if failure == "busy" {
					return bad
				}
				return nil
			}, func(string, string) {}, "/tmp/test/dj4g-agent-0.1.2-r57.apk", "v0.1.2-r57")
			if (err == nil) != (failure == "") || (installed == 1) != (failure == "" || failure == "install" || failure == "readback") {
				t.Fatal(failure, installed, err)
			}
		})
	}
}

func TestAPKRedirectRequiresCompleteManifest(t *testing.T) {
	tag := "v0.1.2-r57"
	line := func(asset string) string { return strings.Repeat("1", 64) + "  " + asset + "\n" }
	pkg := line(assetFor(tag, true))
	key := line(apkPEM)
	for _, input := range []string{"", line(assetFor(tag, false)), pkg, key, pkg + key + key} {
		if r := apkManifestResult([]byte(input), tag); r["status"] != "no_release" || r["latest"] != nil {
			t.Fatal(r)
		}
	}
	if r := apkManifestResult([]byte(pkg+key), tag); r["latest"] != tag || r["package_format"] != "APK" {
		t.Fatal(r)
	}
}
