// Command firststarts measures first-slot scheduling drift from the check runner's durable results.
package main

import (
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	checks "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	events "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/events/v1"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
)

type firstSlot struct {
	due   time.Time
	epoch uint64
	drift time.Duration
}

const checksPerRun = 10000

func readPairs(input io.Reader, apply func(string, string) error) error {
	reader := csv.NewReader(input)
	reader.FieldsPerRecord = 2
	for {
		fields, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if applyErr := apply(fields[0], fields[1]); applyErr != nil {
			return applyErr
		}
	}
}

func measure(seeds, results io.Reader, output io.Writer, expected int) error {
	slots := make(map[string]*firstSlot, expected)
	seedErr := readPairs(seeds, func(id, stamp string) error {
		due, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return err
		}
		if slots[id] != nil {
			return fmt.Errorf("duplicate seeded check %q", id)
		}
		slots[id] = &firstSlot{due: due}
		return nil
	})
	if seedErr != nil {
		return seedErr
	}
	if len(slots) != expected {
		return fmt.Errorf("seeded %d distinct checks, expected %d", len(slots), expected)
	}
	resultErr := readPairs(results, func(id, encoded string) error {
		s := slots[id]
		if s == nil {
			return fmt.Errorf("unexpected result for unseeded check %q", id)
		}
		payload, err := hex.DecodeString(encoded)
		if err != nil {
			return err
		}
		var env events.Envelope
		if decodeErr := proto.Unmarshal(payload, &env); decodeErr != nil {
			return decodeErr
		}
		var result checks.CheckResult
		if unpackErr := envelope.Unpack(&env, &result); unpackErr != nil {
			return unpackErr
		}
		if result.GetCheckId() != id || env.GetSubjectId() != id || result.GetScheduledAt().CheckValid() != nil || result.GetObservedAt().CheckValid() != nil || result.GetLeaseEpoch() == 0 {
			return errors.New("invalid identity, timestamps or fence in fixture result")
		}
		if !s.due.Equal(result.GetScheduledAt().AsTime()) || result.GetLeaseEpoch() <= s.epoch {
			return nil
		}
		duration := result.GetDurationMs()
		if math.IsNaN(duration) || math.IsInf(duration, 0) || duration < 0 || duration > 60_000 {
			return errors.New("invalid fixture probe duration")
		}
		// The runner records observed_at immediately after measuring the probe's elapsed time.
		start := result.GetObservedAt().AsTime().Add(-time.Duration(duration * float64(time.Millisecond)))
		s.epoch = result.GetLeaseEpoch()
		s.drift = max(0, start.Sub(s.due))
		return nil
	})
	if resultErr != nil {
		return resultErr
	}
	delays := make([]time.Duration, 0, len(slots))
	for _, slot := range slots {
		if slot.epoch != 0 {
			delays = append(delays, slot.drift)
		}
	}
	if len(delays) != len(slots) {
		return fmt.Errorf("only %d of %d distinct checks produced their initial scheduled result", len(delays), len(slots))
	}
	slices.Sort(delays)
	p95 := delays[(95*len(delays)+99)/100-1]
	if err := json.NewEncoder(output).Encode(map[string]any{"distinct_first_slots": len(delays), "p95_first_probe_start_seconds": p95.Seconds(), "maximum_first_probe_start_seconds": delays[len(delays)-1].Seconds()}); err != nil {
		return err
	}
	if p95 >= 5*time.Second {
		return fmt.Errorf("first-slot p95 %s exceeds the strict five-second gate", p95)
	}
	return nil
}

func run() error {
	if len(os.Args) != 2 {
		return errors.New("usage: firststarts SEEDED_CHECKS_CSV < RESULT_ENVELOPES_CSV")
	}
	f, err := os.Open(os.Args[1]) // #nosec G304 G703 -- this local CLI reads the seed manifest explicitly selected by its caller.
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return measure(f, os.Stdin, os.Stdout, checksPerRun)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
