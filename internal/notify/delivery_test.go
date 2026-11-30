package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// legacyFailure is a failure push as an outbox kept it before failures went
// out at normal priority.
const legacyFailure = `{"title":"t","message":"m","kind":"failure","priority":1}`

func decodeLegacyFailure(t *testing.T) Notification {
	t.Helper()
	var n Notification
	if err := json.Unmarshal([]byte(legacyFailure), &n); err != nil {
		t.Fatalf("decode legacy outbox entry: %v", err)
	}
	return n
}

func TestPushoverSendsFailuresAtNormalPriorityAndReturnsTheRequestID(t *testing.T) {
	var priorities []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		priorities = append(priorities, r.Form.Get("priority"))
		_, _ = io.WriteString(w, `{"status":1,"request":"5042853c-402d-4a18-abcb-168734a801de"}`)
	}))
	defer srv.Close()
	p := Pushover{Token: "tok", UserKey: "usr", URL: srv.URL}

	receipt, err := p.Deliver(context.Background(), decodeLegacyFailure(t))
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if receipt != "5042853c-402d-4a18-abcb-168734a801de" {
		t.Fatalf("receipt = %q", receipt)
	}
	if len(priorities) != 1 || priorities[0] != "" {
		t.Fatalf("priorities = %q, want none (normal)", priorities)
	}
}

func TestNtfySendsFailuresAtNormalPriorityAndReturnsTheMessageID(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		_, _ = io.WriteString(w, `{"id":"sPs71M8A2T","event":"message"}`)
	}))
	defer srv.Close()
	n := Ntfy{Server: srv.URL, Topic: "dispatchq"}

	receipt, err := n.Deliver(context.Background(), decodeLegacyFailure(t))
	if err != nil || receipt != "sPs71M8A2T" {
		t.Fatalf("Deliver = %q, %v", receipt, err)
	}
	if len(bodies) != 1 {
		t.Fatalf("ntfy received %d messages, want 1", len(bodies))
	}
	if p, ok := bodies[0]["priority"]; ok {
		t.Fatalf("ntfy priority = %v, want the default (absent)", p)
	}
}

func TestPermanentOnlyForRefusalsOnOurSide(t *testing.T) {
	cases := []struct {
		code int
		want bool
	}{
		{http.StatusBadRequest, true},
		{http.StatusUnauthorized, true},
		{http.StatusRequestTimeout, false},
		{http.StatusTooManyRequests, false},
		{http.StatusInternalServerError, false},
		{http.StatusBadGateway, false},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.code)
		}))
		_, err := post(context.Background(), nil, "pushover", srv.URL, "text/plain", "", nil)
		srv.Close()
		if got := Permanent(err); got != c.want {
			t.Errorf("status %d: Permanent = %v, want %v (err %v)", c.code, got, c.want, err)
		}
	}
	if Permanent(errors.New("dial tcp: lookup api.pushover.net: no such host")) {
		t.Error("a network error counts as permanent")
	}
	if !Permanent(fmt.Errorf("notify: %w", &StatusError{Channel: "ntfy", Code: 404})) {
		t.Error("a wrapped refusal is not recognised")
	}
}

// plainNotifier reports nothing but success or failure.
type plainNotifier struct{ err error }

func (p plainNotifier) Notify(context.Context, Notification) error { return p.err }

func TestDeliverFallsBackToNotify(t *testing.T) {
	boom := errors.New("boom")
	if receipt, err := Deliver(context.Background(), plainNotifier{err: boom}, Notification{}); receipt != "" || !errors.Is(err, boom) {
		t.Fatalf("Deliver = %q, %v", receipt, err)
	}
}

// For a Slack or Discord webhook the URL is the secret; a failed request must
// not quote it into the daemon log or the outbox.
func TestFailedRequestDoesNotQuoteTheURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	addr := srv.URL
	srv.Close() // nothing listens any more
	w := Webhook{URL: addr + "/services/T000/B000/s3cr3tT0ken"}
	_, err := w.Deliver(context.Background(), Notification{Title: "t"})
	if err == nil {
		t.Fatal("delivered to a closed port")
	}
	if strings.Contains(err.Error(), "s3cr3tT0ken") || strings.Contains(err.Error(), "/services/") {
		t.Fatalf("error quotes the URL: %v", err)
	}
	if !strings.Contains(err.Error(), strings.TrimPrefix(addr, "http://")) {
		t.Fatalf("error does not name the host: %v", err)
	}
}

func TestUnparseableEndpointDoesNotQuoteTheURL(t *testing.T) {
	_, err := post(context.Background(), nil, "webhook", "https://discord.com/api/webhooks/123/s3cr3t\n", "application/json", "{}", nil)
	if err == nil || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "webhooks") {
		t.Fatalf("err = %v, want a reason without the URL", err)
	}
}
