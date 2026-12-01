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

// workersPageLimit is the most workers a list page holds. One page covers an
// app's live workers unless it runs more than that; the watch is best effort.
const workersPageLimit serverlessapi.Limit = 100

// observe reads the app's live workers and returns the trouble it found when it
// differs from the last one. Of several workers in trouble it takes the newest,
// which during an update is one of the version being rolled out. Once live
// workers are listed and none is in trouble, the last trouble is forgotten, so a
// worker that recovered is not blamed later. An empty list keeps it: that is the
// API having stopped the worker, whose reason is then the stop. An unreadable
// list changes nothing and never fails the wait.
func (w *workerWatch) observe(ctx context.Context) (workerTrouble, bool) {
	all := "all"
	live := serverlessapi.WorkerStateFilterLive
	limit := workersPageLimit
	page, err := w.client.ListWorkers(ctx, w.appID, serverlessapi.ListWorkersParams{VersionId: &all, State: &live, Limit: &limit})
	if err != nil || len(page.Data) == 0 {
		return workerTrouble{}, false
	}
	var newest *serverlessapi.Worker
	for i := range page.Data {
		wk := &page.Data[i]
		if string(wk.Status) != workerStatusUnhealthy && workerReason(wk) != reasonVolumeDiskShort {
			continue
		}
		if newest == nil || wk.CreatedAt.After(newest.CreatedAt) {
			newest = wk
		}
	}
	if newest == nil {
		w.last = nil
		return workerTrouble{}, false
	}
	t := workerTrouble{id: newest.Id.String(), status: string(newest.Status), reason: workerReason(newest)}
	if w.last != nil && *w.last == t {
		return t, false
	}
	w.last = &t
	return t, true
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
