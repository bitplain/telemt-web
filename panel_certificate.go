package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"time"

	"github.com/nx-panel/addon-kit/web"
)

const maxCertificatePEM = 1 << 20

func validateAdminCertificate(certPEM []byte, host string, now time.Time) error {
	chain := bytes.TrimSpace(certPEM)
	block, _ := pem.Decode(chain)
	if !bytes.HasPrefix(chain, []byte("-----BEGIN CERTIFICATE-----")) || block == nil || block.Type != "CERTIFICATE" {
		return errors.New("admin certificate is not a PEM certificate")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return errors.New("admin certificate could not be parsed")
	}
	if err := leaf.VerifyHostname(host); err != nil {
		return errors.New("admin certificate does not cover the host in NX_OPT_PUBLIC_URL")
	}
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return errors.New("admin certificate is not currently valid")
	}
	return nil
}

func checkAdminCertificateFile(path string) error {
	origin, err := adminOrigin(os.Getenv("NX_OPT_PUBLIC_URL"))
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("admin certificate file is not readable")
	}
	file, err := os.Open(path)
	if err != nil {
		return errors.New("admin certificate file is not readable")
	}
	defer file.Close()
	certPEM, err := io.ReadAll(io.LimitReader(file, maxCertificatePEM+1))
	if err != nil || len(certPEM) > maxCertificatePEM {
		return errors.New("admin certificate file is unreadable or too large")
	}
	return validateAdminCertificate(certPEM, origin.Hostname(), time.Now())
}

type adminCertificateSource struct {
	source web.CertSource
	host   string
}

func (s adminCertificateSource) PanelCertificate(ctx context.Context, have string) ([]byte, []byte, error) {
	certPEM, keyPEM, err := s.source.PanelCertificate(ctx, have)
	if err != nil || certPEM == nil {
		// The panel sends no PEM when the current cached certificate matches.
		return certPEM, keyPEM, err
	}
	if err := validateAdminCertificate(certPEM, s.host, time.Now()); err != nil {
		return nil, nil, err
	}
	return certPEM, keyPEM, nil
}
