package api

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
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
	lost     error
	cause    error
	taskUUID uuid.UUID
}

func (e *readBackStoppedError) Error() string {
	return fmt.Sprintf("%v. Reading it back stopped (%v) before it showed the task's outcome. %s", e.lost, e.cause, readBackHint(e.taskUUID))
}

func (e *readBackStoppedError) Unwrap() []error { return []error{e.cause, e.lost} }

// Resumable marks the error as one the CLI prints even when interrupted.
func (*readBackStoppedError) Resumable() {}

// readBackGaveUpError is how reading a lost reply back ends when it gives up
// without the task's outcome. It keeps lost, which names the task and gives the
// CLI its responseLost code.
type readBackGaveUpError struct {
	lost     error
	taskUUID uuid.UUID
}

func (e *readBackGaveUpError) Error() string {
	return fmt.Sprintf("%v. %s", e.lost, readBackHint(e.taskUUID))
}

func (e *readBackGaveUpError) Unwrap() error { return e.lost }

// readBackHint says when runware result can still collect a sync task whose
// reply was lost. getResponse follows a sync task only when it was sent over
// HTTP and ran past the server's sync wait, which goes on as async even after
// the connection dropped, and never one whose WebSocket dropped.
func readBackHint(taskUUID uuid.UUID) string {
	return fmt.Sprintf("runware result %s can still read it back only if it was sent over HTTP and ran past the server's 120 s sync wait", taskUUID)
}

// TaskNotFoundError is returned by Poll when getResponse kept answering
// without any record of the task for the whole wait: a taskUUID the API never
// received, or a sync task that finished in its own request, which getResponse
// never returns. Waited is how long its answers had no record of the task.
type TaskNotFoundError struct {
	TaskUUID uuid.UUID
	Waited   time.Duration
}

func (e *TaskNotFoundError) Error() string {
	return fmt.Sprintf("task %s not found: the API had no record of it after %s. Check the taskUUID. Only an async task can be read back, or a sync one that came back still processing", e.TaskUUID, e.Waited.Round(time.Second))
}

// ErrNoWaitSync is returned by Run when NoWait is set for a task whose delivery
// is not async: the API keeps no result of a sync task to collect later.
var ErrNoWaitSync = errors.New("--no-wait needs async delivery: only an async task's result can be collected later")

// ErrNoWaitNoAsync is returned by Run when NoWait is set for a model whose
// schema offers no async delivery, before anything is sent.
var ErrNoWaitNoAsync = errors.New("--no-wait needs async delivery, which this model does not offer: only an async task's result can be collected later")
