package core

import "time"

// SetFollowTick shortens the tick of Follow for a test and returns the undo.
func SetFollowTick(d time.Duration) (undo func()) {
	old := followTick
	followTick = d
	return func() { followTick = old }
}
