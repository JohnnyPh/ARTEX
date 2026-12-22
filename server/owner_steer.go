package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// steerTaskAgent places an authenticated owner instruction into the selected
// live agent's trusted control queue. The hook blocks that agent's next
// non-writeback tool call and returns the instruction to the model, so steering
// does not require cancelling the run first.
func (s *Server) steerTaskAgent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, http.StatusConflict, "Task is being deleted; agent steering is unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxWorkerMessageBytes)
	var req struct {
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
		IntentID  int64  `json:"intent_id,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "Request body too large")
			return
		}
		writeErr(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	message := strings.TrimSpace(req.Message)
	requestID := strings.TrimSpace(req.RequestID)
	if message == "" {
		writeErr(w, http.StatusBadRequest, "Message cannot be empty")
		return
	}
	if len([]rune(message)) > 4000 {
		writeErr(w, http.StatusBadRequest, "Message must not exceed 4000 characters")
		return
	}
	if !validWorkerMessageRequestID(requestID) {
		writeErr(w, http.StatusBadRequest, "request_id must be 1-128 characters of letters, digits, -, _, . or :")
		return
	}
	agentMessage, ok := s.prepareChatMentionMessage(w, message)
	if !ok {
		return
	}

	role := r.PathValue("role")
	response := map[string]any{"accepted": true, "role": role, "request_id": requestID}
	switch role {
	case "worker":
		if req.IntentID <= 0 {
			writeErr(w, http.StatusBadRequest, "intent_id is required for Worker steering")
			return
		}
		node, err := t.Store.GetNode(req.IntentID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if node == nil || node.Kind != db.KindIntent {
			writeErr(w, http.StatusNotFound, "intent not found")
			return
		}
		if node.State != "running" {
			writeErr(w, http.StatusConflict, "Only a running Worker can be steered without interruption")
			return
		}
		if err := s.engine.SteerWorkByOwner(req.IntentID, agentMessage); err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		act := userActivityWithAttachments("worker", message, nil)
		act.NodeID = &req.IntentID
		s.engine.emitActivity(t, act)
		response["intent_id"] = req.IntentID

	case "planner":
		lifecycle := t.lifecycleSnapshot()
		if lifecycle.Paused || s.engine.IsPaused(t.ID) || lifecycle.Queued || isTerminalStatus(lifecycle.Status) || s.engine.isSettling(t.ID) {
			writeErr(w, http.StatusConflict, "Planner steering requires an active, unpaused task")
			return
		}
		if err := s.engine.SteerAgentByOwner(t.ID, role, agentMessage); err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		s.engine.emitActivity(t, userActivityWithAttachments("planner", message, nil))
		t.Notify() // if the planner is between rounds, wake the next round now

	case "mainagent":
		// Serialize the busy check, queue write and finishTaskChat's queue clear.
		// This prevents a completed turn from leaving an instruction for a later run.
		s.chatMu.Lock()
		if !s.chatBusy[t.ID] {
			s.chatMu.Unlock()
			writeErr(w, http.StatusConflict, "The main agent is not currently running; send a normal message instead")
			return
		}
		seg := s.chatSeg[t.ID]
		if err := s.engine.SteerAgentByOwner(t.ID, role, agentMessage); err != nil {
			s.chatMu.Unlock()
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		s.chatMu.Unlock()
		act := userActivityWithAttachments("mainagent", message, nil)
		act.MainSeg = &seg
		s.engine.emitActivity(t, act)
		response["main_seg"] = seg

	default:
		writeErr(w, http.StatusBadRequest, "role must be mainagent|planner|worker")
		return
	}

	writeJSON(w, http.StatusAccepted, response)
}
