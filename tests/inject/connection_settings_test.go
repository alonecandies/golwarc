package inject_test

import (
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alonecandies/golwarc/configs"
	"github.com/alonecandies/golwarc/inject"
	"github.com/alonecandies/golwarc/tests/testcert"
)

// These tests check on the wire that the connection settings of the config file
// reach the clients. The servers run in the test process, so they need no service.

// writeConfig returns the path of a config file with the given content. The file
// must load: NewContainer would otherwise use its defaults, which are on localhost.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := configs.LoadConfig(path); err != nil {
		t.Fatal(err)
	}
	return path
}

func newContainer(t *testing.T, config string) *inject.Container {
	t.Helper()
	container, err := inject.NewContainer(writeConfig(t, config))
	if err != nil {
		t.Fatalf("NewContainer() error = %v", err)
	}
	t.Cleanup(func() { container.Close() })
	return container
}

// serve accepts connections on a free port. first returns what handle found out
// about the first one.
func serve(t *testing.T, handle func(conn net.Conn) (string, error)) (port int, first func() string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })

	results := make(chan string, 1)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.SetDeadline(time.Now().Add(10 * time.Second))
			result, err := handle(conn)
			if err != nil {
				result = "error: " + err.Error()
			}
			select {
			case results <- result:
			default:
			}
			conn.Close()
		}
	}()

	return listener.Addr().(*net.TCPAddr).Port, func() string {
		select {
		case result := <-results:
			return result
		case <-time.After(10 * time.Second):
			return "no connection"
		}
	}
}

