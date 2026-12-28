package database_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/alonecandies/golwarc/database"
)

func TestNewPostgreSQLClient_SendsLoginUnchanged(t *testing.T) {
	t.Setenv("PGPASSFILE", os.DevNull) // the driver looks there for a missing password
	for name, cfg := range map[string]database.PostgreSQLConfig{
		"no password":        {User: "ann", Database: "crawl"},
		"special characters": {User: "ann o'neil", Password: `a b'c\d=e`, Database: `crawl 'data\`},
	} {
		t.Run(name, func(t *testing.T) {
			// The server asks for the password in clear text
			packets := loginPackets(t, "R\x00\x00\x00\x08\x00\x00\x00\x03", func(host string, port int) error {
				cfg.Host, cfg.Port = host, port
				_, err := database.NewPostgreSQLClient(cfg)
				return err
			})
			for field, want := range map[string]string{
				"user":     "user\x00" + cfg.User + "\x00",
				"database": "database\x00" + cfg.Database + "\x00",
				"password": string([]byte{'p', 0, 0, 0, byte(len(cfg.Password) + 5)}) + cfg.Password + "\x00",
				"timezone": "timezone\x00UTC\x00",
			} {
				if !bytes.Contains(packets, []byte(want)) {
					t.Errorf("%s did not arrive, want %q in %q", field, want, packets)
				}
			}
		})
	}
}
