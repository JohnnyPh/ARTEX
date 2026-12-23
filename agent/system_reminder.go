package agent

import (
	"context"
	"strings"

	"github.com/Autumn-27/norma/harness"
)

type platformSystemReminderKey struct{}

// WithPlatformSystemReminder attaches trusted, request-local platform context
// refreshed immediately before every model turn. It is never persisted as a
// user message and therefore does not pollute the transcript.
func WithPlatformSystemReminder(ctx context.Context, fn func() string) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, platformSystemReminderKey{}, fn)
}

// systemReminderSource is an optional host extension implemented by ARTEX's
// orchestration hooks. Norma calls the returned function at every model-turn
// boundary, so controls that arrive during a tool batch become trusted reminder
// context for the next turn without failing or rewriting any tool call.
type systemReminderSource interface {
	SystemReminder() string
}

func dynamicSystemReminder(hooks harness.HookRunner) func() string {
	source, ok := hooks.(systemReminderSource)
	if !ok {
		return nil
	}
	return source.SystemReminder
}

func combinedSystemReminder(ctx context.Context, hooks harness.HookRunner) func() string {
	platform, _ := ctx.Value(platformSystemReminderKey{}).(func() string)
	hook := dynamicSystemReminder(hooks)
	if platform == nil {
		return hook
	}
	return func() string {
		parts := make([]string, 0, 2)
		if value := strings.TrimSpace(platform()); value != "" {
			parts = append(parts, "[PLATFORM CONTINUATION — MUST FOLLOW]\n"+value)
		}
		if hook != nil {
			if value := strings.TrimSpace(hook()); value != "" {
				parts = append(parts, value)
			}
		}
		return strings.Join(parts, "\n\n")
	}
}
