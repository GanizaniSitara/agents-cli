package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

type renameJob struct {
	review   watchNameReview
	ctx      context.Context
	cancel   context.CancelFunc
	failed   bool
	eventErr error
}

type renameQueue struct {
	mu   sync.Mutex
	jobs map[string]*renameJob
}

var watcherRenames renameQueue
var renameSequence atomic.Uint64

func (q *renameQueue) status(s watchSample) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	j := q.jobs[watchNameKey(s)]
	if j == nil {
		return ""
	}
	if j.failed {
		return "Rename failed: " + j.review.Name
	}
	return "Rename queued: " + j.review.Name
}

func (q *renameQueue) enqueue(parent context.Context, exe string, r watchNameReview, finish func(context.Context, string, watchNameReview) error) {
	key := watchNameKey(r.Sample)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.jobs == nil {
		q.jobs = make(map[string]*renameJob)
	}
	old := q.jobs[key]
	ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
	r.PendingEvent = fmt.Sprintf("Local\\agents-cli-pending-%d-%d", os.Getpid(), renameSequence.Add(1))
	event, eventErr := windows.CreateEvent(nil, 1, 0, windows.StringToUTF16Ptr(r.PendingEvent))
	closeEvent := sync.OnceFunc(func() {
		if event != 0 {
			windows.CloseHandle(event)
		}
	})
	stop := context.AfterFunc(ctx, closeEvent)
	job := &renameJob{review: r, ctx: ctx, cancel: func() { stop(); closeEvent(); cancel() }, eventErr: eventErr}
	if old != nil && !old.failed {
		job.review.PreviousTitle = old.review.PreviousTitle
		old.cancel() // Revoke before publishing the replacement, even during staging.
	}
	q.jobs[key] = job
	if old != nil && !old.failed {
		return
	}
	go func() {
		for {
			err := job.eventErr
			if err == nil {
				err = finish(job.ctx, exe, job.review)
			}
			contextErr := job.ctx.Err() // Capture before our own cancel makes every job look cancelled.
			job.cancel()
			q.mu.Lock()
			next := q.jobs[key]
			if next == job {
				if err == nil {
					delete(q.jobs, key)
				} else {
					if job.review.Dir != "" && contextErr != nil && errors.Is(err, contextErr) {
						stage := fmt.Sprintf("target_pid=%d tool=%s requested=%q: %s", job.review.Sample.PID, job.review.Sample.Tool, job.review.Name, err)
						watchRuntimeEvent(job.review.Dir, "name-apply-timeout", stage, 0)
					}
					job.failed = true
				}
				q.mu.Unlock()
				return
			}
			if err == nil {
				next.review.PreviousTitle = job.review.Name
			}
			q.mu.Unlock()
			job = next
		}
	}()
}
