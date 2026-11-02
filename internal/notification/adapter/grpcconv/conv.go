// Package grpcconv — преобразования между типами порта Notifications и
// сообщениями alveola.notifications.v1. Общий для сервера (grpcin) и
// клиента (grpcclient): пара «туда и обратно» в одном файле не расходится,
// а потерю поля при добавлении в порт ловит сквозной тест
// grpcclient/roundtrip_test.go.
package grpcconv

import (
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/notifications/v1"
	"alveola/internal/notification/domain"
	"alveola/internal/notification/port"
	"alveola/internal/platform/grpcx"
)

// Перечисления контракта.
var (
	channels = grpcx.NewEnum(map[port.Channel]commonv1.Channel{
		port.ChannelEmail: commonv1.Channel_CHANNEL_EMAIL,
		port.ChannelPush:  commonv1.Channel_CHANNEL_PUSH,
		port.ChannelSMS:   commonv1.Channel_CHANNEL_SMS,
	})
	providers = grpcx.NewEnum(map[port.PushProvider]commonv1.PushProvider{
		port.PushAPNS:    commonv1.PushProvider_PUSH_PROVIDER_APNS,
		port.PushFCM:     commonv1.PushProvider_PUSH_PROVIDER_FCM,
		port.PushRuStore: commonv1.PushProvider_PUSH_PROVIDER_RUSTORE,
		port.PushHMS:     commonv1.PushProvider_PUSH_PROVIDER_HMS,
		port.PushWebPush: commonv1.PushProvider_PUSH_PROVIDER_WEBPUSH,
	})
	verifications = grpcx.NewEnum(map[port.VerificationStatus]v1.VerificationStatus{
		port.VerificationPending:  v1.VerificationStatus_VERIFICATION_STATUS_PENDING,
		port.VerificationVerified: v1.VerificationStatus_VERIFICATION_STATUS_VERIFIED,
		port.VerificationRevoked:  v1.VerificationStatus_VERIFICATION_STATUS_REVOKED,
	})
	statuses = grpcx.NewEnum(map[port.DeliveryStatus]v1.DeliveryStatus{
		domain.StatusQueued:     v1.DeliveryStatus_DELIVERY_STATUS_QUEUED,
		domain.StatusSent:       v1.DeliveryStatus_DELIVERY_STATUS_SENT,
		domain.StatusDelivered:  v1.DeliveryStatus_DELIVERY_STATUS_DELIVERED,
		domain.StatusFailed:     v1.DeliveryStatus_DELIVERY_STATUS_FAILED,
		domain.StatusSuppressed: v1.DeliveryStatus_DELIVERY_STATUS_SUPPRESSED,
	})
	reasons = grpcx.NewEnum(map[port.SuppressionReason]v1.SuppressionReason{
		// Значения контракта, которых модуль пока не выставляет.
		domain.SuppressionReason("PLAN_DOES_NOT_INCLUDE_CHANNEL"): v1.SuppressionReason_SUPPRESSION_REASON_PLAN_DOES_NOT_INCLUDE_CHANNEL,
		domain.SuppressionReason("QUOTA_EXCEEDED"):                v1.SuppressionReason_SUPPRESSION_REASON_QUOTA_EXCEEDED,

		domain.SuppressedDNDWindow:          v1.SuppressionReason_SUPPRESSION_REASON_DND_WINDOW,
		domain.SuppressedChannelNotVerified: v1.SuppressionReason_SUPPRESSION_REASON_CHANNEL_NOT_VERIFIED,
		domain.SuppressedChannelRevoked:     v1.SuppressionReason_SUPPRESSION_REASON_CHANNEL_REVOKED,
		domain.SuppressedOutOfScope:         v1.SuppressionReason_SUPPRESSION_REASON_OUT_OF_SCOPE,
		domain.SuppressedAlertAcknowledged:  v1.SuppressionReason_SUPPRESSION_REASON_ALERT_ACKNOWLEDGED,
		domain.SuppressedAlertResolved:      v1.SuppressionReason_SUPPRESSION_REASON_ALERT_RESOLVED,
	})
)

