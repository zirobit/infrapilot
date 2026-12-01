package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	checks "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
)

func TestFirstSlotsExcludeRepeatStarts(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Microsecond)
	var seeds, results bytes.Buffer
	emit := func(id string, due time.Time, drift time.Duration) {
		t.Helper()
		env, err := envelope.New(t.Context(), envelope.Params{Type: "checks.result.observed", Producer: "check-runner",
			SchemaVersion: 1, SubjectID: id, Payload: &checks.CheckResult{CheckId: id, LeaseEpoch: 1,
				ScheduledAt: timestamppb.New(due), ObservedAt: timestamppb.New(due.Add(drift + time.Second)), DurationMs: 1000}})
		require.NoError(t, err)
		body, err := proto.Marshal(env)
		require.NoError(t, err)
		fmt.Fprintf(&results, "%s,%s\n", id, hex.EncodeToString(body))
	}
	const population = 20
	for i := range population {
		id := uuid.NewString()
		fmt.Fprintf(&seeds, "%s,%s\n", id, at.Format(time.RFC3339Nano))
		emit(id, at.Add(30*time.Second), time.Millisecond)
		switch i {
		case 18:
			emit(id, at, 5*time.Second)
		case 19:
			// A repeat for this check exists, while its initial slot is still missing.
			e := measure(bytes.NewReader(seeds.Bytes()), bytes.NewReader(results.Bytes()), io.Discard, population)
			require.ErrorContains(t, e, "only 19 of 20")
			emit(id, at, 6*time.Second)
		default:
			emit(id, at, 4*time.Second)
		}
	}
	var report bytes.Buffer
	e := measure(&seeds, &results, &report, population)
	require.ErrorContains(t, e, "five-second gate")
	require.Contains(t, report.String(), `"p95_first_probe_start_seconds":5`)
}
