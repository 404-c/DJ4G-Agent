package gatewayd

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
)

// updateSigningPublicKey 是发布签名公钥（Ed25519 raw, base64）。
// 私钥只存在 GitHub Actions secret（RELEASE_SIGNING_KEY），发布时对
// SHA256SUMS 生成 SHA256SUMS.sig；设备安装前必须验签通过。
const updateSigningPublicKey = "7m08p95FTM2gWq+j1OXLyAQvR9qhKbzgoAAnqDe1PFk="

func updateVerifyKey() (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(updateSigningPublicKey)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("内置更新公钥无效")
	}
	return ed25519.PublicKey(raw), nil
}

// verifyUpdateManifest 校验 Release 的 SHA256SUMS 签名。
func verifyUpdateManifest(pub ed25519.PublicKey, manifest, signature []byte) error {
	if len(signature) != ed25519.SignatureSize {
		return errors.New("安装包签名缺失或长度无效，拒绝安装")
	}
	if !ed25519.Verify(pub, manifest, signature) {
		return errors.New("安装包签名校验失败，拒绝安装")
	}
	return nil
}