func page(p port.PageRequest) *commonv1.PageRequest {
	return &commonv1.PageRequest{Cursor: p.Cursor, Limit: p.Limit}
}

func portPage(p *commonv1.PageRequest) port.PageRequest {
	return port.PageRequest{Cursor: p.GetCursor(), Limit: p.GetLimit()}
}

func channel(c port.ContactChannel) *v1.ContactChannel {
	return &v1.ContactChannel{
		ChannelId: grpcx.IDString(c.ChannelID), TenantId: grpcx.IDString(c.TenantID), UserId: grpcx.IDString(c.UserID),
		Channel: channels.Wire(c.Channel), MaskedAddress: c.MaskedAddress,
		VerificationStatus: verifications.Wire(c.VerificationStatus), VerifiedAt: grpcx.Timestamp(c.VerifiedAt),
		PushProvider: providers.Wire(c.PushProvider), ConsentVersion: c.ConsentVersion,
		ConsentAt: grpcx.Timestamp(c.ConsentAt),
	}
}

func portChannel(c *v1.ContactChannel) (port.ContactChannel, error) {
	out := port.ContactChannel{
		Channel: channels.Port(c.GetChannel()), MaskedAddress: c.GetMaskedAddress(),
		VerificationStatus: verifications.Port(c.GetVerificationStatus()), VerifiedAt: grpcx.Time(c.GetVerifiedAt()),
		PushProvider: providers.Port(c.GetPushProvider()), ConsentVersion: c.GetConsentVersion(),
		ConsentAt: grpcx.Time(c.GetConsentAt()),
	}
	err := grpcx.ParseIDs(grpcx.IDField{Value: c.GetChannelId(), Into: &out.ChannelID},
		grpcx.IDField{Value: c.GetTenantId(), Into: &out.TenantID}, grpcx.IDField{Value: c.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncAddContactChannelRequest — запрос порта как сообщение.
func EncAddContactChannelRequest(r port.AddContactChannelRequest) *v1.AddContactChannelRequest {
	return &v1.AddContactChannelRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
		Channel: channels.Wire(r.Channel), Address: r.Address, PushProvider: providers.Wire(r.PushProvider),
		ConsentVersion: r.ConsentVersion}
}

// DecAddContactChannelRequest — сообщение как запрос порта.
func DecAddContactChannelRequest(in *v1.AddContactChannelRequest) (port.AddContactChannelRequest, error) {
	out := port.AddContactChannelRequest{Channel: channels.Port(in.GetChannel()), Address: in.GetAddress(),
		PushProvider: providers.Port(in.GetPushProvider()), ConsentVersion: in.GetConsentVersion()}
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncAddContactChannelResponse — ответ порта как сообщение.
func EncAddContactChannelResponse(r port.AddContactChannelResponse) *v1.AddContactChannelResponse {
	return &v1.AddContactChannelResponse{Channel: channel(r.Channel)}
}

// DecAddContactChannelResponse — сообщение как ответ порта.
func DecAddContactChannelResponse(in *v1.AddContactChannelResponse) (port.AddContactChannelResponse, error) {
	c, err := portChannel(in.GetChannel())
	return port.AddContactChannelResponse{Channel: c}, err
}

// EncVerifyContactChannelRequest — запрос порта как сообщение.
func EncVerifyContactChannelRequest(r port.VerifyContactChannelRequest) *v1.VerifyContactChannelRequest {
	return &v1.VerifyContactChannelRequest{ChannelId: grpcx.IDString(r.ChannelID), TenantId: grpcx.IDString(r.TenantID),
		UserId: grpcx.IDString(r.UserID), VerificationCode: r.VerificationCode}
}

// DecVerifyContactChannelRequest — сообщение как запрос порта.
func DecVerifyContactChannelRequest(in *v1.VerifyContactChannelRequest) (port.VerifyContactChannelRequest, error) {
	out := port.VerifyContactChannelRequest{VerificationCode: in.GetVerificationCode()}
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetChannelId(), Into: &out.ChannelID},
		grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID}, grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncVerifyContactChannelResponse — ответ порта как сообщение.
func EncVerifyContactChannelResponse(r port.VerifyContactChannelResponse) *v1.VerifyContactChannelResponse {
	return &v1.VerifyContactChannelResponse{Channel: channel(r.Channel)}
}

// DecVerifyContactChannelResponse — сообщение как ответ порта.
func DecVerifyContactChannelResponse(in *v1.VerifyContactChannelResponse) (port.VerifyContactChannelResponse, error) {
	c, err := portChannel(in.GetChannel())
	return port.VerifyContactChannelResponse{Channel: c}, err
}

// EncListContactChannelsRequest — запрос порта как сообщение.
func EncListContactChannelsRequest(r port.ListContactChannelsRequest) *v1.ListContactChannelsRequest {
	return &v1.ListContactChannelsRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
		Page: page(r.Page)}
}

// DecListContactChannelsRequest — сообщение как запрос порта.
func DecListContactChannelsRequest(in *v1.ListContactChannelsRequest) (port.ListContactChannelsRequest, error) {
	out := port.ListContactChannelsRequest{Page: portPage(in.GetPage())}
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncListContactChannelsResponse — ответ порта как сообщение.
func EncListContactChannelsResponse(r port.ListContactChannelsResponse) *v1.ListContactChannelsResponse {
	list := &v1.ContactChannelList{Page: &commonv1.PageResponse{NextCursor: r.Page.NextCursor}}
	for _, c := range r.Channels {
		list.Channels = append(list.Channels, channel(c))
	}
	return &v1.ListContactChannelsResponse{Result: list}
}

// DecListContactChannelsResponse — сообщение как ответ порта.
func DecListContactChannelsResponse(in *v1.ListContactChannelsResponse) (port.ListContactChannelsResponse, error) {
	r := in.GetResult()
	out := port.ListContactChannelsResponse{Channels: make([]port.ContactChannel, 0, len(r.GetChannels())),
		Page: port.PageResponse{NextCursor: r.GetPage().GetNextCursor()}}
	for _, c := range r.GetChannels() {
		pc, err := portChannel(c)
		if err != nil {
			return out, err
		}
		out.Channels = append(out.Channels, pc)
	}
	return out, nil
}

// EncRemoveContactChannelRequest — запрос порта как сообщение.
func EncRemoveContactChannelRequest(r port.RemoveContactChannelRequest) *v1.RemoveContactChannelRequest {
	return &v1.RemoveContactChannelRequest{ChannelId: grpcx.IDString(r.ChannelID), TenantId: grpcx.IDString(r.TenantID),
		UserId: grpcx.IDString(r.UserID)}
}

// DecRemoveContactChannelRequest — сообщение как запрос порта.
func DecRemoveContactChannelRequest(in *v1.RemoveContactChannelRequest) (port.RemoveContactChannelRequest, error) {
	var out port.RemoveContactChannelRequest
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetChannelId(), Into: &out.ChannelID},
		grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID}, grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncRemoveContactChannelResponse — ответ порта как сообщение.
func EncRemoveContactChannelResponse(r port.RemoveContactChannelResponse) *v1.RemoveContactChannelResponse {
	return &v1.RemoveContactChannelResponse{Removed: r.Removed}
}

// DecRemoveContactChannelResponse — сообщение как ответ порта.
func DecRemoveContactChannelResponse(in *v1.RemoveContactChannelResponse) (port.RemoveContactChannelResponse, error) {
	return port.RemoveContactChannelResponse{Removed: in.GetRemoved()}, nil
}

// EncGetNotificationLogRequest — запрос порта как сообщение.
func EncGetNotificationLogRequest(r port.GetNotificationLogRequest) *v1.GetNotificationLogRequest {
	return &v1.GetNotificationLogRequest{TenantId: grpcx.IDString(r.TenantID), AlertId: grpcx.IDString(r.AlertID),
		UserId: grpcx.IDString(r.UserID), SiteFilter: &commonv1.SiteFilter{SiteIds: grpcx.IDStrings(r.SiteFilter.SiteIDs),
			IncludeUnassigned: r.SiteFilter.IncludeUnassigned}, Page: page(r.Page)}
}

// DecGetNotificationLogRequest — сообщение как запрос порта.
func DecGetNotificationLogRequest(in *v1.GetNotificationLogRequest) (port.GetNotificationLogRequest, error) {
	out := port.GetNotificationLogRequest{Page: portPage(in.GetPage()),
		SiteFilter: port.SiteFilter{IncludeUnassigned: in.GetSiteFilter().GetIncludeUnassigned()}}
	if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetAlertId(), Into: &out.AlertID}, grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID}); err != nil {
		return out, err
	}
	// Пустой перечень — «все площадки» (SiteFilter): nil важен модулю.
	for _, s := range in.GetSiteFilter().GetSiteIds() {
		id, err := grpcx.ParseID(s)
		if err != nil {
			return out, err
		}
		out.SiteFilter.SiteIDs = append(out.SiteFilter.SiteIDs, id)
	}
	return out, nil
}

