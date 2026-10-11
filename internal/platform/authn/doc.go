// Package authn — проверка токенов OIDC Keycloak и субъект запроса
// Principal (00-conventions.md, раздел 9; C4 L4 10a/04-authn-middleware.puml,
// 10g/06-mfa-claim-verifier.puml; FR-4, FR-2a).
//
//   - Authenticator.Verify — подпись (JWKS поставщика, алгоритмы RS256 и
//     ES256 перечнем, перезапрос ключей не чаще раза в 5 минут),
//     издатель (одна из двух областей: клиентская и alveola-platform),
//     адресат, срок; утверждения tenant_id, role (только для
//     отображения), acr, amr, auth_time;
//   - StepUpPolicy.Check — подтверждение вторым фактором по acr либо amr
//     с предельной давностью auth_time; нарушение —
//     apperr.StepUpRequired с параметрами повторного входа (RFC 9470);
//   - Middleware, RequireStepUp — то же для httpx;
//   - WithPrincipal, FromContext — субъект в контексте запроса.
//
// Пароли платформа не проверяет нигде (NFR-SEC-4): только подпись
// токена, выданного Keycloak.
package authn
