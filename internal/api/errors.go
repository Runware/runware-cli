package api

import (
	"errors"
	"fmt"
)

// ErrModelRequired is returned by Run when the model argument is empty.
var ErrModelRequired = errors.New("model is required")

// ErrModelUploadViaRun is returned by Run when the resolved task type is
// modelUpload, which must go through 'runware model upload'.
var ErrModelUploadViaRun = errors.New("modelUpload is not supported by 'run'; use 'runware model upload' instead")

// ErrModelUploadTransport is returned by ModelUpload when the transport cannot
// stream pipeline status frames (modelUpload statuses are not available via
// getResponse polling, so the HTTP transport cannot follow the upload).
var ErrModelUploadTransport = errors.New("model upload requires the WebSocket transport; rerun with --transport ws")

// readBackStoppedError is how reading a lost reply back ends when the caller
// stops it. The task may still have run, so the error keeps lost, which names
// it, and it is resumable, so the CLI prints it even when interrupted.
type readBackStoppedError struct {
	lost  error
	cause error
}

func (e *readBackStoppedError) Error() string {
	return fmt.Sprintf("%v. Reading it back stopped: %v", e.lost, e.cause)
}

func (e *readBackStoppedError) Unwrap() []error { return []error{e.cause, e.lost} }

// Resumable marks the error as one the CLI prints even when interrupted.
func (*readBackStoppedError) Resumable() {}