// EncGetNotificationLogResponse — ответ порта как сообщение.
func EncGetNotificationLogResponse(r port.GetNotificationLogResponse) *v1.GetNotificationLogResponse {
	result := &v1.NotificationLogPage{Page: &commonv1.PageResponse{NextCursor: r.Page.NextCursor}}
	for i := range r.Deliveries {
		d := &r.Deliveries[i]
		result.Deliveries = append(result.Deliveries, &v1.NotificationDelivery{
			DeliveryId: grpcx.IDString(d.DeliveryID), TenantId: grpcx.IDString(d.TenantID), AlertId: grpcx.IDString(d.AlertID),
			UserId: grpcx.IDString(d.UserID), Channel: channels.Wire(d.Channel), MaskedAddress: d.MaskedAddress,
			Status: statuses.Wire(d.Status), ProviderMessageId: d.ProviderMessageID, FailureReason: d.FailureReason,
			Attempt: d.Attempt, SentAt: grpcx.Timestamp(d.SentAt), DeliveredAt: grpcx.Timestamp(d.DeliveredAt),
			SiteId: grpcx.IDString(d.SiteID), RepeatIndex: d.RepeatIndex, SuppressionReason: reasons.Wire(d.SuppressionReason),
			PushProvider: providers.Wire(d.PushProvider),
		})
	}
	return &v1.GetNotificationLogResponse{Result: result}
}

