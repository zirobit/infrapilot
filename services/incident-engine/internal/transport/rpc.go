package transport

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cp "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"
	api "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/incidents/v1"
	"github.com/bytepharaoh/infrapilot/pkg/grpcmeta"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/domain"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/store"
)

// Server serves project-scoped requests from authorized gateway peers.
type Server struct {
	api.UnimplementedIncidentServiceServer
	DB store.Store
	CP cp.AuthorizationServiceClient
}

func repoError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return status.Error(codes.NotFound, "incident or rule not found")
	case errors.Is(err, domain.ErrStaleRevision):
		return status.Error(codes.FailedPrecondition, "incident revision has changed")
	case errors.Is(err, domain.ErrInactive):
		return status.Error(codes.FailedPrecondition, "incident is not active")
	default:
		return status.Error(codes.Unavailable, "incident storage unavailable")
	}
}

// ListIncidents lists a bounded page of incidents in a project.
func (s *Server) ListIncidents(ctx context.Context, r *api.ListIncidentsRequest) (*api.ListIncidentsResponse, error) {
	org, proj, _, err := grpcmeta.AuthorizeProject(ctx, s.CP, r.GetOrganizationId(), r.GetProjectId(), cp.Permission_PERMISSION_INCIDENT_READ)
	if err != nil {
		return nil, err
	}
	var after uuid.UUID
	if r.GetAfterIncidentId() != "" {
		after, err = uuid.Parse(r.GetAfterIncidentId())
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "invalid cursor")
		}
	}
	entries, err := s.DB.Page(ctx, org, proj, uuid.Nil, after, 0)
	if err != nil {
		return nil, repoError(err)
	}
	return &api.ListIncidentsResponse{Incidents: entries}, nil
}

// GetTimeline reads incident transitions in revision order.
func (s *Server) GetTimeline(ctx context.Context, r *api.GetTimelineRequest) (*api.GetTimelineResponse, error) {
	org, proj, _, err := grpcmeta.AuthorizeProject(ctx, s.CP, r.GetOrganizationId(), r.GetProjectId(), cp.Permission_PERMISSION_INCIDENT_READ)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(r.GetIncidentId())
	if err != nil || id == uuid.Nil || r.GetAfterRevision() > 1<<63-1 {
		return nil, status.Error(codes.InvalidArgument, "invalid incident or revision")
	}
	// #nosec G115 -- after_revision was checked against MaxInt64 above.
	entries, err := s.DB.Page(ctx, org, proj, id, uuid.Nil, int64(r.GetAfterRevision()))
	if err != nil {
		return nil, repoError(err)
	}
	return &api.GetTimelineResponse{Transitions: entries}, nil
}

// Acknowledge acknowledges an active incident on behalf of the caller.
func (s *Server) Acknowledge(ctx context.Context, r *api.AcknowledgeRequest) (*api.AcknowledgeResponse, error) {
	org, proj, actor, err := grpcmeta.AuthorizeProject(ctx, s.CP, r.GetOrganizationId(), r.GetProjectId(), cp.Permission_PERMISSION_INCIDENT_ACKNOWLEDGE)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(r.GetIncidentId())
	if err != nil || id == uuid.Nil {
		return nil, status.Error(codes.InvalidArgument, "invalid incident ID")
	}
	if r.GetExpectedRevision() < 1 {
		return nil, status.Error(codes.InvalidArgument, "positive revision required")
	}
	if err = s.DB.Acknowledge(ctx, org, proj, id, actor, r.GetExpectedRevision()); err != nil {
		return nil, repoError(err)
	}
	return &api.AcknowledgeResponse{}, nil
}

// SetRule updates an existing alert rule.
func (s *Server) SetRule(ctx context.Context, r *api.SetRuleRequest) (*api.SetRuleResponse, error) {
	org, proj, actor, err := grpcmeta.AuthorizeProject(ctx, s.CP, r.GetOrganizationId(), r.GetProjectId(), cp.Permission_PERMISSION_ALERT_RULE_WRITE)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(r.GetRuleId())
	if err != nil || id == uuid.Nil {
		return nil, status.Error(codes.InvalidArgument, "invalid rule ID")
	}
	if err = s.DB.SetRule(ctx, org, proj, id, r.GetEnabled(), actor); err != nil {
		return nil, repoError(err)
	}
	return &api.SetRuleResponse{}, nil
}
