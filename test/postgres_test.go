//go:build integration

package test

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPostgres is opt-in: it pulls the public image twice. Use its own
// tools to test initialization, a TCP login, SQL and a clean shutdown.
// The second container starts on a new boot, with just the named volume.
func TestPostgres(t *testing.T) {
	ref := os.Getenv("TEST_POSTGRES")
	if ref == "" {
		t.Skip("run make test-postgres")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	key := rand.Text()
	for i := range 2 {
		m := boot(t, diskArgs(path)...)
		m.until(prompt)
		sql := "SELECT answer FROM capybara"
		env := ""
		if i == 0 {
			sql = "CREATE TABLE capybara AS SELECT 6*7 AS answer; " + sql
			env = "-e POSTGRES_PASSWORD=" + key + " "
		}
		// TCP becomes available after the entrypoint's temporary server stops.
		const script = `docker-entrypoint.sh postgres & db=$!; ` +
			`until pg_isready -q -h 127.0.0.1 -U postgres; do kill -0 $db; sleep 1; done; ` +
			`psql -XqAtw -P pager=off -h 127.0.0.1 -U postgres -v ON_ERROR_STOP=1 -c "%s"; ` +
			`kill -INT $db; wait $db`
		m.send(fmt.Sprintf("timmy run --rm -it --name db%d -v pgdata:/var/lib/postgresql %s-e PGPASSWORD=%s %s sh -ec '%s'", i, env, key, ref, fmt.Sprintf(script, sql)))
		got := m.until(prompt)
		if !strings.Contains(got, "\n42\n") || !strings.Contains(got, "database system is shut down") || !strings.Contains(got, "Roomette exited with status 0\n") {
			t.Fatalf("container %d: %s", i, strings.ReplaceAll(got, key, "..."))
		}
		t.Logf("container %d read 42 from %s", i, ref)
		m.stop()
	}
}
