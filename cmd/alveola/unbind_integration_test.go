//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// US-306: «Given устройство отвязано, When операция завершена, Then
// прежний код недействителен, а новый возвращён в ответе». Сквозь процесс
// serve: владелец привязывает устройство партии, отвязывает (200, новый
// код в ответе), прежний код — 404, новый — привязка (номер привязки 3).
// Чужая организация отвязать не может (404, как несуществующее).
// Утерянный код перевыпускает поддержка подкомандой reset-claim-code.
func TestServe_US306_UnbindDevice(t *testing.T) {
	a, base := startApp(t)
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	devices := base + "/api/v1/organizations/" + orgID + "/devices"
	status, body := bearer(t, http.MethodGet, devices, token, "")
	require.Equal(t, http.StatusOK, status, body)
	codes := importBatch(t, "US306-1")
	serial, deviceID, code := codes[0][0], codes[0][1], codes[0][2]
	bind := func(code string) (int, string) {
		return bearer(t, http.MethodPost, devices, token, fmt.Sprintf(`{"serialNumber":%q,"claimCode":%q}`, serial, code))
	}
	status, body = bind(code)
	require.Equal(t, http.StatusCreated, status, body)

	otherOrg, otherToken := createOrgWithToken(t, a, base, uuid.New())
	fStatus, foreign := bearer(t, http.MethodDelete, base+"/api/v1/organizations/"+otherOrg+"/devices/"+deviceID, otherToken, "")
	mStatus, missing := bearer(t, http.MethodDelete, base+"/api/v1/organizations/"+otherOrg+"/devices/"+uuid.NewString(), otherToken, "")
	require.Equal(t, http.StatusNotFound, fStatus, foreign)
	require.Equal(t, http.StatusNotFound, mStatus, missing)
	assert.Equal(t, problemBody(t, missing), problemBody(t, foreign), "чужое устройство неотличимо от несуществующего")

	status, body = bearer(t, http.MethodDelete, devices+"/"+deviceID, token, "")
	require.Equal(t, http.StatusOK, status, body)
	var res struct {
		ClaimCode string         `json:"claimCode"`
		Device    map[string]any `json:"device"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &res))
	assert.Regexp(t, `^[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}$`, res.ClaimCode)
	assert.NotEqual(t, code, res.ClaimCode)
	assert.Equal(t, "unbound", res.Device["status"])
	assert.Equal(t, float64(2), res.Device["bindingGeneration"])

	status, body = bearer(t, http.MethodGet, devices+"/"+deviceID, token, "")
	assert.Equal(t, http.StatusNotFound, status, "отвязанное устройство организации больше не принадлежит: %s", body)

	status, body = bind(code)
	require.Equal(t, http.StatusNotFound, status, "прежний код недействителен: %s", body)
	status, body = bind(res.ClaimCode)
	require.Equal(t, http.StatusCreated, status, "новый код привязывает: %s", body)
	assert.Contains(t, body, `"bindingGeneration":3`)

	// Поддержка: перевыпуск кода непривязанного устройства.
	status, body = bearer(t, http.MethodDelete, devices+"/"+deviceID, token, "")
	require.Equal(t, http.StatusOK, status, body)
	var out strings.Builder
	require.NoError(t, run(context.Background(), []string{"device", "reset-claim-code", "--id", deviceID}, &out))
	newCode := field(t, out.String(), "claim_code")
	status, body = bind(newCode)
	require.Equal(t, http.StatusCreated, status, "код поддержки привязывает: %s", body)
}
