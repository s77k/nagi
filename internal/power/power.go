// Package power wraps the OS-level "what happens when the queue is done"
// actions. Everything is best-effort: a refused shutdown must never stop the
// app from finishing its own cleanup.
package power

// Actions the UI offers for "when the queue drains".
const (
	Sleep    = "sleep"
	Shutdown = "shutdown"
)
