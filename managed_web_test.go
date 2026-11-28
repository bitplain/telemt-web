package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestManagedWEBPreservesCarrierRequestAndReplacesForwardingHeaders(t *testing.T) {
	const host = "proxy.example.net"
	const target = "/api/v1/%64own?bridge=a%2Fb&lane=1;extra=2"
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "carrier payload" {
			t.Errorf("unexpected upstream body: %q %v", body, err)
		}
		if r.Host != host || r.RequestURI != target || r.Proto != "HTTP/1.1" {
			t.Errorf("unexpected upstream request: %s %s %s", r.Host, r.RequestURI, r.Proto)
		}
		for key, want := range map[string]string{
			"Authorization": "Bearer test-session", "Content-Type": "application/octet-stream",
			"X-Down-Cursor": "7", "X-Lane-Id": "2", "X-Forwarded-For": "192.0.2.50",
			"Forwarded": "", "X-Forwarded-Proto": "http",
		} {
			if r.Header.Get(key) != want {
				t.Errorf("upstream did not receive the expected %s header", key)
			}
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "carrier response")
	}))
	defer upstream.Close()
	origin, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := managedWEBProxy(host, origin)
	invalid := httptest.NewRequest(http.MethodGet, "http://other.example.org/", nil)
	denied := httptest.NewRecorder()
	proxy.ServeHTTP(denied, invalid)
	if denied.Code != http.StatusNotFound || calls.Load() != 0 {
		t.Fatal("WEB forwarded a different Host to Telemt")
	}
	request := httptest.NewRequest(http.MethodPost, "http://"+host+":443"+target, strings.NewReader("carrier payload"))
	request.RemoteAddr = "192.0.2.50:12345"
	request.Header.Set("Authorization", "Bearer test-session")
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("X-Lane-ID", "2")
	request.Header.Set("X-Down-Cursor", "7")
	request.Header.Set("Forwarded", "for=spoofed")
	request.Header.Set("X-Forwarded-For", "198.51.100.27, 198.51.100.57")
	request.Header.Set("X-Forwarded-Proto", "spoofed")
	result := httptest.NewRecorder()
	proxy.ServeHTTP(result, request)
	if calls.Load() != 1 || result.Code != http.StatusAccepted || result.Body.String() != "carrier response" {
		t.Fatalf("WEB proxy status = %d, calls = %d", result.Code, calls.Load())
	}
}

func TestManagedWEBRelaysUpgradeAndTraffic(t *testing.T) {
	const host = "proxy.example.net"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host || r.Header.Get("Upgrade") != "websocket" || r.Header.Get("Authorization") != "Bearer test-session" {
			t.Error("WEB upstream did not receive valid upgrade headers")
			http.Error(w, "bad upgrade", http.StatusBadRequest)
			return
		}
		connection, stream, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer connection.Close()
		_ = connection.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := fmt.Fprint(stream, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"); err != nil {
			t.Error(err)
			return
		}
		if err := stream.Flush(); err != nil {
			t.Error(err)
			return
		}
		ping := make([]byte, 4)
		if _, err := io.ReadFull(stream, ping); err != nil || string(ping) != "ping" {
			t.Errorf("unexpected upgraded request: %q %v", ping, err)
			return
		}
		_, _ = fmt.Fprint(stream, "pong")
		if err := stream.Flush(); err != nil {
			t.Error(err)
		}
	}))
	defer upstream.Close()
	origin, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewTLSServer(managedWEBProxy(host, origin))
	defer proxy.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/api/v1/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = host
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Authorization", "Bearer test-session")
	result, err := proxy.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Body.Close()
	stream, writable := result.Body.(io.ReadWriter)
	if result.StatusCode != http.StatusSwitchingProtocols || !writable {
		t.Fatalf("WEB did not bridge the protocol upgrade: status %d", result.StatusCode)
	}
	if _, err := io.WriteString(stream, "ping"); err != nil {
		t.Fatal(err)
	}
	pong := make([]byte, 4)
	if _, err := io.ReadFull(stream, pong); err != nil || string(pong) != "pong" {
		t.Fatalf("unexpected upgraded response: %q %v", pong, err)
	}
}

func TestManagedTelemtRequiresWriteAccess(t *testing.T) {
	for _, tc := range []struct {
		name      string
		data      string
		writeable bool
	}{
		{"write access", `{"status":"ok","read_only":false}`, true},
		{"read-only API", `{"status":"ok","read_only":true}`, false},
		{"missing flag", `{"status":"ok"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/health" || r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer test-auth" {
					t.Error("unexpected request to check Telemt write availability")
				}
				fmt.Fprintf(w, `{"ok":true,"revision":"test","data":%s}`, tc.data)
			}))
			defer server.Close()
			client := newTelemt(server.URL, "Bearer test-auth", "proxy.example.net")
			err := client.checkWriteAccess(context.Background())
			if (err == nil) != tc.writeable {
				t.Fatalf("write check = %v, want success = %v", err, tc.writeable)
			}
		})
	}
}
