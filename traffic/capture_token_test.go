package traffic

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCaptureTokenPersistsAndIsPrivate(t *testing.T) {
	dir := t.TempDir()
	first, err := loadOrCreateCaptureToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := loadOrCreateCaptureToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first == "" || first != second {
		t.Fatalf("capture tokens = %q, %q", first, second)
	}
	info, err := os.Stat(filepath.Join(dir, captureTokenFile))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("capture token mode = %o, want 600", got)
	}
}

func TestCaptureTokenRejectsBroadPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, captureTokenFile)
	if err := os.WriteFile(path, []byte("valid-token\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateCaptureToken(dir); err == nil {
		t.Fatal("broad capture-token permissions accepted")
	}
}
