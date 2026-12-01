package gatewayd

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airsim.local/dj4g/internal/cloudagent"
	"airsim.local/dj4g/internal/pairing"
)

// pairFixtureClaim 用加密配对协议完成一次 claim，返回响应记录器。
func pairFixtureClaim(t *testing.T, d *daemon, registration map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	session, err := pairing.New(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	d.session = session
	body := encryptedPairingClaim(t, session, session.Code, registration)
	response := httptest.NewRecorder()
	d.claim(response, httptest.NewRequest("POST", "/pair/v1/claim", bytes.NewReader(body)))
	return response
}

func TestLocalPairingWritesBlockedLocalMode(t *testing.T) {
	dataDir := t.TempDir()
	d := pairingFixture(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("本地模式配对不应联系云端注册")
		return nil, nil
	})
	d.dataDir = dataDir
	registration := pairingRegistrationFixture(21)
	registration["local_mode"] = true
	response := pairFixtureClaim(t, d, registration)
	if response.Code != http.StatusOK || !d.paired {
		t.Fatalf("本地模式配对失败: HTTP %d %s", response.Code, response.Body.String())
	}
	if !cloudagent.LocalModeBlocked(dataDir) {
		t.Fatal("本地模式配对后云端 agent 的 local mode 记录未阻断云端出口")
	}
}

func TestCloudPairingClearsBlockedLocalMode(t *testing.T) {
	dataDir := t.TempDir()
	if err := cloudagent.SetLocalModeBlocked(dataDir, true); err != nil {
		t.Fatal(err)
	}
	d := pairingFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodPost || request.URL.String() != "http://127.0.0.1:8575/api/push/register" {
			t.Fatal("云模式配对的注册目标不正确")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"configured":true,"cloud_enabled":true}`)),
			Header:     make(http.Header),
		}, nil
	})
	d.dataDir = dataDir
	response := pairFixtureClaim(t, d, pairingRegistrationFixture(22))
	if response.Code != http.StatusOK || !d.paired {
		t.Fatalf("云模式配对失败: HTTP %d %s", response.Code, response.Body.String())
	}
	if cloudagent.LocalModeBlocked(dataDir) {
		t.Fatal("云模式配对成功后 local mode 记录仍阻断云端出口")
	}
}

func TestLocalModeStoreFailureDoesNotBlockPairing(t *testing.T) {
	// dataDir 指向普通文件，SetLocalModeBlocked 必然失败；配对本身不能被回滚。
	notADirectory := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(notADirectory, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := pairingFixture(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("本地模式配对不应联系云端注册")
		return nil, nil
	})
	d.dataDir = notADirectory
	registration := pairingRegistrationFixture(23)
	registration["local_mode"] = true
	response := pairFixtureClaim(t, d, registration)
	if response.Code != http.StatusOK || !d.paired {
		t.Fatalf("本地模式状态写入失败不应阻断配对: HTTP %d %s", response.Code, response.Body.String())
	}
}
