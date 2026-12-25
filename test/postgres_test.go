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

// TestComposePostgres uses a separate client guest. pg_isready must pass
// against the final TCP listener, not the temporary initialization server.
func TestComposePostgres(t *testing.T) {
	ref := os.Getenv("TEST_POSTGRES")
	if ref == "" {
		t.Skip("run make test-postgres")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	key := rand.Text()
	putFile(t, path, ".env", "IMAGE="+ref+"\nPASSWORD="+key+"\n")
	putFile(t, path, "compose.yaml", `services:
  db:
    image: "${IMAGE}"
    environment:
      POSTGRES_PASSWORD: "${PASSWORD}"
    volumes: [pgdata:/var/lib/postgresql]
    healthcheck:
      test: [CMD, pg_isready, -q, -h, "127.0.0.1", -U, postgres]
      interval: 1s
      start_period: 60s
      start_interval: 1s
  client:
    image: "${IMAGE}"
    depends_on:
      db:
        condition: service_healthy
    environment:
      PGPASSWORD: "${PASSWORD}"
    command: [psql, -XqAtw, -P, pager=off, -h, db, -U, postgres, -v, ON_ERROR_STOP=1, -c, "CREATE TABLE IF NOT EXISTS capybara AS SELECT 6*7 AS answer; SELECT answer FROM capybara"]
volumes:
  pgdata: {}
`)
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	m.send("timmy compose up")
	log := m.until("client | 42")
	if !strings.Contains(log, "db | healthy") {
		t.Fatal(strings.ReplaceAll(log, key, "..."))
	}
	m.detach()
	waitCommand(t, m, "timmy compose ps", "client  exited")
	// This connects inside the same service, including the database
	// created through the project network by the separate client.
	m.ask(prompt, `timmy compose exec -T db psql -XqAtw -P pager=off -U postgres -c "SELECT answer FROM capybara"`, "\n42\n")
	m.expect("timmy compose down", "Stopping compose-default.\n")
	m.until("Roomette exited with status 0")
	m.until(prompt)
	m.ask(prompt, "timmy compose logs", "database system is shut down")
	m.stop()
}
