package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/nx-panel/addon-kit/web"
)

var managedWEBHealthClient = &http.Client{
	Transport: &http.Transport{
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 16 << 10,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Timeout:       time.Second,
}

func (config runtimeConfig) checkHealth(ctx context.Context) error {
	if err := config.telemt.checkHealth(ctx); err != nil {
		return err
	}
	if config.webUpstream == nil {
		return nil
	}

	// A plain GET to the managed vhost serves the installer's local static site.
	// Without a bridge query or credentials, the request cannot open a carrier.
	unavailable := errors.New("Telemt WEB upstream is unavailable")
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, config.webUpstream.String()+"/", nil)
	if err != nil {
		return unavailable
	}
	request.Host = config.telemt.webHost
	request.Header.Set("X-Forwarded-For", "127.0.0.1")
	response, err := managedWEBHealthClient.Do(request)
	if err != nil {
		return unavailable
	}
	defer response.Body.Close()

	unexpected := errors.New("Telemt WEB upstream returned an unexpected response")
	if response.StatusCode != http.StatusOK {
		return unexpected
	}
	const bodyLimit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(response.Body, bodyLimit+1))
	if err != nil {
		return unavailable
	}
	if len(body) > bodyLimit || !bytes.Contains(body, []byte("Site available")) {
		return unexpected
	}
	return nil
}

func managedWEBProxy(host string, upstream *url.URL) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(upstream)
			request.Out.Host = host
			// Telemt uses the exact request target for bridge authentication.
			request.Out.URL.RawQuery = request.In.URL.RawQuery
			request.SetXForwarded()
		},
		Transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			ResponseHeaderTimeout: 65 * time.Second,
			DisableCompression:    true,
			// Avoid automatically retrying a carrier request on a reused connection.
			DisableKeepAlives: true,
		},
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "Telemt WEB is unavailable", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if !strings.EqualFold(request.Host, host) && !strings.EqualFold(request.Host, host+":443") {
			http.NotFound(w, request)
			return
		}
		proxy.ServeHTTP(w, request)
	})
}

func serveManagedHTTPS(ctx context.Context, panelTLS *web.TLS, config runtimeConfig, admin http.Handler) error {
	// The SDK's admin Serve call starts the refresh worker. The WEB listener
	// uses Config on the same instance, so both serve the same renewed pair.
	tlsConfig, err := panelTLS.Config()
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", managedWebPort))
	if err != nil {
		return fmt.Errorf("could not start Telemt WEB HTTPS on TCP %d: %w", managedWebPort, err)
	}
	defer listener.Close()

	server := managedWEBServer(config, tlsConfig)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, 2)
	go func() {
		results <- panelTLS.Serve(runCtx, config.bind, admin)
	}()
	go func() {
		err := server.ServeTLS(listener, "", "")
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		results <- err
	}()

	first := <-results
	cancel()
	shutdownCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
	}
	return errors.Join(first, <-results)
}

func managedWEBServer(config runtimeConfig, tlsConfig *tls.Config) *http.Server {
	return &http.Server{
		Handler:           managedWEBProxy(config.telemt.webHost, config.webUpstream),
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
}
