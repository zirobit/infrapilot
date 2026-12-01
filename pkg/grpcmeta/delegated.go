package grpcmeta

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	cp "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"
)

// AuthorizeProject forwards only the authenticated principal to the authoritative permission RPC.
// The server must allow-list the calling peer before accepting its metadata.
func AuthorizeProject(ctx context.Context, client cp.AuthorizationServiceClient, org, project string, perm cp.Permission) (uuid.UUID, uuid.UUID, string, error) {
	o, err := uuid.Parse(org)
	p, errP := uuid.Parse(project)
	if err != nil || errP != nil || o == uuid.Nil || p == uuid.Nil || o.String() != org || p.String() != project {
		return uuid.Nil, uuid.Nil, "", status.Error(codes.InvalidArgument, "invalid project scope")
	}
	md, _ := metadata.FromIncomingContext(ctx)
	raw := md.Get(Principal)
	if len(raw) != 1 || len(raw[0]) > 4096 {
		return uuid.Nil, uuid.Nil, "", status.Error(codes.Unauthenticated, "missing principal")
	}
	var actor cp.Principal
	if proto.Unmarshal([]byte(raw[0]), &actor) != nil {
		return uuid.Nil, uuid.Nil, "", status.Error(codes.Unauthenticated, "invalid principal")
	}
	var key string
	switch actor.GetKind() {
	case cp.PrincipalKind_PRINCIPAL_KIND_USER:
		if actor.GetSubject() == "" || len(actor.GetSubject()) > 255 {
			return uuid.Nil, uuid.Nil, "", status.Error(codes.Unauthenticated, "invalid user")
		}
		key = "user/" + actor.GetSubject()
	case cp.PrincipalKind_PRINCIPAL_KIND_API_KEY:
		id, e := uuid.Parse(actor.GetApiKeyId())
		if e != nil || id == uuid.Nil {
			return uuid.Nil, uuid.Nil, "", status.Error(codes.Unauthenticated, "invalid key")
		}
		key = "key/" + id.String()
	default:
		return uuid.Nil, uuid.Nil, "", status.Error(codes.Unauthenticated, "invalid principal")
	}
	forward := metadata.NewOutgoingContext(ctx, metadata.Pairs(Principal, raw[0]))
	decision, err := client.CheckPermission(forward, &cp.CheckPermissionRequest{OrganizationId: org, ProjectId: project, Permission: perm})
	if err != nil {
		return uuid.Nil, uuid.Nil, "", err
	}
	if !decision.GetAllowed() {
		return uuid.Nil, uuid.Nil, "", status.Error(codes.PermissionDenied, "project permission required")
	}
	return o, p, key, nil
}