// DecGetNotificationLogResponse — сообщение как ответ порта.
func DecGetNotificationLogResponse(in *v1.GetNotificationLogResponse) (port.GetNotificationLogResponse, error) {
	r := in.GetResult()
	out := port.GetNotificationLogResponse{Deliveries: make([]port.NotificationDelivery, 0, len(r.GetDeliveries())),
		Page: port.PageResponse{NextCursor: r.GetPage().GetNextCursor()}}
	for _, d := range r.GetDeliveries() {
		pd := port.NotificationDelivery{Channel: channels.Port(d.GetChannel()), MaskedAddress: d.GetMaskedAddress(),
			Status: statuses.Port(d.GetStatus()), SuppressionReason: reasons.Port(d.GetSuppressionReason()),
			PushProvider: providers.Port(d.GetPushProvider()), ProviderMessageID: d.GetProviderMessageId(),
			FailureReason: d.GetFailureReason(), Attempt: d.GetAttempt(), RepeatIndex: d.GetRepeatIndex(),
			SentAt: grpcx.Time(d.GetSentAt()), DeliveredAt: grpcx.Time(d.GetDeliveredAt())}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: d.GetDeliveryId(), Into: &pd.DeliveryID},
			grpcx.IDField{Value: d.GetTenantId(), Into: &pd.TenantID}, grpcx.IDField{Value: d.GetAlertId(), Into: &pd.AlertID},
			grpcx.IDField{Value: d.GetSiteId(), Into: &pd.SiteID}, grpcx.IDField{Value: d.GetUserId(), Into: &pd.UserID}); err != nil {
			return out, err
		}
		out.Deliveries = append(out.Deliveries, pd)
	}
	return out, nil
}

