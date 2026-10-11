package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	webpush "github.com/SherClockHolmes/webpush-go"
)

// webpushCmd — служебные операции канала Web Push (R0.8.6):
//
//	alveola webpush keys   породить пару ключей VAPID сервера приложения
//
// Пара печатается строками переменных окружения: публичный ключ — в
// values чарта (webpush.vapid_public_key) или .env, закрытый — только в
// Secret (ALVEOLA_WEBPUSH__VAPID_PRIVATE_KEY). Смена пары делает
// недействительными все подписки браузеров: они созданы под прежний
// публичный ключ, и служба push отвергнет сообщения, подписанные новым.
func webpushCmd(_ context.Context, args []string, stdout io.Writer) error {
	if len(args) != 1 || args[0] != "keys" {
		return errors.New("использование: alveola webpush keys")
	}
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return fmt.Errorf("webpush: пара ключей VAPID: %w", err)
	}
	_, err = fmt.Fprintf(stdout, "ALVEOLA_WEBPUSH__VAPID_PUBLIC_KEY=%s\nALVEOLA_WEBPUSH__VAPID_PRIVATE_KEY=%s\n", pub, priv)
	return err
}
