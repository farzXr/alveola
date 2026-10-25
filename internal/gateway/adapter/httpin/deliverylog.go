package httpin

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"alveola/api"
	notificationport "alveola/internal/notification/port"
)

// ListNotificationDeliveries — GET /organizations/{orgId}/notifications/log:
// журнал доставки организации, новые первыми (FR-31, US-608;
// x-required-permission organization.view). Адресат (null — приглашённый
// по адресу), канал, адрес по маске, время, результат и причина
// подавления. Фильтр тревоги, не являющийся идентификатором, — пустой
// журнал: ответа 422 у операции нет.
//
// Носителю роли площадки — только записи доступных ему площадок по
// площадке записи (FR-57, принудительное сужение на сервере; R1.3.7).
func (s *Server) ListNotificationDeliveries(ctx context.Context, req api.ListNotificationDeliveriesRequestObject) (api.ListNotificationDeliveriesResponseObject, error) {
	tc, sc, err := s.scoped(ctx)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	in := notificationport.GetNotificationLogRequest{TenantID: tc.TenantID,
		Page: notificationport.PageRequest{Cursor: p.Cursor, Limit: p.Limit}}
	if req.Params.AlertId != nil && *req.Params.AlertId != "" {
		id, ok := filterID(*req.Params.AlertId)
		if !ok {
			return api.ListNotificationDeliveries200JSONResponse(api.NotificationLog{Items: []api.NotificationDelivery{}}), nil
		}
		in.AlertID = id
	}
	var requested []uuid.UUID
	if req.Params.SiteIds != nil {
		requested = *req.Params.SiteIds
	}
	var ok bool
	in.SiteFilter.SiteIDs, in.SiteFilter.IncludeUnassigned, ok = siteFilter(sc, requested,
		req.Params.IncludeUnassigned != nil && *req.Params.IncludeUnassigned)
	if !ok {
		return api.ListNotificationDeliveries200JSONResponse(api.NotificationLog{Items: []api.NotificationDelivery{}}), nil
	}
	resp, err := s.notifications.GetNotificationLog(ctx, in)
	if err != nil {
		return nil, err
	}
	out := api.NotificationLog{Items: make([]api.NotificationDelivery, 0, len(resp.Deliveries)),
		NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, d := range resp.Deliveries {
		out.Items = append(out.Items, notificationDelivery(d))
	}
	return api.ListNotificationDeliveries200JSONResponse(out), nil
}

// notificationDelivery — запись журнала в типах контракта.
func notificationDelivery(d notificationport.NotificationDelivery) api.NotificationDelivery {
	repeat := int(d.RepeatIndex)
	out := api.NotificationDelivery{
		Id: d.DeliveryID, Channel: api.NotificationDeliveryChannel(strings.ToLower(string(d.Channel))),
		MaskedAddress: d.MaskedAddress, Status: api.NotificationDeliveryStatus(strings.ToLower(string(d.Status))),
		Attempt: int(d.Attempt), RepeatIndex: &repeat,
	}
	if d.AlertID != uuid.Nil {
		id := d.AlertID
		out.AlertId = &id
	}
	if d.SiteID != uuid.Nil {
		id := d.SiteID
		out.SiteId = &id
	}
	if d.UserID != uuid.Nil {
		id := d.UserID
		out.UserId = &id
	}
	if d.SuppressionReason != "" {
		r := suppressionReason[d.SuppressionReason]
		out.SuppressionReason = &r
	}
	if d.PushProvider != "" {
		p := api.NotificationDeliveryPushProvider(strings.ToLower(string(d.PushProvider)))
		out.PushProvider = &p
	}
	if d.FailureReason != "" {
		r := d.FailureReason
		out.FailureReason = &r
	}
	if !d.SentAt.IsZero() {
		at := d.SentAt
		out.SentAt = &at
	}
	if !d.DeliveredAt.IsZero() {
		at := d.DeliveredAt
		out.DeliveredAt = &at
	}
	return out
}

// suppressionReason — причина подавления в контракте REST.
var suppressionReason = map[notificationport.SuppressionReason]api.NotificationDeliverySuppressionReason{
	"DND_WINDOW":                    api.NotificationDeliverySuppressionReasonDndWindow,
	"CHANNEL_NOT_VERIFIED":          api.NotificationDeliverySuppressionReasonChannelNotVerified,
	"CHANNEL_REVOKED":               api.NotificationDeliverySuppressionReasonChannelRevoked,
	"PLAN_DOES_NOT_INCLUDE_CHANNEL": api.NotificationDeliverySuppressionReasonPlanDoesNotIncludeChannel,
	"QUOTA_EXCEEDED":                api.NotificationDeliverySuppressionReasonQuotaExceeded,
	"OUT_OF_SCOPE":                  api.NotificationDeliverySuppressionReasonOutOfScope,
	"ALERT_ACKNOWLEDGED":            api.NotificationDeliverySuppressionReasonAlertAcknowledged,
	"ALERT_RESOLVED":                api.NotificationDeliverySuppressionReasonAlertResolved,
}
