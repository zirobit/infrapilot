package http

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	inc "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/incidents/v1"
	notify "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/notifications/v1"
	"github.com/bytepharaoh/infrapilot/services/api-gateway/internal/transport/http/api"
)

func incidentPage(entries []*inc.IncidentTransition) api.IncidentList {
	items := make([]api.IncidentEntry, 0, len(entries))
	for _, e := range entries {
		items = append(items, api.IncidentEntry{IncidentId: id(e.GetIncidentId()), ResourceId: id(e.GetResourceId()), ProjectId: id(e.GetProjectId()), CheckId: id(e.GetCheckId()), RuleId: id(e.GetRuleId()), State: e.GetState(), Revision: int64(e.GetRevision()), ChangedAt: e.GetChangedAt().AsTime()}) // #nosec G115 -- revisions originate in a positive PostgreSQL bigint.
	}
	return api.IncidentList{Items: items}
}

// ListIncidents lists a bounded page of incidents in a project.
func (h *Handlers) ListIncidents(ctx context.Context, r api.ListIncidentsRequestObject) (api.ListIncidentsResponseObject, error) {
	ctx, err := out(ctx)
	if err != nil {
		return nil, err
	}
	if h.up.Incidents == nil {
		return nil, status.Error(codes.Unavailable, "incident service unavailable")
	}
	req := &inc.ListIncidentsRequest{OrganizationId: r.OrgId.String(), ProjectId: r.ProjectId.String()}
	if r.Params.AfterIncidentId != nil {
		req.AfterIncidentId = r.Params.AfterIncidentId.String()
	}
	resp, err := h.up.Incidents.ListIncidents(ctx, req)
	if err != nil {
		return nil, err
	}
	return api.ListIncidents200JSONResponse{Body: incidentPage(resp.GetIncidents())}, nil
}

// GetIncidentTimeline reads a bounded page of incident transitions.
func (h *Handlers) GetIncidentTimeline(ctx context.Context, r api.GetIncidentTimelineRequestObject) (api.GetIncidentTimelineResponseObject, error) {
	ctx, err := out(ctx)
	if err != nil {
		return nil, err
	}
	if h.up.Incidents == nil {
		return nil, status.Error(codes.Unavailable, "incident service unavailable")
	}
	req := &inc.GetTimelineRequest{OrganizationId: r.OrgId.String(), ProjectId: r.ProjectId.String(), IncidentId: r.IncidentId.String()}
	if r.Params.AfterRevision != nil && *r.Params.AfterRevision >= 0 {
		req.AfterRevision = uint64(*r.Params.AfterRevision)
	}
	resp, err := h.up.Incidents.GetTimeline(ctx, req)
	if err != nil {
		return nil, err
	}
	return api.GetIncidentTimeline200JSONResponse{Body: incidentPage(resp.GetTransitions())}, nil
}

// AcknowledgeIncident forwards an acknowledgment to the incident engine.
func (h *Handlers) AcknowledgeIncident(ctx context.Context, r api.AcknowledgeIncidentRequestObject) (api.AcknowledgeIncidentResponseObject, error) {
	ctx, err := out(ctx)
	if err != nil {
		return nil, err
	}
	if h.up.Incidents == nil {
		return nil, status.Error(codes.Unavailable, "incident service unavailable")
	}
	_, err = h.up.Incidents.Acknowledge(ctx, &inc.AcknowledgeRequest{OrganizationId: r.OrgId.String(), ProjectId: r.ProjectId.String(), IncidentId: r.IncidentId.String(), ExpectedRevision: r.Body.ExpectedRevision})
	if err != nil {
		return nil, err
	}
	return api.AcknowledgeIncident204Response{}, nil
}

// SetAlertRule sets the enabled state of an alert rule.
func (h *Handlers) SetAlertRule(ctx context.Context, r api.SetAlertRuleRequestObject) (api.SetAlertRuleResponseObject, error) {
	ctx, err := out(ctx)
	if err != nil {
		return nil, err
	}
	if h.up.Incidents == nil {
		return nil, status.Error(codes.Unavailable, "incident service unavailable")
	}
	_, err = h.up.Incidents.SetRule(ctx, &inc.SetRuleRequest{OrganizationId: r.OrgId.String(), ProjectId: r.ProjectId.String(), RuleId: r.RuleId.String(), Enabled: r.Body.Enabled})
	if err != nil {
		return nil, err
	}
	return api.SetAlertRule204Response{}, nil
}

// ListNotificationChannels lists the configured channels and routing states.
func (h *Handlers) ListNotificationChannels(ctx context.Context, r api.ListNotificationChannelsRequestObject) (api.ListNotificationChannelsResponseObject, error) {
	ctx, err := out(ctx)
	if err != nil {
		return nil, err
	}
	if h.up.Notifications == nil {
		return nil, status.Error(codes.Unavailable, "notification service unavailable")
	}
	resp, err := h.up.Notifications.ListChannels(ctx, &notify.ListChannelsRequest{OrganizationId: r.OrgId.String(), ProjectId: r.ProjectId.String()})
	if err != nil {
		return nil, err
	}
	items := make([]api.NotificationChannel, 0, len(resp.GetChannels()))
	for _, ch := range resp.GetChannels() {
		states := make([]api.ChannelConfigStates, 0, len(ch.GetStates()))
		for _, st := range ch.GetStates() {
			states = append(states, api.ChannelConfigStates(st))
		}
		items = append(items, api.NotificationChannel{Id: id(ch.GetId()), Config: api.ChannelConfig{Kind: api.ChannelConfigKind(ch.GetKind()), Destination: ch.GetDestination(), Enabled: ch.GetEnabled(), States: states}})
	}
	return api.ListNotificationChannels200JSONResponse{Body: api.ChannelList{Items: items}}, nil
}

// PutNotificationChannel sets a channel destination and its routing states.
func (h *Handlers) PutNotificationChannel(ctx context.Context, r api.PutNotificationChannelRequestObject) (api.PutNotificationChannelResponseObject, error) {
	ctx, err := out(ctx)
	if err != nil {
		return nil, err
	}
	if h.up.Notifications == nil {
		return nil, status.Error(codes.Unavailable, "notification service unavailable")
	}
	states := make([]string, 0, len(r.Body.States))
	for _, st := range r.Body.States {
		states = append(states, string(st))
	}
	_, err = h.up.Notifications.PutChannel(ctx, &notify.PutChannelRequest{OrganizationId: r.OrgId.String(), ProjectId: r.ProjectId.String(), Channel: &notify.Channel{Id: r.ChannelId.String(), Kind: string(r.Body.Kind), Enabled: r.Body.Enabled, Destination: r.Body.Destination, States: states}})
	if err != nil {
		return nil, err
	}
	return api.PutNotificationChannel204Response{}, nil
}
