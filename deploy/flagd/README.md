# deploy/flagd

Признаки функциональности по организации (R1.8.3;
`13a-technology-stack.md`, раздел 11.2): служба flagd отдельным процессом,
приложение спрашивает её клиентом OpenFeature по протоколу OFREP
(`flags.ofrep_url`, порт 8016). Признак вычисляется для организации:
контекст оценки — `targetingKey` и атрибут `tenantId` с её
идентификатором.

`flags.json` — файл признаков dev и начальное содержимое ConfigMap
`flagd-flags` кластера. Признаки:

| Признак | Тип | По умолчанию | Что включает |
|---|---|---|---|
| `corporate-sso` | логический | выключен | Вход через корпоративный провайдер идентификации организации (FR-3, US-102): настройка федерации (`GET/PUT /organizations/{orgId}/sso`) и вход с `idpAlias`. Нужен ещё тариф Enterprise |

## Включить вход через корпоративный SSO организации

Организация добавляется в перечень правила признака — массив во втором
аргументе `in`:

```json
"targeting": {
  "if": [
    { "in": [ { "var": "tenantId" }, ["0199c0a0-7b1e-7c3a-9d6e-2f1a4b5c6d7e"] ] },
    "on",
    "off"
  ]
}
```

**dev** — правка `deploy/flagd/flags.json`: flagd перечитывает файл сам
(опрос изменения файла, секунды), перезапуск не нужен.

**staging и prod** — ConfigMap `flagd-flags` (ключ `flags.json`), который
создаёт `deploy/staging/install.sh` и больше не трогает:

```sh
kubectl -n gateway get configmap flagd-flags -o jsonpath='{.data.flags\.json}' > flags.json
# правка перечня организаций признака corporate-sso
kubectl -n gateway create configmap flagd-flags --from-file=flags.json=flags.json \
    --dry-run=client -o yaml | kubectl apply -f -
```

kubelet обновляет смонтированный ConfigMap за минуту, flagd подхватывает
файл без перезапуска. Проверка — оценка признака из пода приложения либо
через `kubectl port-forward svc/alveola-flagd 8016`:

```sh
curl -s -X POST http://localhost:8016/ofrep/v1/evaluate/flags/corporate-sso \
    -H 'Content-Type: application/json' \
    -d '{"context":{"targetingKey":"<tenant_id>","tenantId":"<tenant_id>"}}'
# {"value":true,"key":"corporate-sso","reason":"TARGETING_MATCH","variant":"on",…}
```

Выключение — удаление организации из перечня. Федерированные сессии
организации завершаются при следующем обновлении токена (не дольше срока
токена доступа), новые входы через её провайдера не допускаются;
настройки провайдера сохраняются.

Ошибка в файле (неразбираемый JSON, нарушение схемы flagd) — flagd
оставляет прежние правила и пишет ошибку в журнал; отказ службы —
вход через провайдера отвечает 503, а не допускается.
