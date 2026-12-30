// Run one writer against a fresh database. The harness cuts power after
// SQLite spills an uncommitted transaction. A second boot checks recovery.
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <sqlite3.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

static sqlite3 *db;
static int writes, syncs, pages;
static unsigned long long bytes;

// Observe SQLite's file calls without changing their arguments or results.
extern ssize_t __real_pwrite64(int, const void *, size_t, off64_t);
extern int __real_fdatasync(int);

ssize_t __wrap_pwrite64(int fd, const void *buf, size_t n, off64_t off)
{
    ssize_t result = __real_pwrite64(fd, buf, n, off);
    if (result > 0) {
        writes++;
        bytes += result;
        if (!(off % 4096) && !(result % 4096))
            pages++;
    }
    return result;
}

int __wrap_fdatasync(int fd)
{
    int result = __real_fdatasync(fd);
    if (!result)
        syncs++;
    return result;
}

static void fail(const char *what)
{
    fprintf(stderr, "sqlite failure %s (error %d, errno %d) %s\n",
            what, sqlite3_extended_errcode(db), sqlite3_system_errno(db), sqlite3_errmsg(db));
    exit(2);
}

static void exec(const char *sql)
{
    if (sqlite3_exec(db, sql, NULL, NULL, NULL) != SQLITE_OK)
        fail(sql);
}

static void expect(const char *sql, const char *answer)
{
    sqlite3_stmt *q;
    if (sqlite3_prepare_v2(db, sql, -1, &q, NULL) != SQLITE_OK ||
        sqlite3_step(q) != SQLITE_ROW || !sqlite3_column_text(q, 0) ||
        strcasecmp((const char *)sqlite3_column_text(q, 0), answer) ||
        sqlite3_step(q) != SQLITE_DONE || sqlite3_finalize(q) != SQLITE_OK)
        fail(sql);
}

static int64_t clockns(void)
{
    struct timespec now;
    if (clock_gettime(CLOCK_MONOTONIC, &now))
        exit(3);
    return (int64_t)now.tv_sec * 1000000000 + now.tv_nsec;
}

static void update(int chunk)
{
    int count = 4096 / chunk;
    sqlite3_stmt *stmt;
    const char *sql = "UPDATE records SET v=v+1 WHERE id>=? AND id<?";
    if (sqlite3_prepare_v2(db, sql, -1, &stmt, NULL) != SQLITE_OK)
        fail("prepare");
    writes = syncs = pages = 0;
    bytes = 0;
    int64_t start = clockns();
    for (int i = 0; i < count; i++) {
        exec("BEGIN IMMEDIATE");
        if (sqlite3_bind_int(stmt, 1, i * chunk) || sqlite3_bind_int(stmt, 2, (i + 1) * chunk) ||
            sqlite3_step(stmt) != SQLITE_DONE || sqlite3_changes(db) != chunk ||
            sqlite3_reset(stmt) != SQLITE_OK)
            fail("update");
        exec("COMMIT");
    }
    long long ns = clockns() - start;
    if (ns <= 0 || syncs < count || !writes)
        fail("missing activity");
    printf("transactions %d rows %d ns %lld writes %d aligned %d bytes %llu syncs %d\n",
           count, chunk, ns, writes, pages, bytes, syncs);
    if (sqlite3_finalize(stmt) != SQLITE_OK)
        fail("finalize");
}

static void prepare(void)
{
    exec("CREATE TABLE records (id INTEGER PRIMARY KEY, v INTEGER NOT NULL, pad BLOB NOT NULL);"
         "WITH RECURSIVE x(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM x WHERE i<4095)"
         "INSERT INTO records SELECT i,10000+i,zeroblob(960) FROM x;");
    exec("PRAGMA wal_checkpoint(TRUNCATE)");
    update(32);
    update(256);
    exec("BEGIN IMMEDIATE; UPDATE records SET v=-id;");
    if (sqlite3_db_cacheflush(db) != SQLITE_OK)
        fail("spill");
    puts("committed transactions followed by uncommitted spill");
    for (;;)
        sleep(10);
}

int main(int argc, char **argv)
{
    if (argc != 3)
        return 1;
    const char *journal = argv[1], *action = argv[2];
    if (strcmp(journal, "wal") && strcmp(journal, "delete") && strcmp(journal, "persist"))
        return 1;
    if (strcmp(action, "cut") && strcmp(action, "recover"))
        return 1;
    setvbuf(stdout, NULL, _IONBF, 0);
    setvbuf(stderr, NULL, _IONBF, 0);
    printf("SQLite %s %s %s\n", sqlite3_libversion(), journal, action);
    const char *name = "capy-sqlite.db";
    if (!strcmp(action, "cut")) {
        int fd = open(name, O_CREAT | O_EXCL | O_RDWR, 0600);
        if (fd < 0 || close(fd)) {
            perror(name);
            return 1;
        }
    }
    if (sqlite3_open_v2(name, &db, SQLITE_OPEN_READWRITE, NULL) != SQLITE_OK)
        fail("open");
    exec("PRAGMA page_size=4096; PRAGMA temp_store=MEMORY; PRAGMA mmap_size=0;");
    if (!strcmp(journal, "wal")) {
        // One writer owns this database. No shared WAL index is needed.
        expect("PRAGMA locking_mode=EXCLUSIVE", "exclusive");
        expect("PRAGMA journal_mode=WAL", "wal");
        exec("PRAGMA wal_autocheckpoint=0");
    } else if (!strcmp(journal, "delete")) {
        expect("PRAGMA journal_mode=DELETE", "delete");
    } else {
        expect("PRAGMA journal_mode=PERSIST", "persist");
    }
    exec("PRAGMA synchronous=FULL; PRAGMA cache_size=-1024");
    expect("PRAGMA synchronous", "2");
    if (!strcmp(action, "cut"))
        prepare();
    expect("PRAGMA integrity_check", "ok");
    expect("SELECT COUNT(*) FROM records", "4096");
    expect("SELECT COUNT(*) FROM records WHERE id NOT BETWEEN 0 AND 4095 "
           "OR v != 10000 + id + 2 OR pad != zeroblob(960)", "0");
    if (sqlite3_close(db) != SQLITE_OK)
        fail("close");
    puts("all transactions verified");
    return 0;
}
