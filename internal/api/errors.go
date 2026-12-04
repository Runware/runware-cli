package api

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/api/transport"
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
	return fmt.Sprintf("%v. Reading it back stopped (%v) before it showed the task's outcome. %s", e.lost, e.cause, readBackHint(e.taskUUID, e.lost))
}

func (e *readBackStoppedError) Unwrap() []error { return []error{e.cause, e.lost} }

// Resumable marks the error as one the CLI prints even when interrupted.
func (*readBackStoppedError) Resumable() {}

// lostSyncReplyError is the error of a sync task whose reply was lost and whose
// outcome the CLI could not read back: reading it back gave up, or the task
// could not be read back at all. It keeps lost, which names the task and gives
// the CLI its responseLost code, and says whether runware result can still
// collect the task.
type lostSyncReplyError struct {
	lost     error
	taskUUID uuid.UUID
}

func (e *lostSyncReplyError) Error() string {
	return fmt.Sprintf("%v. %s", e.lost, readBackHint(e.taskUUID, e.lost))
}

func (e *lostSyncReplyError) Unwrap() error { return e.lost }

// readBackHint says whether runware result can still collect a sync task whose
// reply was lost, which depends on where lost says it was lost: getResponse
// follows a sync task sent over HTTP that ran past the server's sync wait, even
// after the connection dropped, though only from the end of that wait, and
// never one whose WebSocket dropped.
func readBackHint(taskUUID uuid.UUID, lost error) string {
	if connLost, ok := errors.AsType[*transport.ConnectionLostError](lost); !ok || !connLost.OverHTTP {
		return "runware result cannot read back a sync task whose WebSocket dropped"
	}
	return fmt.Sprintf("runware result %s can read it back after the server's 120 s sync wait, if the task was still running then", taskUUID)
}

// TaskNotFoundError is returned by Poll when getResponse kept answering
// without any record of the task for the whole wait: a taskUUID the API never
// received, or a sync task getResponse does not follow, such as one that
// finished within the server's sync wait or one whose WebSocket dropped.
// Waited is how long its answers had no record of the task.
type TaskNotFoundError struct {
	TaskUUID uuid.UUID
	Waited   time.Duration
}

func (e *TaskNotFoundError) Error() string {
	return fmt.Sprintf("task %s not found: the API had no record of it after %s. Check the taskUUID. Only an async task can be read back, or a sync one the API continued as async after its sync wait", e.TaskUUID, e.Waited.Round(time.Second))
}

// ErrNoWaitSync is returned by Run when NoWait is set for a task whose delivery
// is not async: the API keeps no result of a sync task to collect later.
var ErrNoWaitSync = errors.New("--no-wait needs async delivery: only an async task's result can be collected later")

// ErrNoWaitNoAsync is returned by Run when NoWait is set for a model whose
// schema offers no async delivery, before anything is sent.
var ErrNoWaitNoAsync = errors.New("--no-wait needs async delivery, which this model does not offer: only an async task's result can be collected later")
