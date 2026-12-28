package database_test

import (
	"bytes"
	"net"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/database"
)

// loginPackets connects a client to a server that hangs up without ever accepting
// the login, and returns what the client sent: its handshake and, if the server has
// a request to send, the answer to that.
func loginPackets(t *testing.T, request string, open func(host string, port int) error) []byte {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	sent := make(chan []byte, 1)
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			buf := make([]byte, 4096)
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			n, _ := conn.Read(buf)
			if request != "" {
				_, _ = conn.Write([]byte(request))
				answered, _ := conn.Read(buf[n:])
				n += answered
			}
			select {
			case sent <- buf[:n]:
			default:
			}
			_ = conn.Close()
		}
	}()

	if err = open("127.0.0.1", ln.Addr().(*net.TCPAddr).Port); err == nil {
		t.Fatal("expected an error from a server that hangs up")
	}
	select {
	case packet := <-sent:
		return packet
	case <-time.After(5 * time.Second):
		t.Fatalf("server was never dialed; constructor failed with: %v", err)
		return nil
	}
}

// A DSN the driver cannot parse fails before any connection is made, and a
// value that is not escaped reaches the server changed or cut off.
func TestNewClickHouseClient_SendsLoginUnchanged(t *testing.T) {
	cfg := database.ClickHouseConfig{User: "ann+bob", Password: "a+b&c%41#d e=?/", Database: "crawl&data"}
	packet := loginPackets(t, "", func(host string, port int) error {
		cfg.Host, cfg.Port = host, port
		_, err := database.NewClickHouseClient(cfg)
		return err
	})
	for _, value := range []string{cfg.User, cfg.Password, cfg.Database} {
		// The protocol writes a string as its length followed by its bytes.
		if !bytes.Contains(packet, append([]byte{byte(len(value))}, value...)) {
			t.Errorf("handshake does not contain %q: %q", value, packet)
		}
	}
}