func preferences(p port.ChannelPreferences) *v1.ChannelPreferences {
	out := &v1.ChannelPreferences{TenantId: grpcx.IDString(p.TenantID), UserId: grpcx.IDString(p.UserID),
		Channels: channels.WireAll(p.Channels), CriticalChannelDuringDnd: channels.Wire(p.CriticalChannelDuringDND), Etag: p.ETag}
	if w := p.DoNotDisturb; w != nil {
		out.DoNotDisturb = &v1.DoNotDisturbWindow{From: w.From, To: w.To, Timezone: w.Timezone}
	}
	return out
}

func portPreferences(p *v1.ChannelPreferences) (port.ChannelPreferences, error) {
	out := port.ChannelPreferences{Channels: channels.PortAll(p.GetChannels()),
		CriticalChannelDuringDND: channels.Port(p.GetCriticalChannelDuringDnd()), ETag: p.GetEtag()}
	if w := p.GetDoNotDisturb(); w != nil {
		out.DoNotDisturb = &port.DoNotDisturbWindow{From: w.GetFrom(), To: w.GetTo(), Timezone: w.GetTimezone()}
	}
	err := grpcx.ParseIDs(grpcx.IDField{Value: p.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: p.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncGetChannelPreferencesRequest — запрос порта как сообщение.
func EncGetChannelPreferencesRequest(r port.GetChannelPreferencesRequest) *v1.GetChannelPreferencesRequest {
	return &v1.GetChannelPreferencesRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID)}
}

// DecGetChannelPreferencesRequest — сообщение как запрос порта.
func DecGetChannelPreferencesRequest(in *v1.GetChannelPreferencesRequest) (port.GetChannelPreferencesRequest, error) {
	var out port.GetChannelPreferencesRequest
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncGetChannelPreferencesResponse — ответ порта как сообщение.
func EncGetChannelPreferencesResponse(r port.GetChannelPreferencesResponse) *v1.GetChannelPreferencesResponse {
	return &v1.GetChannelPreferencesResponse{Preferences: preferences(r.Preferences)}
}

// DecGetChannelPreferencesResponse — сообщение как ответ порта.
func DecGetChannelPreferencesResponse(in *v1.GetChannelPreferencesResponse) (port.GetChannelPreferencesResponse, error) {
	p, err := portPreferences(in.GetPreferences())
	return port.GetChannelPreferencesResponse{Preferences: p}, err
}

// EncSetChannelPreferencesRequest — запрос порта как сообщение.
func EncSetChannelPreferencesRequest(r port.SetChannelPreferencesRequest) *v1.SetChannelPreferencesRequest {
	return &v1.SetChannelPreferencesRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
		Preferences: preferences(r.Preferences), UpdateMask: &fieldmaskpb.FieldMask{Paths: r.UpdateMask}, IfMatch: r.IfMatch}
}

// DecSetChannelPreferencesRequest — сообщение как запрос порта.
func DecSetChannelPreferencesRequest(in *v1.SetChannelPreferencesRequest) (port.SetChannelPreferencesRequest, error) {
	out := port.SetChannelPreferencesRequest{UpdateMask: in.GetUpdateMask().GetPaths(), IfMatch: in.GetIfMatch()}
	var err error
	if out.Preferences, err = portPreferences(in.GetPreferences()); err != nil {
		return out, err
	}
	err = grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncSetChannelPreferencesResponse — ответ порта как сообщение.
func EncSetChannelPreferencesResponse(r port.SetChannelPreferencesResponse) *v1.SetChannelPreferencesResponse {
	return &v1.SetChannelPreferencesResponse{Preferences: preferences(r.Preferences)}
}

// DecSetChannelPreferencesResponse — сообщение как ответ порта.
func DecSetChannelPreferencesResponse(in *v1.SetChannelPreferencesResponse) (port.SetChannelPreferencesResponse, error) {
	p, err := portPreferences(in.GetPreferences())
	return port.SetChannelPreferencesResponse{Preferences: p}, err
}

func pushPolicy(p port.PushPolicy) *v1.PushPolicy {
	return &v1.PushPolicy{TenantId: grpcx.IDString(p.TenantID), Enabled: p.Enabled, Decided: p.Decided,
		AcceptedNoticeVersion: p.AcceptedNoticeVersion, ChangedByUserId: grpcx.IDString(p.ChangedBy),
		ChangedAt: grpcx.Timestamp(p.ChangedAt), OwnerNotice: pushNotice(p.OwnerNotice)}
}

func pushNotice(n port.PushNotice) *v1.PushNotice {
	return &v1.PushNotice{Version: n.Version, Text: n.Text}
}

func portPushNotice(n *v1.PushNotice) port.PushNotice {
	return port.PushNotice{Version: n.GetVersion(), Text: n.GetText()}
}

func portPushPolicy(p *v1.PushPolicy) (port.PushPolicy, error) {
	out := port.PushPolicy{Enabled: p.GetEnabled(), Decided: p.GetDecided(), AcceptedNoticeVersion: p.GetAcceptedNoticeVersion(),
		ChangedAt: grpcx.Time(p.GetChangedAt()), OwnerNotice: portPushNotice(p.GetOwnerNotice())}
	err := grpcx.ParseIDs(grpcx.IDField{Value: p.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: p.GetChangedByUserId(), Into: &out.ChangedBy})
	return out, err
}

// EncGetPushConfigRequest — запрос порта как сообщение.
func EncGetPushConfigRequest(r port.GetPushConfigRequest) *v1.GetPushConfigRequest {
	return &v1.GetPushConfigRequest{TenantId: grpcx.IDString(r.TenantID)}
}

// DecGetPushConfigRequest — сообщение как запрос порта.
func DecGetPushConfigRequest(in *v1.GetPushConfigRequest) (port.GetPushConfigRequest, error) {
	var out port.GetPushConfigRequest
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
	return out, err
}

// EncGetPushConfigResponse — ответ порта как сообщение.
func EncGetPushConfigResponse(r port.GetPushConfigResponse) *v1.GetPushConfigResponse {
	out := &v1.GetPushConfigResponse{VapidPublicKey: r.VAPIDPublicKey, CrossBorderNotice: pushNotice(r.CrossBorderNotice),
		OrganizationEnabled: r.OrganizationEnabled}
	for _, p := range r.Providers {
		out.Providers = append(out.Providers, providers.Wire(p))
	}
	return out
}

// DecGetPushConfigResponse — сообщение как ответ порта.
func DecGetPushConfigResponse(in *v1.GetPushConfigResponse) (port.GetPushConfigResponse, error) {
	out := port.GetPushConfigResponse{Providers: make([]port.PushProvider, 0, len(in.GetProviders())),
		VAPIDPublicKey: in.GetVapidPublicKey(), CrossBorderNotice: portPushNotice(in.GetCrossBorderNotice()),
		OrganizationEnabled: in.GetOrganizationEnabled()}
	for _, p := range in.GetProviders() {
		out.Providers = append(out.Providers, providers.Port(p))
	}
	return out, nil
}

// EncGetPushPolicyRequest — запрос порта как сообщение.
func EncGetPushPolicyRequest(r port.GetPushPolicyRequest) *v1.GetPushPolicyRequest {
	return &v1.GetPushPolicyRequest{TenantId: grpcx.IDString(r.TenantID)}
}

// DecGetPushPolicyRequest — сообщение как запрос порта.
func DecGetPushPolicyRequest(in *v1.GetPushPolicyRequest) (port.GetPushPolicyRequest, error) {
	var out port.GetPushPolicyRequest
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
	return out, err
}

// EncGetPushPolicyResponse — ответ порта как сообщение.
func EncGetPushPolicyResponse(r port.GetPushPolicyResponse) *v1.GetPushPolicyResponse {
	return &v1.GetPushPolicyResponse{Policy: pushPolicy(r.Policy)}
}

// DecGetPushPolicyResponse — сообщение как ответ порта.
func DecGetPushPolicyResponse(in *v1.GetPushPolicyResponse) (port.GetPushPolicyResponse, error) {
	p, err := portPushPolicy(in.GetPolicy())
	return port.GetPushPolicyResponse{Policy: p}, err
}

// EncSetPushPolicyRequest — запрос порта как сообщение.
func EncSetPushPolicyRequest(r port.SetPushPolicyRequest) *v1.SetPushPolicyRequest {
	return &v1.SetPushPolicyRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
		Enabled: r.Enabled, OwnerNoticeVersion: r.OwnerNoticeVersion}
}

// DecSetPushPolicyRequest — сообщение как запрос порта.
func DecSetPushPolicyRequest(in *v1.SetPushPolicyRequest) (port.SetPushPolicyRequest, error) {
	out := port.SetPushPolicyRequest{Enabled: in.GetEnabled(), OwnerNoticeVersion: in.GetOwnerNoticeVersion()}
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncSetPushPolicyResponse — ответ порта как сообщение.
func EncSetPushPolicyResponse(r port.SetPushPolicyResponse) *v1.SetPushPolicyResponse {
	return &v1.SetPushPolicyResponse{Policy: pushPolicy(r.Policy), RevokedChannels: r.RevokedChannels}
}

// DecSetPushPolicyResponse — сообщение как ответ порта.
func DecSetPushPolicyResponse(in *v1.SetPushPolicyResponse) (port.SetPushPolicyResponse, error) {
	p, err := portPushPolicy(in.GetPolicy())
	return port.SetPushPolicyResponse{Policy: p, RevokedChannels: in.GetRevokedChannels()}, err
}

// EncPurgeTenantDataRequest — запрос порта как сообщение.
func EncPurgeTenantDataRequest(r port.PurgeTenantDataRequest) *v1.PurgeTenantDataRequest {
	return &v1.PurgeTenantDataRequest{TenantId: grpcx.IDString(r.TenantID), DataRequestId: grpcx.IDString(r.DataRequestID)}
}

// DecPurgeTenantDataRequest — сообщение как запрос порта.
func DecPurgeTenantDataRequest(in *v1.PurgeTenantDataRequest) (port.PurgeTenantDataRequest, error) {
	var out port.PurgeTenantDataRequest
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID})
	return out, err
}

