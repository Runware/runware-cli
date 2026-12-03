package api

import "errors"

// ErrModelRequired is returned by Run when the model argument is empty.
var ErrModelRequired = errors.New("model is required")

// ErrModelUploadViaRun is returned by Run when the resolved task type is
// modelUpload, which must go through 'runware model upload'.
var ErrModelUploadViaRun = errors.New("modelUpload is not supported by 'run'; use 'runware model upload' instead")

// ErrModelUploadTransport is returned by ModelUpload when the transport cannot
// stream pipeline status frames (modelUpload statuses are not available via
// getResponse polling, so the HTTP transport cannot follow the upload).
var ErrModelUploadTransport = errors.New("model upload requires the WebSocket transport; rerun with --transport ws")

// ErrNoWaitSync is returned by Run when NoWait is set for a task whose delivery
// is not async: the API keeps no result of a sync task to collect later.
var ErrNoWaitSync = errors.New("--no-wait needs async delivery: only an async task's result can be collected later")

// ErrNoWaitNoAsync is returned by Run when NoWait is set for a model whose
// schema offers no async delivery, before anything is sent.
var ErrNoWaitNoAsync = errors.New("--no-wait needs async delivery, which this model does not offer: only an async task's result can be collected later")
