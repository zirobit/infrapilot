package grpc

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	checksv1 "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	"github.com/bytepharaoh/infrapilot/services/check-runner/internal/store"
)

// GetCheckLifecycle returns the authoritative current binding to the mTLS-authenticated incident engine.
func (s *Server) GetCheckLifecycle(ctx context.Context, req *checksv1.GetCheckLifecycleRequest) (*checksv1.GetCheckLifecycleResponse, error) {
	org, validOrg := parseUUID(req.GetOrganizationId())
	project, validProject := parseUUID(req.GetProjectId())
	check, validCheck := parseUUID(req.GetCheckId())
	if !validOrg || !validProject || !validCheck {
		return nil, status.Error(codes.InvalidArgument, "invalid check lifecycle scope")
	}
	row, err := s.store.Get(ctx, store.Scope{Organization: org, Project: project}, check)
	if errors.Is(err, pgx.ErrNoRows) {
		return &checksv1.GetCheckLifecycleResponse{}, nil
	}
	if err != nil {
		return nil, s.errorStatus(ctx, err)
	}
	return &checksv1.GetCheckLifecycleResponse{State: &checksv1.CheckLifecycle{
		ProjectId: project.String(), ResourceId: row.ResourceID.String(), CheckId: check.String(),
		BindingVersion: uint64(row.BindingVersion), Active: row.Enabled, // #nosec G115 -- positive database constraint.
	}}, nil
}
