package httpin

import (
	"context"

	"alveola/api"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
)

// Предпочтения оповещений (FR-28, FR-30, FR-30a; US-604; R1.6.4) —
// «свой» ресурс пользователя (x-required-permission self): участник с
// любой ролью, в том числе только на площадках, читает и меняет свои
// настройки (s.member, R1.3.8); чужих в API нет — пользователь берётся из
// контекста, а не из пути.

// GetNotificationPreferences — GET /organizations/{orgId}/notifications/preferences:
// настройки пользователя с версией в ETag; не настраивал — значения по
// умолчанию.
func (s *Server) GetNotificationPreferences(ctx context.Context,
	_ api.GetNotificationPreferencesRequestObject) (api.GetNotificationPreferencesResponseObject, error) {
	tc, err := s.member(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := s.notifications.GetChannelPreferences(ctx, notificationport.GetChannelPreferencesRequest{
		TenantID: tc.TenantID, UserID: tc.UserID})
	if err != nil {
		return nil, err
	}
	etag := resp.Preferences.ETag
	return api.GetNotificationPreferences200JSONResponse{Body: preferences(resp.Preferences),
		Headers: api.GetNotificationPreferences200ResponseHeaders{ETag: &etag}}, nil
}

// UpdateNotificationPreferences — PUT /organizations/{orgId}/notifications/preferences:
// полная замена настроек (маска — все поля) с обязательной версией: без
// If-Match — 428 (paramError, R1.3.5), пустой заголовок — 400 (разбор
// параметра, как у updateRule), устаревшая версия — 412. Ответ —
// сохранённые настройки и новая версия в ETag.
func (s *Server) UpdateNotificationPreferences(ctx context.Context,
	req api.UpdateNotificationPreferencesRequestObject) (api.UpdateNotificationPreferencesResponseObject, error) {
	tc, err := s.member(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	in := notificationport.ChannelPreferences{Channels: make([]notificationport.Channel, 0, len(req.Body.Channels))}
	for _, c := range req.Body.Channels {
		ch, ok := preferenceChannelIn[string(c)]
		if !ok {
			return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/channels", Detail: "неизвестный канал",
				Code: "invalid-value"})
		}
		in.Channels = append(in.Channels, ch)
	}
	critical, ok := preferenceChannelIn[string(req.Body.CriticalChannelDuringDnd)]
	if !ok {
		return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/criticalChannelDuringDnd", Detail: "неизвестный канал",
			Code: "invalid-value"})
	}
	in.CriticalChannelDuringDND = critical
	if w := req.Body.DoNotDisturb; w != nil {
		in.DoNotDisturb = &notificationport.DoNotDisturbWindow{From: w.From, To: w.To, Timezone: w.Timezone}
	}
	resp, err := s.notifications.SetChannelPreferences(ctx, notificationport.SetChannelPreferencesRequest{
		TenantID: tc.TenantID, UserID: tc.UserID, Preferences: in, IfMatch: req.Params.IfMatch,
		UpdateMask: []string{notificationport.PreferenceFieldChannels, notificationport.PreferenceFieldDoNotDisturb,
			notificationport.PreferenceFieldCriticalChannel},
	})
	if err != nil {
		return nil, err
	}
	etag := resp.Preferences.ETag
	return api.UpdateNotificationPreferences200JSONResponse{Body: preferences(resp.Preferences),
		Headers: api.UpdateNotificationPreferences200ResponseHeaders{ETag: &etag}}, nil
}

// preferenceChannelIn — канал контракта REST → канал порта.
var preferenceChannelIn = map[string]notificationport.Channel{
	"email": notificationport.ChannelEmail,
	"push":  notificationport.ChannelPush,
	"sms":   notificationport.ChannelSMS,
}

// preferences — настройки в типах контракта.
func preferences(p notificationport.ChannelPreferences) api.NotificationPreferences {
	out := api.NotificationPreferences{Channels: make([]api.NotificationPreferencesChannels, 0, len(p.Channels)),
		CriticalChannelDuringDnd: api.NotificationPreferencesCriticalChannelDuringDnd(channelOut(p.CriticalChannelDuringDND))}
	for _, c := range p.Channels {
		out.Channels = append(out.Channels, api.NotificationPreferencesChannels(channelOut(c)))
	}
	if w := p.DoNotDisturb; w != nil {
		out.DoNotDisturb = &api.NotificationPreferencesDoNotDisturb{From: w.From, To: w.To, Timezone: w.Timezone}
	}
	return out
}

// channelOut — канал порта → значение перечня контракта.
func channelOut(c notificationport.Channel) string {
	switch c {
	case notificationport.ChannelPush:
		return "push"
	case notificationport.ChannelSMS:
		return "sms"
	case notificationport.ChannelEmail:
		return "email"
	default:
		return "email"
	}
}
