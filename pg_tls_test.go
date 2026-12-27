package services

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func pgMsg(typ byte, body ...byte) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{typ}, uint32(len(body)+4)), body...)
}

// fakePG speaks just enough of the protocol for a Ping. With a nil cfg it
// answers that it has no TLS. logins counts the clients that got as far as
// sending the user name.
func fakePG(t *testing.T, cfg *tls.Config) (port string, logins *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	logins = &atomic.Int32{}
	serve := func(c net.Conn) {
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 1024)
		if _, err := io.ReadFull(c, buf[:8]); err != nil { // SSLRequest
			return
		}
		if cfg == nil {
			_, _ = c.Write([]byte{'N'})
		} else {
			_, _ = c.Write([]byte{'S'})
			c = tls.Server(c, cfg)
		}
		// The startup message. Shorter is the goodbye go-pg sends on close.
		if n, _ := c.Read(buf); n < 8 {
			return
		}
		logins.Add(1)
		_, _ = c.Write(append(pgMsg('R', 0, 0, 0, 0), pgMsg('Z', 'I')...))
		if n, _ := c.Read(buf); n == 0 { // query
			return
		}
		_, _ = c.Write(append(pgMsg('C', []byte("SELECT 1\x00")...), pgMsg('Z', 'I')...))
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port), logins
}

func certPEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func otherCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return certPEM(der)
}

func TestPGServerCertificate(t *testing.T) {
	// The test certificate of httptest: its own CA, valid for 127.0.0.1 but
	// not for localhost.
	hs := httptest.NewTLSServer(nil)
	defer hs.Close()
	withTLS := &tls.Config{Certificates: hs.TLS.Certificates}
	ca, other := certPEM(hs.Certificate().Raw), otherCA(t)

	for _, tc := range []struct {
		name, host, ssl, ca string
		server              *tls.Config
		wantErr             string
	}{
		{"known CA, right host", "127.0.0.1", "true", ca, withTLS, ""},
		{"known CA in a bundle", "127.0.0.1", "true", other + ca, withTLS, ""},
		{"CA turns TLS on by itself", "127.0.0.1", "", ca, withTLS, ""},
		{"unknown CA", "127.0.0.1", "true", other, withTLS, "x509"},
		{"certificate of another host", "localhost", "true", ca, withTLS, "x509"},
		{"server without TLS", "127.0.0.1", "", ca, nil, "SSL is not enabled"},
		{"no CA: not checked, as before", "localhost", "true", "", withTLS, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port, logins := fakePG(t, tc.server)
			t.Setenv("PG_SSL", tc.ssl)
			t.Setenv("PG_SSL_CA", tc.ca)
			s, err := newPGFromCLI("--postgres-host", tc.host, "--postgres-port", port, "--postgres-min-idle-conns", "0")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			err = s.Get().Ping(context.Background())
			if tc.wantErr == "" {
				if err != nil || logins.Load() != 1 {
					t.Fatalf("err = %v, logins = %d, want a working connection", err, logins.Load())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
			if logins.Load() != 0 {
				t.Error("the client went on to log in to a server it should not trust")
			}
		})
	}
}

// A CA that cannot be read must stop the service at start, not leave the
// check off, nor be dropped from a bundle until the day it is needed.
func TestPGSSLCARejectsBadValue(t *testing.T) {
	const notDER = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"
	good := otherCA(t)
	cut := good[:len(good)/2] + "\n"
	for _, v := range []string{"/etc/ssl/ca.pem", " ", notDER, cut, good + notDER, notDER + good, good + cut, cut + good} {
		t.Setenv("PG_SSL_CA", v)
		if _, err := newPGFromCLI(); err == nil || !strings.Contains(err.Error(), "postgres-ssl-ca") {
			t.Errorf("%q: err = %v, want a parse error naming the flag", v, err)
		}
	}
}
