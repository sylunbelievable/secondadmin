package queue

import (
	"context"
	"testing"
)

func TestScheduleGuard(t *testing.T) {
	h := map[string]string{HeaderScheduleTTL: "5m", HeaderSchedule: "@every 1h"}
	env := Envelope{Subject: "jobs.ready.a", Headers: h}
	for _, target := range []string{"", "events.foo", "jobs.ready.", "jobs.ready.>"} {
		h[HeaderScheduleTarget] = target
		if _, err := prepare(context.Background(), env); err == nil {
			t.Fatal(target)
		}
	}
	h[HeaderScheduleTarget] = "jobs.ready.a"
	e, err := prepare(context.Background(), env)
	must(t, err)
	if e.Headers[HeaderScheduleTTL] != "never" || h[HeaderScheduleTTL] != "5m" {
		t.Fatal(e.Headers)
	}
}
