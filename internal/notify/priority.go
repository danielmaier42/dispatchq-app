package notify

import (
	"fmt"
	"strings"
)

// Priority is how urgent a notification is. Every channel turns it into what
// it offers for the purpose; a channel without such a thing marks the title
// (see markedTitle). The zero value is PriorityNormal, so a notification that
// says nothing about its priority goes out as it always did.
type Priority string

const (
	// PriorityLow is delivered without a sound: it waits until someone looks.
	PriorityLow Priority = "low"
	// PriorityNormal is the channels' own default.
	PriorityNormal Priority = ""
	// PriorityHigh breaks through quiet hours where the channel can.
	PriorityHigh Priority = "high"
	// PriorityUrgent is the channel's loudest level. Pushover repeats it until
	// it is acknowledged.
	PriorityUrgent Priority = "urgent"
)

// ParsePriority reads a priority as someone writes it: low, normal, high or
// urgent, in any case. Empty is normal.
func ParsePriority(s string) (Priority, error) {
	switch p := Priority(strings.ToLower(strings.TrimSpace(s))); p {
	case PriorityLow, PriorityNormal, PriorityHigh, PriorityUrgent:
		return p, nil
	case "normal":
		return PriorityNormal, nil
	default:
		return PriorityNormal, fmt.Errorf("unknown priority %q: want low, normal, high or urgent", s)
	}
}

// String names the priority, "normal" included.
func (p Priority) String() string {
	if p == PriorityNormal {
		return "normal"
	}
	return string(p)
}

// elevated reports whether p asks for more attention than normal.
func (p Priority) elevated() bool { return p == PriorityHigh || p == PriorityUrgent }

// mark is what goes in front of the text of a high or urgent notification on a
// channel that may show it no differently otherwise.
func (p Priority) mark() string {
	switch p {
	case PriorityHigh:
		return "❗ "
	case PriorityUrgent:
		return "🚨 "
	default:
		return ""
	}
}

// markedTitle is n's title with its priority's mark.
func markedTitle(n Notification) string { return n.Priority.mark() + n.Title }
