package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent"
	"golang.org/x/crypto/ssh"
)

const (
	pppoeSSHAddrEnv          = "ARTEX_PPPOE_SSH_ADDR"
	pppoeSSHUserEnv          = "ARTEX_PPPOE_SSH_USER"
	pppoeSSHHostKeyEnv       = "ARTEX_PPPOE_SSH_HOST_KEY"
	pppoeSSHKeyFileEnv       = "ARTEX_PPPOE_SSH_KEY_FILE"
	pppoeMaintenanceTokenEnv = "ARTEX_PPPOE_MAINTENANCE_TOKEN"
	pppoeRedialScript        = "artex-pppoe-redial-force"
	pppoePrivateKeyMaxBytes  = 64 << 10
)

var pppoeOKPattern = regexp.MustCompile(`ARTEX_PPPOE_REDIAL_OK\s+old=([^\s]+)\s+new=([^\s]+)\s+active=([^\s]+)`)

type pppoeRedialConfig struct {
	Addr        string
	User        string
	Fingerprint string
	KeyFile     string
}

type pppoeRedialResult struct {
	OldIP  string `json:"old_ip"`
	NewIP  string `json:"new_ip"`
	Active string `json:"active_interface"`
}

func readPPPoERedialConfig() (pppoeRedialConfig, error) {
	c := pppoeRedialConfig{
		Addr:        strings.TrimSpace(os.Getenv(pppoeSSHAddrEnv)),
		User:        strings.TrimSpace(os.Getenv(pppoeSSHUserEnv)),
		Fingerprint: strings.TrimSpace(os.Getenv(pppoeSSHHostKeyEnv)),
		KeyFile:     strings.TrimSpace(os.Getenv(pppoeSSHKeyFileEnv)),
	}
	if c.Addr == "" || c.User == "" || c.Fingerprint == "" || c.KeyFile == "" {
		return c, errors.New("PPPoE redial is not configured on this ARTEX server")
	}
	if _, _, err := net.SplitHostPort(c.Addr); err != nil {
		return c, errors.New("PPPoE redial SSH address is invalid")
	}
	if !strings.HasPrefix(c.Fingerprint, "SHA256:") {
		return c, errors.New("PPPoE redial SSH host key fingerprint is invalid")
	}
	if !filepath.IsAbs(c.KeyFile) {
		return c, errors.New("PPPoE redial SSH key path is invalid")
	}
	key, err := readPPPoEPrivateKey(c.KeyFile)
	if err != nil {
		return c, err
	}
	for i := range key {
		key[i] = 0
	}
	return c, nil
}

func readPPPoEPrivateKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("PPPoE redial SSH key is unavailable")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("PPPoE redial SSH key permissions are too broad")
	}
	if info.Size() <= 0 || info.Size() > pppoePrivateKeyMaxBytes {
		return nil, errors.New("PPPoE redial SSH key size is invalid")
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("PPPoE redial SSH key is unavailable")
	}
	if _, err := ssh.ParsePrivateKey(key); err != nil {
		for i := range key {
			key[i] = 0
		}
		return nil, errors.New("PPPoE redial SSH key is invalid or encrypted")
	}
	return key, nil
}

func (s *Server) getPPPoERedial(w http.ResponseWriter, r *http.Request) {
	cfg, err := readPPPoERedialConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"configured":          err == nil,
		"router":              cfg.Addr,
		"username":            cfg.User,
		"auto_interval_min":   60,
		"idle_timeout_min":    15,
		"make_before_break":   true,
		"private_key_storage": "server_secret_file",
	})
}

// beginPPPoERotation serializes manual and scheduled RouterOS rotations without
// gating or cancelling agent turns. RouterOS preserves each established flow on
// its original PPP session, so there is no safe-turn boundary to wait for.
func (s *Server) beginPPPoERotation() (uint64, error) {
	s.pppoeMu.Lock()
	defer s.pppoeMu.Unlock()
	if s.pppoeMaintenance != 0 {
		return 0, errors.New("PPPoE rotation is already active")
	}
	s.pppoeRotationSeq++
	if s.pppoeRotationSeq == 0 {
		s.pppoeRotationSeq++
	}
	s.pppoeMaintenance = s.pppoeRotationSeq
	return s.pppoeMaintenance, nil
}

func (s *Server) finishPPPoERotation(id uint64, success bool) bool {
	s.pppoeMu.Lock()
	if id == 0 || s.pppoeMaintenance != id {
		s.pppoeMu.Unlock()
		return false
	}
	s.pppoeMaintenance = 0
	s.pppoeMu.Unlock()
	if success {
		generation := agent.InvalidateLLMIdleConnections()
		log.Printf("[pppoe] verified cutover; new LLM calls use connection generation=%d", generation)
	}
	return true
}

