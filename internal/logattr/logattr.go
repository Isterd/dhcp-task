package logattr

// Keys logged by more than one package; one-off keys stay at the call.
// An error always goes under Err.
const (
	Err        = "err"
	Path       = "path"
	Generation = "generation"
	Servers    = "servers"
	Method     = "method"
	Status     = "status"
	Reason     = "reason"
	Files      = "files"
	Node       = "node"
)
