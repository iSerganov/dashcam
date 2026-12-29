package dnscap

// States of the capture.
const (
	StateStarting = "starting"
	StateRunning  = "running"
	// StateUnavailable means no interface could be captured, most often because dashcamd does
	// not run as root.
	StateUnavailable = "unavailable"
)

// Stats is how the capture goes.
type Stats struct {
	State string
	// Reason says why the capture is unavailable, without naming any interface or address.
	Reason     string
	Interfaces int
	Packets    int64
	Names      int64
	// Dropped counts the batches of names left out because the reader was busy.
	Dropped int64
}
