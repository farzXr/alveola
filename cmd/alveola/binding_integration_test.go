//go:build integration

package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// importBatch загружает партию подкомандой alveola device import и
// возвращает строки файла кодов: серийный номер, устройство, код.
func importBatch(t *testing.T, serials ...string) [][]string {
	t.Helper()
	dir := t.TempDir()
	in := filepath.Join(dir, "batch.csv")
	require.NoError(t, os.WriteFile(in, []byte("serial_number\n"+strings.Join(serials, "\n")+"\n"), 0o600))
	out := filepath.Join(dir, "codes.csv")
	require.NoError(t, run(context.Background(), []string{"device", "import", "--file", in, "--out", out}, io.Discard))
	f, err := os.Open(filepath.Clean(out))
	require.NoError(t, err)
	defer f.Close() //nolint:errcheck // только чтение
	records, err := csv.NewReader(f).ReadAll()
	require.NoError(t, err)
	return records[1:]
}

// problemBody — тело ответа об ошибке без полей, различных у любых двух
// запросов (tenant-isolation.md, раздел 6: traceId, instance).
func problemBody(t *testing.T, body string) map[string]any {
	t.Helper()
	var p map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &p), body)
	delete(p, "traceId")
	delete(p, "instance")
	return p
}

// US-302: «Given устройство спровизионировано и не привязано, When Admin
// вводит серийный номер и код привязки с корпуса, Then устройство
// привязывается при условии соблюдения лимита тарифа; When код привязки
// неверен, Then ответ неотличим от ответа для несуществующего
// устройства». Сквозь процесс serve: партия — подкомандой, привязка —
// клиентским API владельцем организации; неверный код, несуществующий
// серийный номер и погашенный код — одинаковые 404; карточку чужой
// организации не видно (404, как несуществующую); шестое устройство
// пробного тарифа — 429 quota-exceeded (TC-FR15-01); наблюдатель
// привязывать не может (403).
func TestServe_US302_BindDevice(t *testing.T) {
	a, base := startApp(t)
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	devices := base + "/api/v1/organizations/" + orgID + "/devices"
	// Первый запрос владельца с подтверждённым адресом переводит
	// организацию в пробный период (R0.4.3): до него она устройств не
	// принимает.
	status, body := bearer(t, http.MethodGet, devices, token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `{"items":[]}`, body)

	codes := importBatch(t, "US302-1", "US302-2")
	serial, deviceID, code := codes[0][0], codes[0][1], codes[0][2]

	bind := func(serial, code string) (int, string) {
		return bearer(t, http.MethodPost, devices, token, fmt.Sprintf(`{"serialNumber":%q,"claimCode":%q}`, serial, code))
	}
	wrongStatus, wrong := bind(serial, codes[1][2])
	noneStatus, none := bind("US302-NONE", code)
	require.Equal(t, http.StatusNotFound, wrongStatus, wrong)
	require.Equal(t, http.StatusNotFound, noneStatus, none)
	assert.Equal(t, problemBody(t, none), problemBody(t, wrong), "неверный код неотличим от несуществующего устройства")

	status, body = bearer(t, http.MethodPost, devices, token,
		fmt.Sprintf(`{"serialNumber":%q,"claimCode":%q,"room":"Кабинет 312"}`, serial, strings.ToLower(code)))
	require.Equal(t, http.StatusCreated, status, body)
	var dev map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &dev))
	assert.Equal(t, deviceID, dev["deviceId"])
	assert.Equal(t, "bound", dev["status"])
	assert.Equal(t, "Кабинет 312", dev["room"])
	assert.Nil(t, dev["siteId"])
	assert.Equal(t, float64(1), dev["bindingGeneration"])

	status, body = bearer(t, http.MethodGet, devices+"/"+deviceID, token, "")
	require.Equal(t, http.StatusOK, status, body)
	status, body = bearer(t, http.MethodGet, devices, token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, deviceID)

	usedStatus, used := bind(serial, code)
	require.Equal(t, http.StatusNotFound, usedStatus, "код одноразовый")
	assert.Equal(t, problemBody(t, none), problemBody(t, used))

	// Конвейер приёма разрешает привязанное устройство.
	var out strings.Builder
	require.NoError(t, run(context.Background(), []string{"device", "resolve", "--id", deviceID}, &out))
	assert.Equal(t, "true", field(t, out.String(), "valid"))
	assert.Equal(t, orgID, field(t, out.String(), "tenant_id"))

	// Чужая организация: карточка устройства — 404, как несуществующая.
	otherOrg, otherToken := createOrgWithToken(t, a, base, uuid.New())
	otherDevices := base + "/api/v1/organizations/" + otherOrg + "/devices/"
	fStatus, foreign := bearer(t, http.MethodGet, otherDevices+deviceID, otherToken, "")
	mStatus, missing := bearer(t, http.MethodGet, otherDevices+uuid.NewString(), otherToken, "")
	require.Equal(t, http.StatusNotFound, fStatus, foreign)
	require.Equal(t, http.StatusNotFound, mStatus, missing)
	assert.Equal(t, problemBody(t, missing), problemBody(t, foreign))
	cStatus, cross := bearer(t, http.MethodGet, devices+"/"+deviceID, otherToken, "")
	assert.Equal(t, http.StatusNotFound, cStatus, "организация пути не из токена — 404")
	assert.Equal(t, problemBody(t, missing), problemBody(t, cross))

	// TC-FR15-01: у организации 1 устройство из 5 — ещё три служебной
	// регистрацией и четвёртое привязкой; шестое — 429.
	for i := range 3 {
		require.NoError(t, run(context.Background(), []string{"device", "register",
			"--tenant", orgID, "--serial", fmt.Sprintf("US302-R%d", i)}, io.Discard))
	}
	status, body = bind(codes[1][0], codes[1][2])
	require.Equal(t, http.StatusCreated, status, body)
	extra := importBatch(t, "US302-6")
	status, body = bind(extra[0][0], extra[0][2])
	require.Equal(t, http.StatusTooManyRequests, status, body)
	p := problemBody(t, body)
	assert.Equal(t, "https://api.alveola.ru/problems/quota-exceeded", p["type"])
	assert.Equal(t, map[string]any{"resource": "devices", "current": float64(5), "limit": float64(5)}, p["quota"])

	// Наблюдатель привязывать не может.
	_, viewer := joinWithToken(t, a, base, orgID, token, "viewer")
	status, body = bearer(t, http.MethodPost, devices, viewer, fmt.Sprintf(`{"serialNumber":%q,"claimCode":%q}`, extra[0][0], extra[0][2]))
	assert.Equal(t, http.StatusForbidden, status, body)
}
