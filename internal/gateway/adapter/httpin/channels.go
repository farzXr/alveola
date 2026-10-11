package httpin

import (
	"context"
	"strings"

	"alveola/api"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
)

// Контактные каналы (FR-28a; US-611). Право всех четырёх операций и
// параметров push — x-required-permission self: свои каналы настраивает
// любой участник организации (SA/10-role-policy.md: «настройка своих
// каналов связи» — «своё» у всех ролей), в том числе с ролями только на
// площадках. Участие проверяет member — роль организации или хотя бы
// одной площадки (R1.3.8), «свои» — пользователь токена в запросе к
// модулю: канал другого пользователя той же организации неотличим от
// несуществующего (404).

// ListContactChannels — GET /organizations/{orgId}/notifications/channels:
// действующие каналы пользователя — адрес учётной записи и добавленные
// им самим, адреса по маске.
func (s *Server) ListContactChannels(ctx context.Context, req api.ListContactChannelsRequestObject) (api.ListContactChannelsResponseObject, error) {
	tc, err := s.member(ctx)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	resp, err := s.notifications.ListContactChannels(ctx, notificationport.ListContactChannelsRequest{
		TenantID: tc.TenantID, UserID: tc.UserID,
		Page: notificationport.PageRequest{Cursor: p.Cursor, Limit: p.Limit},
	})
	if err != nil {
		return nil, err
	}
	out := api.ContactChannelList{Items: make([]api.ContactChannel, 0, len(resp.Channels)),
		NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, c := range resp.Channels {
		out.Items = append(out.Items, contactChannel(c))
	}
	return api.ListContactChannels200JSONResponse(out), nil
}

// CreateContactChannel — POST /organizations/{orgId}/notifications/channels:
// добавить канал; по нему отправляется код подтверждения (FR-28a).
// Провайдер push обязателен при channel = push и запрещён иначе (FR-27a).
// Канал без подключённого провайдера — 422 с пояснением.
func (s *Server) CreateContactChannel(ctx context.Context, req api.CreateContactChannelRequestObject) (api.CreateContactChannelResponseObject, error) {
	tc, err := s.member(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	if !req.Body.Channel.Valid() {
		return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/channel", Detail: "неизвестный канал", Code: "invalid-enum"})
	}
	in := notificationport.AddContactChannelRequest{
		TenantID: tc.TenantID, UserID: tc.UserID,
		Channel: notificationport.Channel(strings.ToUpper(string(req.Body.Channel))), Address: req.Body.Address,
	}
	if req.Body.ConsentVersion != nil {
		in.ConsentVersion = *req.Body.ConsentVersion
	}
	if req.Body.PushProvider != nil {
		if !req.Body.PushProvider.Valid() {
			return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/pushProvider", Detail: "неизвестный провайдер",
				Code: "invalid-enum"})
		}
		in.PushProvider = notificationport.PushProvider(strings.ToUpper(string(*req.Body.PushProvider)))
	}
	resp, err := s.notifications.AddContactChannel(ctx, in)
	if err != nil {
		return nil, err
	}
	location := BaseURL + "/organizations/" + tc.TenantID.String() + "/notifications/channels/" +
		resp.Channel.ChannelID.String()
	return api.CreateContactChannel201JSONResponse{
		Body:    contactChannel(resp.Channel),
		Headers: api.CreateContactChannel201ResponseHeaders{Location: &location},
	}, nil
}

// VerifyContactChannel — POST /organizations/{orgId}/notifications/channels/{channelId}/verify:
// подтвердить канал кодом из сообщения (FR-28a). Неверный или
// просроченный код — 422; попытки исчерпаны — 429 с Retry-After.
func (s *Server) VerifyContactChannel(ctx context.Context, req api.VerifyContactChannelRequestObject) (api.VerifyContactChannelResponseObject, error) {
	tc, err := s.member(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseID(req.ChannelId)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	resp, err := s.notifications.VerifyContactChannel(ctx, notificationport.VerifyContactChannelRequest{
		ChannelID: id, TenantID: tc.TenantID, UserID: tc.UserID, VerificationCode: req.Body.Code,
	})
	if err != nil {
		return nil, err
	}
	return api.VerifyContactChannel200JSONResponse(contactChannel(resp.Channel)), nil
}

// RemoveContactChannel — DELETE /organizations/{orgId}/notifications/channels/{channelId}:
// удалить (отозвать) свой канал. Адрес учётной записи — 409:
// гарантированный канал оповещений (решение Р-6, BR-12).
func (s *Server) RemoveContactChannel(ctx context.Context, req api.RemoveContactChannelRequestObject) (api.RemoveContactChannelResponseObject, error) {
	tc, err := s.member(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseID(req.ChannelId)
	if err != nil {
		return nil, err
	}
	if _, err := s.notifications.RemoveContactChannel(ctx, notificationport.RemoveContactChannelRequest{
		ChannelID: id, TenantID: tc.TenantID, UserID: tc.UserID,
	}); err != nil {
		return nil, err
	}
	return api.RemoveContactChannel204Response{}, nil
}

// GetPushConfig — GET /organizations/{orgId}/notifications/push-config:
// публичный ключ VAPID для подписки браузера и предупреждение о
// трансграничной передаче с версией (US-903, NFR-COMPL-3;
// x-required-permission self: параметры нужны для подписки любому
// участнику, в том числе с ролями только на площадках, R1.3.8). Ключа
// нет — webPush null: канал push на сервере выключен, клиент кнопку
// подписки не показывает.
func (s *Server) GetPushConfig(ctx context.Context, _ api.GetPushConfigRequestObject) (api.GetPushConfigResponseObject, error) {
	if _, err := s.member(ctx); err != nil {
		return nil, err
	}
	var out api.PushConfig
	out.CrossBorderNotice.Version = notificationport.CrossBorderNoticeVersion
	out.CrossBorderNotice.Text = notificationport.CrossBorderNoticeText
	if s.webPushKey != "" {
		out.WebPush = &struct {
			VapidPublicKey string `json:"vapidPublicKey"`
		}{VapidPublicKey: s.webPushKey}
	}
	return api.GetPushConfig200JSONResponse(out), nil
}

// contactChannel — канал в типах контракта. Полного адреса нет: только
// маска.
func contactChannel(c notificationport.ContactChannel) api.ContactChannel {
	out := api.ContactChannel{
		Id: c.ChannelID, Channel: api.ContactChannelChannel(strings.ToLower(string(c.Channel))),
		MaskedAddress:      c.MaskedAddress,
		VerificationStatus: api.ContactChannelVerificationStatus(strings.ToLower(string(c.VerificationStatus))),
	}
	if c.PushProvider != "" {
		p := api.ContactChannelPushProvider(strings.ToLower(string(c.PushProvider)))
		out.PushProvider = &p
	}
	if !c.VerifiedAt.IsZero() {
		at := c.VerifiedAt
		out.VerifiedAt = &at
	}
	if c.ConsentVersion != "" {
		v, at := c.ConsentVersion, c.ConsentAt
		out.ConsentVersion, out.ConsentAt = &v, &at
	}
	return out
}
