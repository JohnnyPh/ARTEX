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

func (s *Server) beginPPPoEMaintenance(ctx context.Context) (*TurnQuiesce, bool, error) {
	qctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	h, err := s.engine.BeginGlobalTurnQuiesce(qctx, "ARTEX PPPoE make-before-break rotation")
	if h == nil {
		return nil, false, err
	}
	// An automatic RouterOS caller can disconnect before the safe boundary.
	// That is not permission to force-cancel agent turns for a rotation the
	// caller will no longer perform. Leave the handle to the caller so it can
	// release the gate without a cutover.
	if err != nil && ctx.Err() != nil {
		return h, false, err
	}
	forced := err != nil
	if forced {
		for _, taskID := range h.Tasks() {
			s.engine.queueTaskResumeReminder(taskID,
				"ARTEX rotated its dedicated PPPoE egress after waiting 30 seconds for a safe model-turn boundary. The still-running call was cancelled as the maintenance backstop. Inspect the last transcript entry before retrying it; continue from preserved state without assuming the tool or model itself was broken.", h.PendingCount(taskID))
			s.engine.cancelExec(taskID, agent.AbortPPPoERedial)
			s.cancelTaskChat(taskID, agent.AbortPPPoERedial)
		}
		s.cancelAllChats(agent.AbortPPPoERedial)
	}
	generation := agent.InvalidateLLMIdleConnections()
	log.Printf("[pppoe] invalidated idle LLM connections before cutover (generation=%d)", generation)
	return h, forced, nil
}

func (s *Server) finishPPPoEMaintenance(h *TurnQuiesce, ok, forced bool) {
	if h == nil {
		return
	}
	if !ok {
		h.End("The planned PPPoE rotation failed before a verified cutover. Continue from the last persisted result; the platform did not intentionally invalidate a completed tool call.")
		return
	}
	reminder := "ARTEX completed a make-before-break rotation of its dedicated PPPoE egress. Continue from the last persisted tool result. Do not repeat a completed call solely because the public IP changed; retry only a call whose transcript shows no result."
	if forced {
		reminder += " The prior turn exceeded the 30-second maintenance grace and was cancelled, so inspect its final transcript entry before continuing."
	}
	h.End(reminder)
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

	// The browser disconnecting must not tear down a half-entered maintenance
	// gate. Once accepted, the bounded safe-turn drain and RouterOS operation are
	// owned by the server.
	h, forced, err := s.beginPPPoEMaintenance(context.Background())
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	ok := false
	defer func() { s.finishPPPoEMaintenance(h, ok, forced) }()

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
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "forced_after_timeout": forced, "result": result})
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
	s.pppoeMu.Lock()
	defer s.pppoeMu.Unlock()
	if s.pppoeMaintenance != nil {
		writeErr(w, http.StatusConflict, "PPPoE maintenance is already active")
		return
	}
	h, forced, err := s.beginPPPoEMaintenance(r.Context())
	if err != nil {
		if h != nil {
			s.finishPPPoEMaintenance(h, false, false)
		}
		if r.Context().Err() == nil {
			writeErr(w, http.StatusConflict, err.Error())
		}
		return
	}
	log.Printf("[pppoe] automatic redial reached a safe turn boundary (forced=%v)", forced)
	s.pppoeMaintenance = h
	go func(expected *TurnQuiesce) {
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
		s.pppoeMu.Lock()
		if s.pppoeMaintenance == expected {
			s.pppoeMaintenance = nil
			s.pppoeMu.Unlock()
			s.finishPPPoEMaintenance(expected, false, false)
			return
		}
		s.pppoeMu.Unlock()
	}(h)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "forced_after_timeout": forced})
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
	h := s.pppoeMaintenance
	s.pppoeMaintenance = nil
	s.pppoeMu.Unlock()
	if h == nil {
		writeErr(w, http.StatusConflict, "PPPoE maintenance is not active")
		return
	}
	log.Printf("[pppoe] automatic redial completed (success=%v)", req.Success)
	s.finishPPPoEMaintenance(h, req.Success, false)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

var _ io.Writer = (*limitedBuffer)(nil)
