package main

import (
	"flag"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/danielmaier42/claudeq/internal/notify"
	"github.com/danielmaier42/claudeq/internal/store"
)

// cmdNotify queues a notification for the daemon to send over the configured
// channels (macOS, Pushover). It is meant to be run by Claude from inside a
// task (see executor.notifySystemPrompt) but also works standalone. The daemon
// delivers it on its next tick, attributed to the calling task.
func cmdNotify(st *store.Store, args []string) error {
	fs := flag.NewFlagSet("notify", flag.ContinueOnError)
	title := fs.String("title", "", "notification title (required)")
	message := fs.String("message", "", "notification text (required)")
	link := fs.String("url", "", "optional http(s) link the notification opens")
	prio := fs.String("prio", "normal", "how urgent it is: low, normal, high or urgent")
	if err := fs.Parse(args); err != nil {
		return err
	}
	src := callingRun()
	now := time.Now()
	n, err := buildNotification(*title, *message, *link, *prio, src, now)
	if err != nil {
		return err
	}
	if err := st.QueueNotification(n); err != nil {
		return err
	}
	suffix := ""
	if n.Priority != "" {
		suffix = " (" + n.Priority + " priority)"
	}
	fmt.Printf("queued notification %q%s\n", n.Title, suffix)
	return nil
}

// buildNotification validates the caller's input and assembles the outbox
// record. Both title and message are required; the link, when given, must be
// an absolute http or https URL — that is what the channels can open. prio is
// a notify.Priority as the caller wrote it.
func buildNotification(title, message, link, prio string, src runSource, now time.Time) (store.Notification, error) {
	title = strings.TrimSpace(title)
	message = strings.TrimSpace(message)
	link = strings.TrimSpace(link)
	if title == "" {
		return store.Notification{}, fmt.Errorf("--title is required")
	}
	if message == "" {
		return store.Notification{}, fmt.Errorf("--message is required")
	}
	if link != "" {
		u, err := url.Parse(link)
		if err != nil {
			return store.Notification{}, fmt.Errorf("invalid --url: %w", err)
		}
		if !notify.IsWebURL(link) {
			return store.Notification{}, fmt.Errorf("invalid --url %q: want an absolute http or https URL", link)
		}
		// Re-serialize so a space or non-ASCII character in the path is
		// percent-encoded: the macOS side parses the link with NSURL, which
		// rejects the raw forms Go tolerates.
		link = u.String()
	}
	priority, err := notify.ParsePriority(prio)
	if err != nil {
		return store.Notification{}, fmt.Errorf("invalid --prio: %w", err)
	}
	return store.Notification{
		ID:       newID("n-", now),
		Title:    title,
		Message:  message,
		URL:      link,
		Priority: string(priority),
		TaskID:   src.taskID,
		TaskName: src.taskName,
		RunID:    src.runID,
		QueuedAt: now,
	}, nil
}