// EncPurgeTenantDataResponse — ответ порта как сообщение.
func EncPurgeTenantDataResponse(r port.PurgeTenantDataResponse) *v1.PurgeTenantDataResponse {
	return &v1.PurgeTenantDataResponse{DeletedDeliveries: r.DeletedDeliveries, DeletedChannels: r.DeletedChannels}
}

// DecPurgeTenantDataResponse — сообщение как ответ порта.
func DecPurgeTenantDataResponse(in *v1.PurgeTenantDataResponse) (port.PurgeTenantDataResponse, error) {
	return port.PurgeTenantDataResponse{DeletedDeliveries: in.GetDeletedDeliveries(), DeletedChannels: in.GetDeletedChannels()}, nil
}

// EncPurgeUserDataRequest — запрос порта как сообщение.
func EncPurgeUserDataRequest(r port.PurgeUserDataRequest) *v1.PurgeUserDataRequest {
	return &v1.PurgeUserDataRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
		DataRequestId: grpcx.IDString(r.DataRequestID)}
}

// DecPurgeUserDataRequest — сообщение как запрос порта.
func DecPurgeUserDataRequest(in *v1.PurgeUserDataRequest) (port.PurgeUserDataRequest, error) {
	var out port.PurgeUserDataRequest
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID}, grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID})
	return out, err
}

// EncPurgeUserDataResponse — ответ порта как сообщение.
func EncPurgeUserDataResponse(r port.PurgeUserDataResponse) *v1.PurgeUserDataResponse {
	return &v1.PurgeUserDataResponse{RevokedChannels: r.RevokedChannels}
}

// DecPurgeUserDataResponse — сообщение как ответ порта.
func DecPurgeUserDataResponse(in *v1.PurgeUserDataResponse) (port.PurgeUserDataResponse, error) {
	return port.PurgeUserDataResponse{RevokedChannels: in.GetRevokedChannels()}, nil
}
