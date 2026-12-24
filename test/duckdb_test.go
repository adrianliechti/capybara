//go:build integration

package test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runDuckDB(t *testing.T, path, args string) string {
	t.Helper()
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	free := m.free()
	m.expect("write duckdb.vm guest=native image=program files=database cpus=2 memory=512 env=NO_COLOR=1 "+args, "")
	m.send("start duckdb")
	if start := m.until(prompt); !strings.Contains(start, "Started process") {
		t.Fatal(start)
	}
	exit := m.until(prompt)
	m.send("log duckdb")
	log := m.until(prompt)
	if !strings.Contains(exit, "duckdb exited with status 0") {
		t.Fatalf("%s\n%s", exit, log)
	}
	if now := m.free(); now != free {
		t.Fatalf("DuckDB changed free memory from %d to %d KiB", free, now)
	}
	m.stop()
	return log
}

func TestDuckDB(t *testing.T) {
	elf := os.Getenv("TEST_DUCKDB")
	if elf == "" {
		t.Skip("run make test-duckdb")
	}
	dir := t.TempDir()
	path, files := filepath.Join(dir, "duckdb.img"), filepath.Join(dir, "database.img")
	image(t, "create", path, "256")
	if root := os.Getenv("TEST_DUCKDB_ROOT"); root != "" {
		diskTool(t, "--native", "create", files, "128", root)
	} else {
		diskTool(t, "create", files, "128")
	}
	image(t, "import-image", path, "program", elf)
	for _, name := range []string{"write.sql", "read.sql"} {
		image(t, "--native", "put", files, filepath.Join("native/duckdb", name), name)
	}
	image(t, "import", path, "database", files)
	const flags = "arg=/data.db arg=-csv arg=-noheader arg=-bail "
	log := runDuckDB(t, path, flags+"arg=-f arg=/write.sql")
	want := "v2.0.1\n100000,4999950000\n0,99995,49997.5\n1,99996,49998.5\n2,99997,49999.5\n3,99998,50000.5\n4,99999,50001.5\n100000,4999950000\n25,300\n42\n"
	if !strings.Contains(log, want) {
		t.Fatal(log)
	}
	t.Log(log)
	// A completely new boot must recover the table and both export formats.
	log = runDuckDB(t, path, flags+"arg=-readonly arg=-f arg=/read.sql")
	if !strings.Contains(log, "100000,4999950000\n100000,4999950000\n25,300\n25\n") {
		t.Fatal(log)
	}
	t.Log(log)
	// Boot the demo configuration, wait for the actual prompt and verify
	// that the shell echoes the query and uses the same database.
	image(t, "put", path, "native/duckdb/duckdb.vm", "duckdb.vm")
	const cli = "data D "
	console := func() *machine {
		t.Helper()
		m := boot(t, diskArgs(path)...)
		checkKernel(t, m.until(prompt))
		m.send("attach duckdb")
		if banner := m.until(cli); !strings.Contains(banner, "DuckDB v2.0.1") {
			t.Fatal(banner)
		}
		return m
	}
	m := console()
	const query = "SELECT sum(id) FROM items;"
	m.send(query)
	if result := m.until(cli); !strings.Contains(result, query+"\n") || !strings.Contains(result, "4999950000") {
		t.Fatal(result)
	}
	// Wait for execution to start before interrupting the query. Cancelling
	// a line of input would exercise a different path through the shell.
	m.send("SET enable_progress_bar=true; SET progress_bar_time=100;")
	if result := m.until(cli); strings.Contains(result, "Error") {
		t.Fatal(result)
	}
	m.send("SELECT sum(sin(i)) FROM range(1000000000000) AS r(i);")
	m.until(" 0% ")
	m.key(3)
	if result := m.until(cli); !strings.Contains(result, "^C") || strings.Contains(result, "sum(sin") {
		t.Fatal(result)
	}
	m.ask(cli, "SELECT 6*7;", "42")
	// Commit the table, leave another insert open and stop the emulator
	// before DuckDB can checkpoint on shutdown. The expected answers
	// do not appear in the echoed commands.
	m.ask(cli, "CREATE TABLE recovery AS SELECT 9000*1000 AS n; SELECT n FROM recovery;", "9000000")
	m.ask(cli, "BEGIN; INSERT INTO recovery VALUES (17); SELECT sum(n) FROM recovery;", "9000017")
	if err := m.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	m.cmd.Wait()
	crashed := filepath.Join(dir, "crashed.img")
	image(t, "export", path, "database", crashed)
	image(t, "--native", "check", crashed)
	if wal := image(t, "--native", "cat", crashed, "data.db.wal"); len(wal) == 0 {
		t.Fatal("empty write-ahead log after abrupt stop")
	} else {
		t.Logf("found %d bytes of write-ahead log after abrupt stop", len(wal))
	}
	m = console()
	m.ask(cli, "SELECT sum(n) FROM recovery;", "9000000")
	m.send(".quit")
	if exit := m.until(prompt); !strings.Contains(exit, "duckdb exited with status 0") {
		t.Fatal(exit)
	}
	m.stop()
	after := filepath.Join(dir, "after.img")
	image(t, "export", path, "database", after)
	image(t, "--native", "check", after)
}

