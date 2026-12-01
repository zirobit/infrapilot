package app

import (
	"context"
	"log/slog"
	"time"

	cpv1 "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"
	"github.com/bytepharaoh/infrapilot/services/check-runner/internal/store"
	"github.com/bytepharaoh/infrapilot/services/check-runner/internal/store/db"
)

// Absence from a compacted replay alone never proves permanent deletion. Verify missing scopes
// with the inventory owner so a delayed first projection or a recoverable soft delete survives.
func reconcileResources(ctx context.Context, checks *store.Store, inventory cpv1.ResourceLifecycleServiceClient, logger *slog.Logger) error {
	var after db.MissingResourceScopesParams

	for ctx.Err() == nil {
		query, cancel := context.WithTimeout(ctx, 3*time.Second)
		rows, err := checks.MissingResources(query, after)
		cancel()
		if err != nil {
			logger.WarnContext(ctx, "list unprojected check resources", slog.Any("error", err))
		}
		for _, row := range rows {
			work, finish := context.WithTimeout(ctx, 3*time.Second)
			state, verifyErr := inventory.GetResourceLifecycle(work, &cpv1.GetResourceLifecycleRequest{
				OrganizationId: row.OrganizationID.String(), ProjectId: row.ProjectID.String(), ResourceId: row.ResourceID.String(),
			})
			if verifyErr == nil && state.GetStatus() == cpv1.ResourceStateStatus_RESOURCE_STATE_STATUS_PURGED {
				verifyErr = checks.PurgeResource(work, row)
			}
			finish()
			if verifyErr != nil && ctx.Err() == nil {
				logger.WarnContext(ctx, "verify unprojected check resource", slog.Any("error", verifyErr))
			}
			after = db.MissingResourceScopesParams{AfterOrg: row.OrganizationID, AfterProject: row.ProjectID, AfterResource: row.ResourceID}
		}
		delay := 5 * time.Second
		if len(rows) == 0 && err == nil {
			delay = 15 * time.Minute
			after = db.MissingResourceScopesParams{}
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
	return nil
}
