package traffic

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const captureTokenFile = "_capture-token"

// loadOrCreateCaptureToken keeps the panel-to-egress credential stable across
// backend restarts. Task sidecars intentionally survive a panel restart; an
// ephemeral token made every existing capture chain return 502 until its next
// runner reconciliation.
func loadOrCreateCaptureToken(dir string) (string, error) {
	path := filepath.Join(dir, captureTokenFile)
	read := func() (string, error) {
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return "", errors.New("capture token must be a private regular file")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		token := strings.TrimSpace(string(raw))
		if token == "" || len(token) > 128 || strings.ContainsFunc(token, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
		}) {
			return "", errors.New("capture token has invalid contents")
		}
		return token, nil
	}
	if token, err := read(); err == nil {
		return token, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	token := rand.Text()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return read() // another opener won the create race
	}
	if err != nil {
		return "", err
	}
	if _, err = f.WriteString(token + "\n"); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("create capture token: %w", err)
	}
	return token, nil
}
