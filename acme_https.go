package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

type acmeOptions struct {
	directory string
	email     string
}

func loadACMEOptions() (acmeOptions, error) {
	var options acmeOptions
	if os.Getenv("NX_OPT_ACME_TERMS") != "true" {
		return options, errors.New("accept the ACME service terms to request automatic HTTPS certificates")
	}
	options.email = os.Getenv("NX_OPT_ACME_EMAIL")
	if options.email != "" {
		address, err := mail.ParseAddress(options.email)
		if err != nil || address.Name != "" || address.Address != options.email {
			return options, errors.New("NX_OPT_ACME_EMAIL must be a single email address")
		}
	}
	options.directory = optionOr("NX_OPT_ACME_DIRECTORY", autocert.DefaultACMEDirectory)
	directory, err := url.Parse(options.directory)
	if err != nil || directory.Scheme != "https" || directory.Hostname() == "" ||
		directory.User != nil || directory.RawQuery != "" || directory.ForceQuery || strings.Contains(options.directory, "#") {
		return options, errors.New("NX_OPT_ACME_DIRECTORY must be an HTTPS URL without credentials, query or fragment")
	}
	return options, nil
}

func managedACMETLS(manager *autocert.Manager, host, challengeHost string) *tls.Config {
	config := manager.TLSConfig()
	config.MinVersion = tls.VersionTLS12
	config.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		name := strings.ToLower(hello.ServerName)
		if name != host && !(challengeHost != "" && name == challengeHost &&
			len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == acme.ALPNProto) {
			return nil, errors.New("TLS server name is not configured on this listener")
		}
		return manager.GetCertificate(hello)
	}
	if challengeHost == "" {
		// The ACME validator connects to port 443, where WEB can serve its challenge.
		config.NextProtos = []string{"h2", "http/1.1"}
	}
	return config
}

func serveManagedACME(ctx context.Context, config runtimeConfig, stateDir string, admin http.Handler) error {
	webHost := config.telemt.webHost
	// Keep the ACME account and certificates separate for each issuer.
	issuer := sha256.Sum256([]byte(config.acme.directory))
	cache := filepath.Join(stateDir, fmt.Sprintf("acme-%x", issuer))
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return fmt.Errorf("could not prepare the ACME certificate cache: %w", err)
	}
	manager := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		Email:      config.acme.email,
		Cache:      autocert.DirCache(cache),
		HostPolicy: autocert.HostWhitelist(config.publicHost, webHost),
		Client:     &acme.Client{DirectoryURL: config.acme.directory},
	}
	const webBind = "0.0.0.0:443"
	servers := []struct {
		bind   string
		server *http.Server
	}{
		{"0.0.0.0:80", &http.Server{
			Handler: manager.HTTPHandler(http.NotFoundHandler()), ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
		}},
		{config.bind, &http.Server{
			Handler: admin, TLSConfig: managedACMETLS(manager, config.publicHost, ""),
			ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Minute,
			IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
		}},
		{webBind, managedWEBServer(config, managedACMETLS(manager, webHost, config.publicHost))},
	}
	// Bind every required port before incoming HTTPS can trigger certificate issuance.
	listeners := make([]net.Listener, 0, len(servers))
	for _, entry := range servers {
		listener, err := net.Listen("tcp", entry.bind)
		if err != nil {
			return fmt.Errorf("could not bind managed Telemt port %s: %w", entry.bind, err)
		}
		defer listener.Close()
		listeners = append(listeners, listener)
	}
	results := make(chan error, len(servers))
	for index, entry := range servers {
		listener := listeners[index]
		go func() {
			var err error
			if entry.server.TLSConfig == nil {
				err = entry.server.Serve(listener)
			} else {
				err = entry.server.ServeTLS(listener, "", "")
			}
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			results <- err
		}()
	}
	var result error
	remaining := len(servers)
	select {
	case result = <-results:
		remaining--
	case <-ctx.Done():
	}
	shutdownCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	for _, entry := range servers {
		if err := entry.server.Shutdown(shutdownCtx); err != nil {
			_ = entry.server.Close()
		}
	}
	for range remaining {
		result = errors.Join(result, <-results)
	}
	return result
}
