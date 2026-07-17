package engine

// DemoGuards returns the guard registry for the demo workflows.
// building_permit currently uses role checks only (no forgeable data guards).
func DemoGuards() *GuardRegistry {
	return NewGuardRegistry()
}
