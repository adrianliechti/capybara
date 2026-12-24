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
	m.expect("write duckdb.vm guest=native image=program files=database cpus=2 memory=512 "+args, "")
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
	image(t, "create", files, "128")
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
	image(t, "create", files, "128")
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
	for _, name := range cases {
		file := "test/sql/" + name + ".test"
		for i, c := range file {
			if c == '/' && !dirs[file[:i]] {
				image(t, "--native", "mkdir", files, file[:i])
				dirs[file[:i]] = true
			}
		}
		image(t, "--native", "put", files, filepath.Join(src, file), file)
	}
	image(t, "import", path, "database", files)
	log := runDuckDB(t, path, "")
	if !strings.Contains(log, "All tests passed") || !strings.Contains(log, fmt.Sprintf("in %d test cases", len(cases))) {
		t.Fatal(log)
	}
	t.Log(log)
}
