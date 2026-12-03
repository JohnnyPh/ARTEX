package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAdoptTaskDraftUploadsMovesFilesIntoTaskWorkspace(t *testing.T) {
	dataDir := t.TempDir()
	draftID := "draft-safe-1"
	sourceDir := filepath.Join(dataDir, "drafts", draftID, "uploads")
	if err := os.MkdirAll(sourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "sample.bin"), []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := validateTaskDraftUploads(dataDir, draftID); err != nil {
		t.Fatalf("validateTaskDraftUploads: %v", err)
	}
	if err := adoptTaskDraftUploads(dataDir, draftID, 42); err != nil {
		t.Fatalf("adoptTaskDraftUploads: %v", err)
	}

	destination := filepath.Join(dataDir, "tasks", "42", "main", "uploads", "sample.bin")
	got, err := os.ReadFile(destination)
	if err != nil || string(got) != "fixture" {
		t.Fatalf("adopted file = %q, err=%v", got, err)
	}
	if _, err := os.Lstat(sourceDir); !os.IsNotExist(err) {
		t.Fatalf("draft uploads still exists after adoption: %v", err)
	}
}

func TestAdoptTaskDraftUploadsRejectsSymlinkedContent(t *testing.T) {
	dataDir := t.TempDir()
	draftID := "draft-symlink"
	sourceDir := filepath.Join(dataDir, "drafts", draftID, "uploads")
	if err := os.MkdirAll(sourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(sourceDir, "linked.txt")); err != nil {
		t.Fatal(err)
	}

	if err := validateTaskDraftUploads(dataDir, draftID); err == nil {
		t.Fatal("validateTaskDraftUploads accepted a symlinked upload")
	}
	if err := adoptTaskDraftUploads(dataDir, draftID, 43); err == nil {
		t.Fatal("adoptTaskDraftUploads accepted a symlinked upload")
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "secret" {
		t.Fatalf("outside file changed: %q, err=%v", got, err)
	}
}
