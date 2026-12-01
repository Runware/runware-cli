package serverless

import (
	"context"
	"fmt"

	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
)

const (
	workerStatusUnhealthy = "unhealthy"
	// reasonVolumeDiskShort is a worker waiting for disk for its Shared Volumes'
	// files. It is `pulling` while the wait may still end, so it is trouble
	// before the worker turns unhealthy.
	reasonVolumeDiskShort = "volume-disk-short"
)

// workerTrouble is a worker that cannot start, with the reason the API gives,
// such as a Shared Volume the worker failed to prepare (`fetch-failed`,
// `deadline-exceeded`) or an app container that keeps exiting.
type workerTrouble struct {
	id, status, reason string
}

func (t workerTrouble) String() string {
	if t.reason == "" {
		return fmt.Sprintf("worker %s is %s", t.id, t.status)
	}
	return fmt.Sprintf("worker %s is %s: %s", t.id, t.status, t.reason)
}

// workerWatch remembers the latest worker a deploy wait saw in trouble. The
// reason only exists while the worker does: once a rollout gives up, the API
// stops its workers and their reason becomes the stop, so the wait has to read
// it on the way.
type workerWatch struct {
	client *serverlessapi.Client
	appID  string
	last   *workerTrouble
}

// observe reads the app's live workers and returns the trouble it found when it
// differs from the last one. A worker in trouble stays the answer after it
// stops, and an unreadable list changes nothing: neither fails the wait.
func (w *workerWatch) observe(ctx context.Context) (workerTrouble, bool) {
	all := "all"
	live := serverlessapi.WorkerStateFilterLive
	page, err := w.client.ListWorkers(ctx, w.appID, serverlessapi.ListWorkersParams{VersionId: &all, State: &live})
	if err != nil {
		return workerTrouble{}, false
	}
	for i := range page.Data {
		wk := &page.Data[i]
		reason := ""
		if wk.StatusReason != nil {
			reason = *wk.StatusReason
		}
		if string(wk.Status) != workerStatusUnhealthy && reason != reasonVolumeDiskShort {
			continue
		}
		t := workerTrouble{id: wk.Id.String(), status: string(wk.Status), reason: reason}
		if w.last != nil && *w.last == t {
			return t, false
		}
		w.last = &t
		return t, true
	}
	return workerTrouble{}, false
}

// cause is the last trouble seen, or "" when the wait saw none.
func (w *workerWatch) cause() string {
	if w == nil || w.last == nil {
		return ""
	}
	return w.last.String()
}
