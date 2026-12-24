SELECT count(*), sum(id) FROM items;
SELECT count(*), sum(id) FROM read_parquet('/items.parquet');
SELECT count(*), sum(id) FROM read_csv('/items.csv');
SELECT count(*) FROM items INNER JOIN read_csv('/items.csv') USING (id, grp, name);
