package cli

import "time"

// SetElicitTimeout changes how long an MCP elicitation waits for the user and
// returns the function that restores it.
func SetElicitTimeout(d time.Duration) func() {
	old := mcpElicitTimeout
	mcpElicitTimeout = d
	return func() { mcpElicitTimeout = old }
}
