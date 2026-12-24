"""Run the static DuckDB CLI from CPython using SQL on stdin and JSON on stdout."""

import csv
import json
from pathlib import Path
import subprocess
import tempfile


def query(directory, sql):
    result = subprocess.run(
        ["/bin/duckdb", "example.db", "-json", "-bail"],
        cwd=directory,
        input=sql,
        text=True,
        stdout=subprocess.PIPE,
        check=True,
        timeout=90,
    )
    return json.loads(result.stdout)


def example():
    with tempfile.TemporaryDirectory() as directory:
        with (Path(directory) / "source.csv").open("w", newline="") as f:
            writer = csv.writer(f)
            writer.writerow(["id", "name"])
            writer.writerows((i, f"event-{i}") for i in range(4096))

        totals = query(directory, """
            SET threads=2;
            SET memory_limit='96MB';
            CREATE TABLE items AS SELECT * FROM read_csv('source.csv');
            COPY items TO 'rows.parquet' (FORMAT PARQUET);
            SELECT count(*) AS n, sum(id)::BIGINT AS total FROM items;
        """)
        assert totals == [{"n": 4096, "total": 8386560}]

        # Reopen the database in another process. The JSON result spans
        # many pipe buffers, so Python must read while the child writes.
        rows = query(directory, """
            SELECT items.id, items.name FROM items
            JOIN read_parquet('rows.parquet') AS p USING (id)
            ORDER BY id;
        """)
        assert rows == [{"id": i, "name": f"event-{i}"} for i in range(4096)]
        print(f"DuckDB verified {len(rows)} rows, sum {totals[0]['total']}")


if __name__ == "__main__":
    example()
