package gatewayd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const apkPEM = "dj4g-agent-apk.pem"

func usesAPK() bool { _, err := os.Stat("/etc/apk/arch"); return err == nil }
func formatName(apk bool) string {
	if apk {
		return "APK"
	}
	return "IPK"
}

type packageCommand func(context.Context, string, ...string) ([]byte, error)
type apkInfo struct{ Name, Version, Arch string }

func (a apkInfo) matches(tag string) bool {
	_, ok := versionParts(tag)
	return ok && a.Name == updatePackageName && a.Arch == updatePackageArch && a.Version == strings.TrimPrefix(tag, "v")
}

// The release manifest was verified by the embedded Ed25519 key. Scope the
// APK signer to this transaction. Never modify the firmware's trusted keys.
func prepareAPKKey(ctx context.Context, manifest []byte, work, base string) error {
	want, err := checksumFor(manifest, apkPEM)
	if err != nil {
		return err
	}
	dir := filepath.Join(work, "keys")
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, apkPEM)
	if err = downloadUpdate(ctx, base+apkPEM, path, 8192); err != nil {
		return err
	}
	if got, err := fileSHA(path); err != nil || got != want {
		return errors.New("APK 验签公钥校验失败")
	}
	return nil
}
func apkRun(ctx context.Context, run packageCommand, pkg string, args ...string) ([]byte, error) {
	keys := filepath.Join(filepath.Dir(pkg), "keys")
	return run(ctx, "apk", append([]string{"--no-network", "--keys-dir", keys}, args...)...)
}
func checkAPK(ctx context.Context, run packageCommand, pkg, tag string) error {
	if filepath.Base(pkg) != assetFor(tag, true) {
		return errors.New("APK 文件名不匹配")
	}
	if _, err := apkRun(ctx, run, pkg, "verify", pkg); err != nil {
		return errors.New("APK 签名验证失败")
	}
	raw, err := apkRun(ctx, run, pkg, "adbdump", "--format", "json", pkg)
	var meta struct{ Info apkInfo }
	if err != nil || json.Unmarshal(raw, &meta) != nil || !meta.Info.matches(tag) {
		return errors.New("APK 包名、版本或架构不匹配")
	}
	if _, err := apkRun(ctx, run, pkg, "--simulate", "--no-scripts", "add", "--force-reinstall", pkg); err != nil {
		return errors.New("APK 安装预检失败，请检查依赖和空间")
	}
	return nil
}
func installAPK(ctx context.Context, run packageCommand, pkg, tag string) error {
	if _, err := apkRun(ctx, run, pkg, "--no-scripts", "add", "--force-reinstall", pkg); err != nil {
		return errors.New("APK 安装失败，未自动重试")
	}
	raw, err := run(ctx, "apk", "--no-network", "query", "--format", "json", "--fields", "name,version,arch", "--installed", updatePackageName)
	var got []apkInfo
	if err != nil || json.Unmarshal(raw, &got) != nil || len(got) != 1 || !got[0].matches(tag) {
		return errors.New("未确认已安装的 APK 版本")
	}
	return nil
}

// A latest redirect identifies a tag only. Require the signed manifest
// before offering an APK when the GitHub releases API is unavailable.
func apkLatest(ctx context.Context, tag string) (map[string]any, error) {
	dir, err := os.MkdirTemp("/tmp", "airsim-apk-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	get := func(name string, limit int64) ([]byte, error) {
		file := filepath.Join(dir, name)
		if e := downloadUpdate(ctx, releasePage+"/download/"+tag+"/"+name, file, limit); e != nil {
			return nil, e
		}
		return os.ReadFile(file)
	}
	manifest, err := get("SHA256SUMS", 65536)
	if err != nil {
		return nil, err
	}
	sig, err := get("SHA256SUMS.sig", 1024)
	if err != nil {
		return nil, err
	}
	pub, err := updateVerifyKey()
	if err != nil {
		return nil, err
	}
	if err = verifyUpdateManifest(pub, manifest, sig); err != nil {
		return nil, err
	}
	return apkManifestResult(manifest, tag), nil
}
func apkManifestResult(manifest []byte, tag string) map[string]any {
	for _, asset := range []string{assetFor(tag, true), apkPEM} {
		if _, err := checksumFor(manifest, asset); err != nil {
			return selectReleaseFor(nil, version, false, true)
		}
	}
	r := releaseResultForLatest(tag)
	r["package_format"] = "APK"
	return r
}
