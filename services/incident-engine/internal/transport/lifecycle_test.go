package transport

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	checks "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
)

func TestCheckLifecyclePurgeMarkers(t *testing.T) {
	org, check := uuid.New(), uuid.New()
	for _, tc := range []struct {
		name                                         string
		active, deleted, tombstone, duplicate, valid bool
	}{
		{name: "live", active: true, valid: true},
		{name: "legacy disabled", valid: true},
		{name: "terminal", deleted: true, valid: true},
		{name: "compacted deletion", deleted: true, tombstone: true, valid: true},
		{name: "disable cannot tombstone", tombstone: true},
		{name: "active deletion", active: true, deleted: true},
		{name: "duplicate tombstone header", deleted: true, tombstone: true, duplicate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := envelope.New(t.Context(), envelope.Params{Type: "checks.lifecycle.changed", Producer: "check-runner", SubjectID: check.String(), OrganizationID: org.String(), SchemaVersion: 1, Payload: &checks.CheckLifecycle{CheckId: check.String(), ProjectId: uuid.NewString(), ResourceId: uuid.NewString(), BindingVersion: 4, Active: tc.active, Deleted: tc.deleted}})
			require.NoError(t, err)
			raw, err := proto.Marshal(e)
			require.NoError(t, err)
			rec := &kgo.Record{Topic: "checks.lifecycle.v1", Key: []byte(org.String() + "/" + check.String()), Value: raw}
			if tc.tombstone {
				rec.Value = nil
				rec.Headers = []kgo.RecordHeader{{Key: "infrapilot-envelope", Value: raw}}
				if tc.duplicate {
					rec.Headers = append(rec.Headers, rec.Headers[0])
				}
			}
			_, change, err := checkLifecycle(rec)
			if !tc.valid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.deleted, change.Deleted)
			require.EqualValues(t, 4, change.Version)
		})
	}
}