func (s *Server) postPPPoERedial(w http.ResponseWriter, r *http.Request) {
	cfg, err := readPPPoERedialConfig()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	key, err := readPPPoEPrivateKey(cfg.KeyFile)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer func() {
		for i := range key {
			key[i] = 0
		}
	}()

	// Once accepted, the RouterOS operation is owned by the server. It does not
	// stop active turns: old connections drain on the old PPP session while new
	// connections are marked onto the newly verified session.
	rotationID, err := s.beginPPPoERotation()
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	ok := false
	defer func() { s.finishPPPoERotation(rotationID, ok) }()

	redial := runRouterOSPPPoERedial
	if s.pppoeRedialFn != nil {
		redial = s.pppoeRedialFn
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	result, err := redial(ctx, cfg, key)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "PPPoE redial failed: "+err.Error())
		return
	}
	ok = true
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "forced_after_timeout": false, "result": result})
}

func runRouterOSPPPoERedial(ctx context.Context, cfg pppoeRedialConfig, privateKey []byte) (pppoeRedialResult, error) {
	signer, err := ssh.ParsePrivateKey(privateKey)
	if err != nil {
		return pppoeRedialResult{}, errors.New("private key is invalid or encrypted")
	}
	clientCfg := &ssh.ClientConfig{
		User: cfg.User,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			got := ssh.FingerprintSHA256(key)
			if subtle.ConstantTimeCompare([]byte(got), []byte(cfg.Fingerprint)) != 1 {
				return errors.New("RouterOS SSH host key does not match the pinned fingerprint")
			}
			return nil
		},
		Timeout: 10 * time.Second,
	}
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", cfg.Addr)
	if err != nil {
		return pppoeRedialResult{}, errors.New("cannot reach RouterOS SSH")
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(70 * time.Second))
	cc, chans, reqs, err := ssh.NewClientConn(conn, cfg.Addr, clientCfg)
	if err != nil {
		return pppoeRedialResult{}, errors.New("RouterOS SSH authentication failed")
	}
	client := ssh.NewClient(cc, chans, reqs)
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return pppoeRedialResult{}, errors.New("cannot open RouterOS SSH session")
	}
	defer session.Close()
	var output bytes.Buffer
	limited := &limitedBuffer{buf: &output, remaining: 16 << 10}
	session.Stdout, session.Stderr = limited, limited
	if err := session.Run("/system script run " + pppoeRedialScript); err != nil {
		return pppoeRedialResult{}, errors.New("RouterOS rejected or failed the redial script")
	}
	match := pppoeOKPattern.FindStringSubmatch(output.String())
	if len(match) != 4 {
		return pppoeRedialResult{}, errors.New("RouterOS did not confirm a verified cutover")
	}
	return pppoeRedialResult{OldIP: strings.TrimSuffix(match[1], "/32"), NewIP: strings.TrimSuffix(match[2], "/32"), Active: match[3]}, nil
}

type limitedBuffer struct {
	buf       *bytes.Buffer
	remaining int64
}

func (w *limitedBuffer) Write(p []byte) (int, error) {
	original := len(p)
	if w.remaining <= 0 {
		return original, nil
	}
	if int64(len(p)) > w.remaining {
		p = p[:w.remaining]
	}
	_, _ = w.buf.Write(p)
	w.remaining -= int64(len(p))
	return original, nil
}

func (s *Server) validatePPPoEMaintenanceToken(r *http.Request) bool {
	want := strings.TrimSpace(os.Getenv(pppoeMaintenanceTokenEnv))
	got := strings.TrimSpace(r.Header.Get("X-ARTEX-Maintenance-Token"))
	return want != "" && len(want) == len(got) && subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

func (s *Server) beginAutomaticPPPoERedial(w http.ResponseWriter, r *http.Request) {
	if !s.validatePPPoEMaintenanceToken(r) {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	rotationID, err := s.beginPPPoERotation()
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	log.Printf("[pppoe] automatic make-before-break rotation accepted (id=%d)", rotationID)
	go func(expected uint64) {
		timer := time.NewTimer(2 * time.Minute)
		defer timer.Stop()
		if s.ctx == nil {
			<-timer.C
		} else {
			select {
			case <-timer.C:
			case <-s.ctx.Done():
			}
		}
		if s.finishPPPoERotation(expected, false) {
			log.Printf("[pppoe] automatic rotation id=%d expired without cutover confirmation", expected)
		}
	}(rotationID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "forced_after_timeout": false})
}

func (s *Server) completeAutomaticPPPoERedial(w http.ResponseWriter, r *http.Request) {
	if !s.validatePPPoEMaintenanceToken(r) {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	data, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	var req struct {
		Success bool `json:"success"`
	}
	_ = json.Unmarshal(data, &req)
	s.pppoeMu.Lock()
	rotationID := s.pppoeMaintenance
	s.pppoeMu.Unlock()
	if rotationID == 0 {
		writeErr(w, http.StatusConflict, "PPPoE maintenance is not active")
		return
	}
	log.Printf("[pppoe] automatic redial completed (success=%v)", req.Success)
	if !s.finishPPPoERotation(rotationID, req.Success) {
		writeErr(w, http.StatusConflict, "PPPoE maintenance changed before completion")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

var _ io.Writer = (*limitedBuffer)(nil)
