// Package domain defines the incident state machine independently of storage and transport.
package domain

import (
	"errors"
	"time"
)

// State is the current state of a correlated incident.
type State string

// States recorded on the incident timeline.
const (
	Triggered    State = "triggered"
	Acknowledged State = "acknowledged"
	Resolved     State = "resolved"
	Reopened     State = "reopened"
)

// Cursor carries the last accepted scheduled observation even when an incident has never opened.
type Cursor struct {
	State    State
	Revision int64
	Observed time.Time
}

// Observe folds a scheduled observation into the current cursor. Only effective transitions
// increment Revision. A subsequent delivery of the same scheduled check has no effect.
func (c Cursor) Observe(at time.Time, firing bool) Cursor {
	if !at.After(c.Observed) {
		return c
	}
	c.Observed = at
	switch {
	case firing && c.State == "":
		c.State = Triggered
	case firing && c.State == Resolved:
		c.State = Reopened
	case !firing && (c.State == Triggered || c.State == Reopened || c.State == Acknowledged):
		c.State = Resolved
	default:
		return c
	}
	c.Revision++
	return c
}

// ErrInactive means the requested manual transition has no active incident.
var ErrInactive = errors.New("incident is not active")

// ErrStaleRevision signals that the caller acted on an older incident lifecycle.
var ErrStaleRevision = errors.New("incident revision has changed")

// Acknowledge records operator ownership once without changing the observation watermark.
func (c Cursor) Acknowledge(expected int64) (Cursor, error) {
	replayedAcknowledgement := c.State == Acknowledged && c.Revision-1 == expected
	if expected < 1 || (c.Revision != expected && !replayedAcknowledgement) {
		return c, ErrStaleRevision
	}
	switch c.State {
	case Acknowledged:
		return c, nil
	case Triggered, Reopened:
		c.State = Acknowledged
		c.Revision++
		return c, nil
	default:
		return c, ErrInactive
	}
}

// Resolve closes an administratively retired condition without moving its scheduled-observation cursor.
func (c Cursor) Resolve() Cursor {
	if c.State == Triggered || c.State == Reopened || c.State == Acknowledged {
		c.State = Resolved
		c.Revision++
	}
	return c
}
