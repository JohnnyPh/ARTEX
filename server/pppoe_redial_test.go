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

func TestAutomaticPPPoERedialRoutesUseMaintenanceTokenWithoutSession(t *testing.T) {
	t.Setenv(pppoeMaintenanceTokenEnv, "test-maintenance-token")
	s := &Server{
		engine: NewEngine(nil),
		jwtKey: []byte("0123456789abcdef0123456789abcdef"),
	}
	h := s.Handler()

	begin := httptest.NewRequest(http.MethodPost, "/api/internal/pppoe-redial/begin", strings.NewReader(`{}`))
	begin.Header.Set("X-ARTEX-Maintenance-Token", "test-maintenance-token")
	beginRec := httptest.NewRecorder()
	h.ServeHTTP(beginRec, begin)
	if beginRec.Code != http.StatusOK {
		t.Fatalf("begin status=%d body=%s", beginRec.Code, beginRec.Body.String())
	}

	complete := httptest.NewRequest(http.MethodPost, "/api/internal/pppoe-redial/complete", strings.NewReader(`{"success":false}`))
	complete.Header.Set("X-ARTEX-Maintenance-Token", "test-maintenance-token")
	completeRec := httptest.NewRecorder()
	h.ServeHTTP(completeRec, complete)
	if completeRec.Code != http.StatusOK {
		t.Fatalf("complete status=%d body=%s", completeRec.Code, completeRec.Body.String())
	}
}

func TestAutomaticPPPoERedialCallerDisconnectDoesNotCancelTurns(t *testing.T) {
	e := NewEngine(nil)
	runCtx, stopRun := context.WithCancel(context.Background())
	defer stopRun()
	_, done := e.registerTurnRun(runCtx, "39")
	defer done()
	s := &Server{engine: e}
	requestCtx, disconnect := context.WithCancel(context.Background())
	disconnect()
	h, forced, err := s.beginPPPoEMaintenance(requestCtx)
	if err == nil || h == nil || forced {
		t.Fatalf("handle=%v forced=%v err=%v, want a retained non-forced handle", h, forced, err)
	}
	if pending := h.PendingCount("39"); pending != 1 {
		t.Fatalf("pending=%d, want the running turn left intact", pending)
	}
	h.End("automatic redial request disconnected; no cutover occurred")
}

func TestRouterOSAutomaticRedialWaitsPastTurnGrace(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "deploy", "routeros", "artex-pppoe-redial.rsc"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(b)
	if got := strings.Count(script, "idle-timeout=45s"); got != 3 {
		t.Fatalf("RouterOS begin/complete fetch timeout count=%d, want 3", got)
	}
}
