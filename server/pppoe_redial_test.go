package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPPPoEPrivateKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func setTestPPPoEConfig(t *testing.T) {
	t.Helper()
	t.Setenv(pppoeSSHAddrEnv, "192.0.2.1:22")
	t.Setenv(pppoeSSHUserEnv, "artex-redial")
	t.Setenv(pppoeSSHHostKeyEnv, "SHA256:test-fingerprint")
	keyPath := filepath.Join(t.TempDir(), "routeros-redial")
	if err := os.WriteFile(keyPath, []byte(testPPPoEPrivateKey(t)), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Setenv(pppoeSSHKeyFileEnv, keyPath)
}

func TestPPPoERedialHandlerUsesEphemeralKeyAndFixedOperation(t *testing.T) {
	setTestPPPoEConfig(t)
	s := &Server{engine: NewEngine(nil)}
	called := false
	s.pppoeRedialFn = func(_ context.Context, cfg pppoeRedialConfig, key []byte) (pppoeRedialResult, error) {
		called = true
		if cfg.User != "artex-redial" || !strings.Contains(string(key), "PRIVATE KEY") {
			t.Fatalf("unexpected redial input: cfg=%+v key=%q", cfg, key)
		}
		return pppoeRedialResult{OldIP: "198.51.100.1", NewIP: "203.0.113.2", Active: "pppoe-artex-b"}, nil
	}
	rec := httptest.NewRecorder()
	s.postPPPoERedial(rec, httptest.NewRequest(http.MethodPost, "/api/settings/pppoe-redial", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK || !called {
		t.Fatalf("status=%d called=%v body=%s", rec.Code, called, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "PRIVATE KEY") {
		t.Fatal("response disclosed the server-side private key")
	}
	if !strings.Contains(rec.Body.String(), `"new_ip":"203.0.113.2"`) {
		t.Fatalf("response=%s", rec.Body.String())
	}
}

func TestPPPoERedialRejectsBroadKeyPermissionsBeforeMaintenance(t *testing.T) {
	setTestPPPoEConfig(t)
	keyPath := os.Getenv(pppoeSSHKeyFileEnv)
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Server{engine: NewEngine(nil)}
	rec := httptest.NewRecorder()
	s.postPPPoERedial(rec, httptest.NewRequest(http.MethodPost, "/api/settings/pppoe-redial", strings.NewReader(`{}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	s.engine.turnMu.Lock()
	defer s.engine.turnMu.Unlock()
	if s.engine.turnGlobal != nil {
		t.Fatal("invalid input installed a maintenance gate")
	}
}

func TestAutomaticPPPoERedialRequiresToken(t *testing.T) {
	t.Setenv(pppoeMaintenanceTokenEnv, "test-token")
	s := &Server{engine: NewEngine(nil)}
	rec := httptest.NewRecorder()
	s.beginAutomaticPPPoERedial(rec, httptest.NewRequest(http.MethodPost, "/api/internal/pppoe-redial/begin", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}
