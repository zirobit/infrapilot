package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/domain"
)

func TestF10RecoveryAndRecurrence(t *testing.T) {
	var c domain.Cursor
	for i, step := range []struct {
		firing   bool
		want     domain.State
		revision int64
	}{
		{false, "", 0}, {true, domain.Triggered, 1}, {true, domain.Triggered, 1}, {false, domain.Resolved, 3}, {true, domain.Reopened, 4},
	} {
		c = c.Observe(time.Unix(int64(i), 0), step.firing)
		if c.State != step.want || c.Revision != step.revision {
			t.Fatalf("step %d: %+v", i, c)
		}
		if i == 2 {
			var err error
			c, err = c.Acknowledge(1)
			if err != nil || c.State != domain.Acknowledged {
				t.Fatalf("ack: %+v %v", c, err)
			}
			again, err := c.Acknowledge(1)
			if err != nil || again != c {
				t.Fatal("duplicate acknowledgment changed state")
			}
		}
	}
}

func TestF10LateAcknowledgmentAfterReopen(t *testing.T) {
	c := domain.Cursor{State: domain.Reopened, Revision: 4}
	after, err := c.Acknowledge(1)
	if !errors.Is(err, domain.ErrStaleRevision) || c != after {
		t.Fatal("old acknowledgment changed a new recurrence")
	}
}

// FuzzF10ObservationOrder compares every prefix with an independent model of the most recent signal.
func FuzzF10ObservationOrder(f *testing.F) {
	f.Add([]byte{0, 3, 2, 1, 1, 5, 8, 7})
	f.Fuzz(func(t *testing.T, events []byte) {
		var c domain.Cursor
		latest := -1
		active := false
		for _, event := range events {
			slot, firing := int(event>>1), event&1 == 1
			at := time.Unix(int64(slot), 0)
			before := c
			c = c.Observe(at, firing)
			if slot <= latest && c != before {
				t.Fatal("stale observation mutated cursor")
			}
			if slot > latest {
				latest = slot
				active = firing
			}
			if (c.State == domain.Triggered || c.State == domain.Reopened) != active {
				t.Fatal("incident inconsistent with latest observation")
			}
			if c.Observe(at, firing) != c || (before.State == c.State) != (before.Revision == c.Revision) {
				t.Fatal("revision or idempotency invariant violated")
			}
		}
	})
}

// BenchmarkObservationFold measures the per-check state decision across failures and recoveries.
func BenchmarkObservationFold(b *testing.B) {
	var cursor domain.Cursor
	at := time.Unix(1, 0)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		at = at.Add(time.Second)
		cursor = cursor.Observe(at, i%4 != 0)
	}
	if cursor.Observed != at {
		b.Fatal("observation was lost")
	}
}
