package stepca

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"math/big"
	"time"

	"alveola/internal/device/provisioning/app/pki"
	"alveola/internal/device/provisioning/domain"
)

// Authority — удостоверяющий центр для выпуска (pki.CertificateAuthority)
// поверх клиента: отказ центра — pki.ErrCARejected, причина отзыва —
// код RFC 5280 (domain.RevocationReason.CRLReasonCode).
type Authority struct{ c *Client }

// NewAuthority возвращает центр выпуска.
func NewAuthority(c *Client) Authority { return Authority{c: c} }

var _ pki.CertificateAuthority = Authority{}

// Sign — pki.CertificateAuthority.
func (a Authority) Sign(ctx context.Context, csr *x509.CertificateRequest, subject string, ttl time.Duration) (pki.Signed, error) {
	iss, err := a.c.Sign(ctx, csr, subject, ttl)
	if err != nil {
		return pki.Signed{}, mapErr(err)
	}
	return pki.Signed{Certificate: iss.Certificate, Chain: iss.Chain}, nil
}

// Revoke — pki.CertificateAuthority.
func (a Authority) Revoke(ctx context.Context, serial *big.Int, reason domain.RevocationReason) error {
	return mapErr(a.c.Revoke(ctx, serial, reason.CRLReasonCode(), string(reason)))
}

func mapErr(err error) error {
	if errors.Is(err, ErrRejected) {
		return fmt.Errorf("%w: %w", pki.ErrCARejected, err)
	}
	return err
}
