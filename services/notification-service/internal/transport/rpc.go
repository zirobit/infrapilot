// Package transport implements the authorized channel and routing configuration API.
package transport

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cp "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"
	api "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/notifications/v1"
	"github.com/bytepharaoh/infrapilot/pkg/grpcmeta"
	"github.com/bytepharaoh/infrapilot/pkg/postgres"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/delivery"
)

// Server serves project-scoped requests from authorized gateway peers.
type Server struct {
	api.UnimplementedNotificationServiceServer
	DB *postgres.Pool
	CP cp.AuthorizationServiceClient
}

// PutChannel atomically saves a channel and its routing states.
func (s *Server) PutChannel(ctx context.Context, r *api.PutChannelRequest) (*api.PutChannelResponse, error) {
	org, proj, _, err := grpcmeta.AuthorizeProject(ctx, s.CP, r.GetOrganizationId(), r.GetProjectId(), cp.Permission_PERMISSION_NOTIFICATION_MANAGE)
	if err != nil {
		return nil, err
	}
	ch := r.GetChannel()
	id, err := uuid.Parse(ch.GetId())
	if err != nil || id == uuid.Nil || !delivery.ValidDestination(ch.GetKind(), ch.GetDestination()) || len(ch.GetStates()) > 4 {
		return nil, status.Error(codes.InvalidArgument, "invalid channel")
	}
	seen := map[string]bool{}
	for _, state := range ch.GetStates() {
		switch state {
		case "triggered", "resolved", "acknowledged", "reopened":
		default:
			return nil, status.Error(codes.InvalidArgument, "invalid incident state")
		}
		if seen[state] {
			return nil, status.Error(codes.InvalidArgument, "duplicate state")
		}
		seen[state] = true
	}
	err = s.DB.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		// Lock the project before enforcing the 16-channel delivery fanout bound.
		if _, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, org.String()+"/"+proj.String()); e != nil {
			return e
		}
		var count int
		if e := tx.QueryRow(ctx, `SELECT count(*) FROM channels WHERE organization_id=$1 AND project_id=$2 AND id<>$3`, org, proj, id).Scan(&count); e != nil {
			return e
		}
		if count >= 16 {
			return status.Error(codes.ResourceExhausted, "project channel limit reached")
		}
		if _, e := tx.Exec(ctx, `INSERT INTO channels(organization_id,project_id,id,kind,destination,enabled) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(organization_id,project_id,id) DO UPDATE SET kind=excluded.kind,destination=excluded.destination,enabled=excluded.enabled`, org, proj, id, ch.GetKind(), ch.GetDestination(), ch.GetEnabled()); e != nil {
			return e
		}
		if _, e := tx.Exec(ctx, `DELETE FROM routes WHERE organization_id=$1 AND project_id=$2 AND channel_id=$3`, org, proj, id); e != nil {
			return e
		}
		_, e := tx.Exec(ctx, `INSERT INTO routes(organization_id,project_id,channel_id,state) SELECT $1,$2,$3,unnest($4::text[])`, org, proj, id, ch.GetStates())
		return e
	})
	if err != nil {
		if status.Code(err) == codes.ResourceExhausted {
			return nil, err
		}
		return nil, status.Error(codes.Unavailable, "channel storage unavailable")
	}
	return &api.PutChannelResponse{}, nil
}

// ListChannels returns channels configured for a project.
func (s *Server) ListChannels(ctx context.Context, r *api.ListChannelsRequest) (*api.ListChannelsResponse, error) {
	org, proj, _, err := grpcmeta.AuthorizeProject(ctx, s.CP, r.GetOrganizationId(), r.GetProjectId(), cp.Permission_PERMISSION_NOTIFICATION_MANAGE)
	if err != nil {
		return nil, err
	}
	answer := &api.ListChannelsResponse{}
	err = s.DB.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		rows, e := tx.Query(ctx, `SELECT c.id,c.kind,c.destination,c.enabled,ARRAY(SELECT state FROM routes r WHERE r.organization_id=c.organization_id AND r.project_id=c.project_id AND r.channel_id=c.id ORDER BY state) FROM channels c WHERE c.organization_id=$1 AND c.project_id=$2 ORDER BY c.id LIMIT 16`, org, proj)
		if e != nil {
			return e
		}
		answer.Channels, e = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*api.Channel, error) {
			ch := &api.Channel{}
			scanErr := row.Scan(&ch.Id, &ch.Kind, &ch.Destination, &ch.Enabled, &ch.States)
			return ch, scanErr
		})
		return e
	}, postgres.ReadOnly())
	if err != nil {
		return nil, status.Error(codes.Unavailable, "channel storage unavailable")
	}
	return answer, nil
}
