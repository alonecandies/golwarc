package libs_test

import (
	"crypto/tls"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alonecandies/golwarc/libs"
	"github.com/alonecandies/golwarc/tests/testcert"
)

func TestCreateTLSConfig_Disabled(t *testing.T) {
	for name, cfg := range map[string]*libs.TLSConfig{
		"nil":      nil,
		"disabled": {CACert: "/does/not/exist"},
	} {
		got, err := libs.CreateTLSConfig(cfg)
		if got != nil || err != nil {
			t.Errorf("%s: CreateTLSConfig() = %v, %v; want nil, nil", name, got, err)
		}
	}
}

// handshake connects to a server that requires a client certificate and reports
// whether data made it through in both directions.
func handshake(t *testing.T, files testcert.Files, clientCfg *tls.Config) error {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", files.ServerConfig(t))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("ok")) // fails when the client is not trusted
	}()

	conn, err := tls.Dial("tcp", ln.Addr().String(), clientCfg)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = io.ReadFull(conn, make([]byte, 2))
	return err
}

func TestCreateTLSConfig_MutualTLS(t *testing.T) {
	files := testcert.New(t)
	full := libs.TLSConfig{Enabled: true, CACert: files.CACert, ClientCert: files.ClientCert, ClientKey: files.ClientKey}

	cfg, err := libs.CreateTLSConfig(&full)
	if err != nil {
		t.Fatalf("CreateTLSConfig() error = %v", err)
	}
	if cfg.InsecureSkipVerify {
		t.Error("server verification must stay on unless asked for")
	}
	if err = handshake(t, files, cfg); err != nil {
		t.Errorf("handshake with configured CA and client cert failed: %v", err)
	}

	noCA := full
	noCA.CACert = ""
	cfg, err = libs.CreateTLSConfig(&noCA)
	if err != nil {
		t.Fatalf("CreateTLSConfig() error = %v", err)
	}
	if err = handshake(t, files, cfg); err == nil {
		t.Error("a server signed by an unknown CA must be rejected")
	}

	noCA.InsecureSkipVerify = true
	cfg, err = libs.CreateTLSConfig(&noCA)
	if err != nil {
		t.Fatalf("CreateTLSConfig() error = %v", err)
	}
	if err = handshake(t, files, cfg); err != nil {
		t.Errorf("InsecureSkipVerify was not applied: %v", err)
	}

	noClient := libs.TLSConfig{Enabled: true, CACert: files.CACert}
	cfg, err = libs.CreateTLSConfig(&noClient)
	if err != nil {
		t.Fatalf("CreateTLSConfig() error = %v", err)
	}
	if err := handshake(t, files, cfg); err == nil {
		t.Error("server requiring a client cert accepted a client without one")
	}
}

func TestCreateTLSConfig_BadFiles(t *testing.T) {
	files := testcert.New(t)
	junk := filepath.Join(t.TempDir(), "junk.pem")
	if err := os.WriteFile(junk, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		cfg  libs.TLSConfig
		want string
	}{
		{"missing CA", libs.TLSConfig{CACert: "/does/not/exist"}, "failed to read CA certificate"},
		{"unparsable CA", libs.TLSConfig{CACert: junk}, "failed to parse CA certificate"},
		{"missing client key", libs.TLSConfig{ClientCert: files.ClientCert, ClientKey: "/does/not/exist"}, "failed to load client certificate"},
		{"mismatched pair", libs.TLSConfig{ClientCert: files.ClientCert, ClientKey: files.ServerKey}, "failed to load client certificate"},
		{"certificate without key", libs.TLSConfig{ClientCert: files.ClientCert}, "client key"},
		{"key without certificate", libs.TLSConfig{ClientKey: files.ClientKey}, "client certificate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.cfg.Enabled = true
			got, err := libs.CreateTLSConfig(&tt.cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
			if got != nil {
				t.Error("no config may be returned together with an error")
			}
		})
	}
}
