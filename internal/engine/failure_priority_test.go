package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/danielmaier42/claudeq/internal/clock"
	"github.com/danielmaier42/claudeq/internal/notify"
	"github.com/danielmaier42/claudeq/internal/store"
)

// pushoverServer records the priority field of every message it accepts.
type pushoverServer struct {
	mu         sync.Mutex
	titles     []string
	priorities []string
}

func (p *pushoverServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p.mu.Lock()
		p.titles = append(p.titles, r.Form.Get("title"))
		p.priorities = append(p.priorities, r.Form.Get("priority"))
		p.mu.Unlock()
		_, _ = io.WriteString(w, `{"status":1,"request":"req"}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (p *pushoverServer) received() ([]string, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.titles...), append([]string(nil), p.priorities...)
}

// pushoverOnly is a fan-out with one real Pushover channel.
type pushoverOnly struct{ p notify.Pushover }

func (pushoverOnly) Notify(context.Context, notify.Notification) error {
	return errors.New("the engine delivers per channel")
}

func (c pushoverOnly) Channels() ([]notify.Channel, error) {
	return []notify.Channel{{Name: "pushover", Remote: true, Notifier: c.p}}, nil
}

// A failing job, its login problems and its streak reminders reach the
// phone at normal priority: Pushover gets no priority field, so the message
// keeps to the user's quiet hours like every other DispatchQ push.
func TestJobFailuresReachPushoverAtNormalPriority(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 11, 30, 8, 0, 0, 0, time.Local))
	r := &outcomes{}
	e, st := newTestEngine(t, r, fc)
	srv := &pushoverServer{}
	e.SetNotifier(pushoverOnly{notify.Pushover{Token: "tok", UserKey: "usr", URL: srv.start(t).URL}})
	e.deliveryLog, e.deliveryErrLog = &bytes.Buffer{}, &bytes.Buffer{}
	saveTasks(t, st, watchTask())

	r.push(store.StatusFailed)
	runNow(t, e, "watch")
	fc.Advance(FailureReminderAfter)
	r.push(store.StatusAuthError)
	runNow(t, e, "watch")

	titles, priorities := srv.received()
	if len(titles) != 2 {
		t.Fatalf("pushover received %q, want the failure and the reminder", titles)
	}
	for i, p := range priorities {
		if p != "" {
			t.Fatalf("push %q went out with priority %q, want normal", titles[i], p)
		}
	}
}

// A failure push queued by an older daemon at high priority goes out at
// normal priority when it is retried.
func TestQueuedHighPriorityFailureIsRetriedAtNormalPriority(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 11, 30, 3, 15, 0, 0, time.UTC))
	e, st := newTestEngine(t, &stub{}, fc)
	srv := &pushoverServer{}
	e.SetNotifier(pushoverOnly{notify.Pushover{Token: "tok", UserKey: "usr", URL: srv.start(t).URL}})
	e.deliveryLog, e.deliveryErrLog = &bytes.Buffer{}, &bytes.Buffer{}

	legacy := json.RawMessage(`{"title":"DispatchQ ✗ watch failed","message":"Task failed.\nRun run-1","kind":"failure","task_id":"watch","priority":1}`)
	if err := st.UpdatePendingDeliveries(func(list *[]store.PendingDelivery) error {
		*list = append(*list, store.PendingDelivery{ID: "n1-pushover", Channel: "pushover", Notification: legacy, Created: fc.Now(), Attempts: 1, NextTry: fc.Now()})
		return nil
	}); err != nil {
		t.Fatalf("queue legacy delivery: %v", err)
	}
	fc.Advance(time.Minute)
	e.retryDeliveries(false)

	titles, priorities := srv.received()
	if len(titles) != 1 || titles[0] != "DispatchQ ✗ watch failed" || priorities[0] != "" {
		t.Fatalf("pushover received %q with priorities %q, want the failure at normal priority", titles, priorities)
	}
	if list := pending(t, st); len(list) != 0 {
		t.Fatalf("outbox = %+v", list)
	}
}
