package server

import (
	"context"
	"errors"

	"github.com/Autumn-27/artex/agent"
)

const shutdownResumeReminder = "The ARTEX backend restarted after a planned shutdown. The previous run was stopped at a model-turn boundary after completed tool results were persisted. Continue from the last persisted transcript and graph state; do not repeat a completed tool call solely because the backend restarted."

const shutdownTimeoutResumeReminder = "The ARTEX backend restarted after a planned shutdown. It waited 30 seconds for a safe model-turn boundary, then cancelled the still-running call. Inspect the last transcript entry before deciding whether the interrupted call needs to be retried; continue from preserved graph and transcript state without guessing that the tool itself was broken."

// PrepareShutdown closes the admission side of the engine, then waits for live
// task agents to reach model-turn boundaries. The returned gate stays closed
// until the caller cancels the server root context, preventing a final model
// request from slipping between the drain and SIGTERM handling.
func (s *Server) PrepareShutdown(ctx context.Context) (*TurnQuiesce, error) {
	if s == nil || s.engine == nil {
		return &TurnQuiesce{}, nil
	}
	s.engine.beginDrain()
	h, err := s.engine.BeginGlobalTurnQuiesce(ctx, "backend shutdown")
	if h == nil {
		return nil, err
	}
	reminder := shutdownResumeReminder
	if err != nil {
		reminder = shutdownTimeoutResumeReminder
	}
	for _, taskID := range h.Tasks() {
		s.engine.queueTaskResumeReminder(taskID, reminder, h.Count(taskID))
		if err != nil && errors.Is(err, context.DeadlineExceeded) {
			s.engine.cancelExec(taskID, agent.AbortShutdown)
			s.cancelTaskChat(taskID, agent.AbortShutdown)
		}
	}
	if err != nil && errors.Is(err, context.DeadlineExceeded) {
		s.cancelAllChats(agent.AbortShutdown)
	}
	return h, err
}