func TestDuckDBUpstream(t *testing.T) {
	src := os.Getenv("TEST_DUCKDB_SRC")
	if src == "" {
		t.Skip("run make test-duckdb-upstream")
	}
	dir := t.TempDir()
	path, files := filepath.Join(dir, "duckdb.img"), filepath.Join(dir, "database.img")
	image(t, "create", path, "256")
	diskTool(t, "create", files, "128")
	image(t, "import-image", path, "program", os.Getenv("TEST_DUCKDB_UNIT"))
	cases := []string{
		"aggregate/aggregates/test_avg", "aggregate/aggregates/test_sum", "aggregate/aggregates/test_bool",
		"constraints/test_not_null", "constraints/unique/test_unique",
		"copy/tmp_file", "copy/copy_blob",
		"cte/recursive_cte_limit", "cte/cte_describe",
		"filter/test_like_null", "filter/test_or_pushdown",
		"index/art/types/test_art_real", "index/rollback_comment_on_index",
		"insert/test_insert", "insert/insert_rollback",
		"join/inner/test_join", "join/empty_joins",
		"order/test_order_by", "order/order_by_all",
		"storage/commit_abort", "storage/storage_types", "storage/test_empty_table", "storage/unicode_filename",
		"transactions/rollback_drop", "transactions/test_index_abort",
		"window/test_rank", "window/test_ntile",
	}
	dirs := map[string]bool{}
	install := func(file string) {
		t.Helper()
		for i, c := range file {
			if c == '/' && !dirs[file[:i]] {
				image(t, "--native", "mkdir", files, file[:i])
				dirs[file[:i]] = true
			}
		}
		image(t, "--native", "put", files, filepath.Join(src, file), file)
	}
	for _, name := range cases {
		install("test/sql/" + name + ".test")
	}
	install("test/sql/tpch/tpch_setup.test_template")
	install("test/sql/tpch/tpch_sf001.test_slow")
	for n := 1; n <= 22; n++ {
		install(fmt.Sprintf("extension/tpch/dbgen/answers/sf0.01/q%02d.csv", n))
	}
	image(t, "--native", "put", files, "native/duckdb/tpch.test", "test/sql/tpch/q09.test")
	image(t, "import", path, "database", files)
	// Catch hides .test_slow files unless selected explicitly.
	log := runDuckDB(t, path, "arg=*")
	// A skipped extension or loop can still give a passing case. Check the
	// assertion count from the pinned DuckDB 2.0.1 tests and answer files.
	want := fmt.Sprintf("(4147 assertions in %d test cases)", len(cases)+2)
	if !strings.Contains(log, "All tests passed") || !strings.Contains(log, want) {
		t.Fatal(log)
	}
	t.Log(log)
}
