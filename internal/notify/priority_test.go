package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var allPriorities = []Priority{PriorityLow, PriorityNormal, PriorityHigh, PriorityUrgent}

func TestPriorityOnPushover(t *testing.T) {
	type fields struct{ priority, retry, expire, title string }
	var got fields
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got = fields{r.Form.Get("priority"), r.Form.Get("retry"), r.Form.Get("expire"), r.Form.Get("title")}
		_, _ = io.WriteString(w, `{"status":1}`)
	}))
	defer srv.Close()
	for prio, want := range map[Priority]fields{
		PriorityLow:    {"-1", "", "", "T"},
		PriorityNormal: {"", "", "", "T"},
		PriorityHigh:   {"1", "", "", "T"},
		PriorityUrgent: {"2", "120", "3600", "T"},
	} {
		p := Pushover{Token: "tok", UserKey: "usr", URL: srv.URL}
		if err := p.Notify(context.Background(), Notification{Title: "T", Message: "M", Priority: prio}); err != nil {
			t.Fatalf("%s: %v", prio, err)
		}
		if got != want {
			t.Errorf("%s: sent %+v, want %+v", prio, got, want)
		}
	}
}

func TestPriorityOnNtfy(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"id":"x"}`)
	}))
	defer srv.Close()
	for prio, want := range map[Priority]any{
		PriorityLow: 2.0, PriorityNormal: nil, PriorityHigh: 4.0, PriorityUrgent: 5.0,
	} {
		if err := (Ntfy{Server: srv.URL, Topic: "dq"}).Notify(context.Background(), Notification{Title: "T", Message: "M", Priority: prio}); err != nil {
			t.Fatalf("%s: %v", prio, err)
		}
		if body["priority"] != want || body["title"] != "T" {
			t.Errorf("%s: sent %v, want priority %v and the title unmarked", prio, body, want)
		}
	}
}

// A template that places {{prio}} gets the level and the plain title. One that
// does not (a Slack text) still shows a raised priority, as a mark.
func TestPriorityOnAWebhook(t *testing.T) {
	cases := []struct {
		prio                 Priority
		def, custom, spelled string
	}{
		{PriorityLow, "low", "T: M", "low T"},
		{PriorityNormal, "normal", "T: M", "normal T"},
		{PriorityHigh, "high", "❗ T: M", "high T"},
		{PriorityUrgent, "urgent", "🚨 T: M", "urgent T"},
	}
	for _, c := range cases {
		n := Notification{Title: "T", Message: "M", Priority: c.prio}
		var def map[string]string
		if err := json.Unmarshal([]byte(RenderWebhookBody("", n)), &def); err != nil {
			t.Fatalf("%s: default body: %v", c.prio, err)
		}
		if def["prio"] != c.def || def["title"] != "T" {
			t.Errorf("%s: default body = %v", c.prio, def)
		}
		if got := RenderWebhookBody(`{{title}}: {{message}}`, n); got != c.custom {
			t.Errorf("%s: without {{prio}} = %q, want %q", c.prio, got, c.custom)
		}
		if got := RenderWebhookBody(`{{ prio }} {{title}}`, n); got != c.spelled {
			t.Errorf("%s: with {{prio}} = %q, want %q", c.prio, got, c.spelled)
		}
	}
	if err := ValidateWebhook("https://example.com/h", `{"text":"{{title}}","level":"{{prio}}"}`); err != nil {
		t.Errorf("{{prio}} must be a known placeholder: %v", err)
	}
}

func TestPriorityOnAWindowsToast(t *testing.T) {
	const suppress, urgent = "$toast.SuppressPopup = $true", "SetAttribute('scenario', 'urgent')"
	for _, prio := range allPriorities {
		r := &toastRunner{out: "ok 0"}
		n := Notification{Title: "T", Message: "M", Priority: prio}
		if err := (&Toast{Runner: r}).Notify(context.Background(), n); err != nil {
			t.Fatalf("%s: %v", prio, err)
		}
		script := decodeScript(t, r.calls[0])
		if strings.Contains(script, "%!") {
			t.Fatalf("%s: badly formatted script:\n%s", prio, script)
		}
		if got, want := strings.Contains(script, suppress), prio == PriorityLow; got != want {
			t.Errorf("%s: popup suppressed = %v, want %v", prio, got, want)
		}
		if got, want := strings.Contains(script, urgent), prio.elevated(); got != want {
			t.Errorf("%s: urgent scenario = %v, want %v", prio, got, want)
		}
		if p, _ := sentToast(t, r); p.Texts[0] != markedTitle(n) {
			t.Errorf("%s: title = %q, want %q", prio, p.Texts[0], markedTitle(n))
		}
	}
}

func TestPriorityOnTheOsascriptFallback(t *testing.T) {
	for prio, want := range map[Priority]string{
		PriorityLow: `title "T"`, PriorityNormal: `title "T"`, PriorityHigh: `title "❗ T"`, PriorityUrgent: `title "🚨 T"`,
	} {
		r := &recordRunner{}
		if err := (Mac{Runner: r}).Notify(context.Background(), Notification{Title: "T", Message: "M", Priority: prio}); err != nil {
			t.Fatalf("%s: %v", prio, err)
		}
		if !strings.HasSuffix(r.args[2], want) {
			t.Errorf("%s: script = %s, want it to end in %s", prio, r.args[2], want)
		}
	}
}