// The server accepts only clients that show a certificate of its own CA, so every
// part of the tls section has to arrive.
func TestNewContainer_RedisTLS(t *testing.T) {
	files := testcert.New(t)
	server := miniredis.NewMiniRedis()
	if err := server.StartTLS(files.ServerConfig(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)

	container := newContainer(t, fmt.Sprintf(`
cache:
  redis:
    addr: %q
    tls:
      enabled: true
      ca_cert: %q
      client_cert: %q
      client_key: %q
`, server.Addr(), files.CACert, files.ClientCert, files.ClientKey))

	if container.RedisClient == nil {
		t.Fatal("no Redis client: the TLS settings did not reach it")
	}
	if err := container.RedisClient.Ping(); err != nil {
		t.Errorf("Ping() error = %v", err)
	}
}

// mysqlGreeting is the first packet of a MySQL server that offers TLS
const mysqlGreeting = "\x0a8.0.0\x00" + // protocol and server version
	"\x01\x00\x00\x00" + "12345678\x00" + // connection id, first part of the salt
	"\x00\x8a" + "\x21" + "\x02\x00" + "\x08\x00" + // capabilities (low), charset, status, capabilities (high)
	"\x15" + "\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00" + "123456789012\x00" + // salt length, reserved, rest of the salt
	"mysql_native_password\x00"

func writeMySQLPacket(conn net.Conn, sequence byte, payload string) error {
	_, err := conn.Write(append([]byte{byte(len(payload)), 0, 0, sequence}, payload...))
	return err
}

func readMySQLPacket(conn net.Conn) (string, error) {
	header := make([]byte, 4)
	if _, err := io.ReadFull(conn, header); err != nil {
		return "", err
	}
	payload := make([]byte, int(header[0])|int(header[1])<<8|int(header[2])<<16)
	_, err := io.ReadFull(conn, payload)
	return string(payload), err
}

func TestNewContainer_MySQLTLS(t *testing.T) {
	files := testcert.New(t)
	serverTLS := files.ServerConfig(t)
	port, first := serve(t, func(conn net.Conn) (string, error) {
		if err := writeMySQLPacket(conn, 0, mysqlGreeting); err != nil {
			return "", err
		}
		answer, err := readMySQLPacket(conn)
		if err != nil {
			return "", err
		}
		// A client that wants TLS sends its login only up to the user name (32 bytes)
		if len(answer) != 32 {
			return "login without TLS", nil
		}
		return "TLS", tls.Server(conn, serverTLS).Handshake()
	})

	newContainer(t, fmt.Sprintf(`
database:
  mysql:
    host: 127.0.0.1
    port: %d
    user: crawler
    database: crawl
    tls:
      enabled: true
      ca_cert: %q
      client_cert: %q
      client_key: %q
`, port, files.CACert, files.ClientCert, files.ClientKey))

	if got := first(); got != "TLS" {
		t.Errorf("MySQL connection: %s, want TLS", got)
	}
}

func TestNewContainer_MySQLCharset(t *testing.T) {
	port, first := serve(t, func(conn net.Conn) (string, error) {
		if err := writeMySQLPacket(conn, 0, mysqlGreeting); err != nil {
			return "", err
		}
		if _, err := readMySQLPacket(conn); err != nil {
			return "", err
		}
		if err := writeMySQLPacket(conn, 2, "\x00\x00\x00\x02\x00\x00\x00"); err != nil { // login accepted
			return "", err
		}
		return readMySQLPacket(conn)
	})

	newContainer(t, fmt.Sprintf(`
database:
  mysql:
    host: 127.0.0.1
    port: %d
    user: crawler
    database: crawl
    charset: latin1
`, port))

	if got, want := first(), "\x03SET NAMES latin1"; got != want {
		t.Errorf("first MySQL command = %q, want %q", got, want)
	}
}

func TestNewContainer_PostgreSQLSettings(t *testing.T) {
	tests := []struct {
		name     string
		settings string
		want     string
	}{
		// A client that wants TLS asks for it (request code 80877103) before it
		// sends anything else, a plaintext one starts with its parameters
		{"sslmode", "sslmode: require", "\x04\xd2\x16\x2f"},
		{"timezone", "timezone: Asia/Tokyo", "\x00Asia/Tokyo\x00"},
		{"defaults", "", "\x00UTC\x00"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			port, first := serve(t, func(conn net.Conn) (string, error) {
				var length uint32
				if err := binary.Read(conn, binary.BigEndian, &length); err != nil {
					return "", err
				}
				message := make([]byte, length-4)
				_, err := io.ReadFull(conn, message)
				return string(message), err
			})

			newContainer(t, fmt.Sprintf(`
database:
  postgresql:
    host: 127.0.0.1
    port: %d
    user: crawler
    password: secret
    database: crawl
    %s
`, port, tt.settings))

			if got := first(); !strings.Contains(got, tt.want) {
				t.Errorf("first PostgreSQL message = %q, want it to contain %q", got, tt.want)
			}
		})
	}
}

func TestNewContainer_TLSCannotBeSetUp(t *testing.T) {
	tests := []struct {
		name   string
		config string
		want   string
	}{
		{"redis", `
cache:
  redis:
    addr: 127.0.0.1:1
    tls:
      enabled: true
      ca_cert: missing.pem
`, "Redis"},
		{"mysql", `
database:
  mysql:
    host: 127.0.0.1
    port: 1
    tls:
      enabled: true
      ca_cert: missing.pem
`, "MySQL"},
		// PostgreSQLClient takes its TLS settings from sslmode only
		{"postgresql", `
database:
  postgresql:
    host: 127.0.0.1
    port: 1
    tls:
      enabled: true
`, "sslmode"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			container, err := inject.NewContainer(writeConfig(t, tt.config))
			if err == nil {
				container.Close()
				t.Fatal("NewContainer() error = nil, want one: TLS is asked for and not available")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("NewContainer() error = %q, want it to mention %q", err, tt.want)
			}
		})
	}
}

// A service without an address is not used, so its TLS settings do not matter
func TestNewContainer_TLSOfUnusedService(t *testing.T) {
	newContainer(t, `
cache:
  redis:
    addr: ""
    tls:
      enabled: true
      ca_cert: missing.pem
`)
}
