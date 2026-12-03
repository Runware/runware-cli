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
