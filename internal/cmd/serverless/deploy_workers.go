package serverless

import (
	"context"
	"fmt"

	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
)

const (
	workerStatusUnhealthy = "unhealthy"
	workerStatusReady     = "ready"
	workerStatusBusy      = "busy"
	// reasonVolumeDiskShort is a worker waiting for disk for its Shared Volumes'
	// files. It is `pulling` while the wait may still end, so it is trouble
	// before the worker turns unhealthy. The published spec does not list
	// statusReason values yet; this is the API's value for that wait.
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

// workersPageLimit is the most workers a list page holds. One page covers an
// app's live workers unless it runs more than that; the watch is best effort.
const workersPageLimit serverlessapi.Limit = 100

// observe reads the app's live workers and returns the trouble it found when it
// differs from the last one. An unhealthy worker is the cause before one still
// waiting for disk, since the rollout keeps waiting on the latter; among equals
// the newest wins, which during an update is one of the version rolling out.
//
// A cause is forgotten only when that same worker is seen serving again, so a
// worker that recovered is not blamed later. A worker that is stopping or gone
// keeps it: that is the API stopping the worker after the rollout failed, when
// its reason becomes the stop. An unreadable list changes nothing and never
// fails the wait.
func (w *workerWatch) observe(ctx context.Context) (workerTrouble, bool) {
	all := "all"
	live := serverlessapi.WorkerStateFilterLive
	limit := workersPageLimit
	page, err := w.client.ListWorkers(ctx, w.appID, serverlessapi.ListWorkersParams{VersionId: &all, State: &live, Limit: &limit})
	if err != nil {
		return workerTrouble{}, false
	}
	var cause *serverlessapi.Worker
	for i := range page.Data {
		wk := &page.Data[i]
		rank := troubleRank(wk)
		if rank == 0 {
			if w.last != nil && wk.Id.String() == w.last.id && isServing(wk) {
				w.last = nil
			}
			continue
		}
		if cause == nil || rank > troubleRank(cause) || (rank == troubleRank(cause) && wk.CreatedAt.After(cause.CreatedAt)) {
			cause = wk
		}
	}
	if cause == nil {
		return workerTrouble{}, false
	}
	t := workerTrouble{id: cause.Id.String(), status: string(cause.Status), reason: workerReason(cause)}
	if w.last != nil && *w.last == t {
		return t, false
	}
	w.last = &t
	return t, true
}

// troubleRank orders the trouble a worker is in: 2 for a failed start, 1 for a
// wait for disk, 0 for none.
func troubleRank(wk *serverlessapi.Worker) int {
	switch {
	case string(wk.Status) == workerStatusUnhealthy:
		return 2
	case workerReason(wk) == reasonVolumeDiskShort:
		return 1
	default:
		return 0
	}
}

func isServing(wk *serverlessapi.Worker) bool {
	return string(wk.Status) == workerStatusReady || string(wk.Status) == workerStatusBusy
}

func workerReason(wk *serverlessapi.Worker) string {
	if wk.StatusReason == nil {
		return ""
	}
	return *wk.StatusReason
}

// cause is the last trouble seen, or "" when the wait saw none.
func (w *workerWatch) cause() string {
	if w == nil || w.last == nil {
		return ""
	}
	return w.last.String()
}
