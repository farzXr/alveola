<#-- Подвал карточки входа (R1.8.6): ссылка на политику обработки
     персональных данных. Подключается шаблоном keycloak.v2 на всех
     страницах входа, регистрации и восстановления доступа. -->
<#macro content>
<div class="${properties.kcLoginFooterBand!}">
  <div class="${properties.kcLoginFooterBandItem!}">
    <a id="alveola-privacy-policy" href="${properties.privacyPolicyUrl}" target="_blank" rel="noopener noreferrer">${msg("alveolaPrivacyPolicy")}</a>
  </div>
</div>
</#macro>
