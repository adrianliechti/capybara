//go:build integration

package test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Kill the whole VM while a write transaction is still open. Check the
// outer disk and private filesystem before letting SQLite recover.
func TestSQLite(t *testing.T) {
	elf := os.Getenv("TEST_SQLITE")
	if elf == "" {
		t.Skip("run make test-sqlite")
	}
	opts := ""
	switch mode := os.Getenv("TEST_WRITEBACK"); mode {
	case "":
	case "on", "off":
		opts = " writeback=" + mode
	default:
		t.Fatal("WRITEBACK must be on, off or empty")
	}
	for _, journal := range []string{"delete", "persist", "wal"} {
		t.Run(journal, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "disk.img")
			image(t, "create", path, "256")
			image(t, "import-image", path, "probe", elf)
			check := func(stage string) {
				image(t, "check", path)
				home := filepath.Join(dir, stage+".img")
				image(t, "export", path, "home", home)
				diskTool(t, "--native", "check", home)
			}
			start := func(action string) *machine {
				m := withDisk(t, path)
				if action == "cut" {
					m.expect("volume create home 128", "")
				}
				m.expect("write db.vm guest=native image=probe files=home cpus=4 memory=128"+opts+" arg="+journal+" arg="+action, "")
				m.send("start db")
				if log := m.until(prompt); !strings.Contains(log, "Started process") {
					t.Fatal(log)
				}
				return m
			}
			m := start("cut")
			m.send("attach db")
			log := m.until("committed transactions followed by uncommitted spill\n")
			if err := m.cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			m.cmd.Wait()
			check("cut")
			t.Log(log)
			rows := []int{32, 256}
			for _, line := range strings.Split(log, "\n") {
				var count, chunk, writes, pages, syncs int
				var ns, bytes int64
				if !strings.HasPrefix(line, "transactions ") {
					continue
				}
				_, err := fmt.Sscanf(line, "transactions %d rows %d ns %d writes %d aligned %d bytes %d syncs %d",
					&count, &chunk, &ns, &writes, &pages, &bytes, &syncs)
				if err != nil || len(rows) == 0 || chunk != rows[0] || count != 4096/chunk || ns <= 0 || writes <= 0 || syncs < count || pages < 0 || pages > writes || bytes <= 0 {
					t.Fatal("invalid transaction count or missing sync", line)
				}
				rows = rows[1:]
				t.Logf("%s %d rows per transaction, %.1f transactions/s", journal, chunk, 1e9*float64(count)/float64(ns))
			}
			if len(rows) != 0 {
				t.Fatal("missing transaction timings")
			}
			m = start("recover")
			exit := m.until(prompt)
			m.send("log db")
			recovered := m.until(prompt)
			if !strings.Contains(exit, "db exited with status 0") || !strings.Contains(recovered, "all transactions verified") {
				t.Fatalf("recovery failed\n%s\n%s", exit, recovered)
			}
			m.stop()
			check("recovered")
			t.Log("committed rows and rollback verified")
		})
	}
}
