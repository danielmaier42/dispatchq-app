package main

import (
	"testing"
	"time"
)

func TestQueueWorkflowFlags(t *testing.T) {
	o, err := parseQueueOpts([]string{"--prompt", "assign a reviewer", "--dir", "/r", "--max-attempts", "3"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := buildQueuedTask("", "q-1", o, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !got.Recoverable || got.MaxAttempts != 3 {
		t.Fatalf("--max-attempts 3: recoverable=%v attempts=%d, want a recoverable step with 3", got.Recoverable, got.MaxAttempts)
	}

	o, err = parseQueueOpts([]string{"--prompt", "review", "--after-success", "q-1"})
	if err != nil {
		t.Fatal(err)
	}
	// A follow-up of a step is not a step itself: nothing is inherited.
	parent := `{"id":"q-1","name":"assign","prompt":"p","working_dir":"/r","trigger":"asap","permissions":"default","recoverable":true,"max_attempts":3,"on_incident":"x"}`
	got, err = buildQueuedTask(parent, "q-2", o, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got.AfterSuccess != "q-1" || got.Recoverable || got.MaxAttempts != 0 || got.OnIncident != "" {
		t.Fatalf("queued %+v, want only --after-success q-1", got)
	}

	o, err = parseQueueOpts([]string{"--prompt", "x", "--dir", "/r", "--after-success", "a", "--on-incident", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := buildQueuedTask("", "q-3", o, time.Now()); err == nil {
		t.Fatal("a job both after a success and handling incidents was accepted")
	}
}

func TestStepIDBeforeOrAfterFlags(t *testing.T) {
	for _, args := range [][]string{{"assign", "--note", "bob"}, {"--note", "bob", "assign"}} {
		if err := run(append([]string{"step", "resume"}, args...)); err == nil {
			t.Fatalf("resume %v of an unknown task succeeded", args)
		}
	}
	if err := run([]string{"step", "resume"}); err == nil {
		t.Fatal("resume without an id succeeded")
	}
}
