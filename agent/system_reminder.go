package agent

import "github.com/Autumn-27/norma/harness"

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
