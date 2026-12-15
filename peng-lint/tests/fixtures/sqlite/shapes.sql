CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT, b INT, j TEXT, g INT GENERATED ALWAYS AS (b * 2) STORED) STRICT;
CREATE TABLE w (k TEXT PRIMARY KEY, v BLOB) WITHOUT ROWID;
CREATE TABLE u (id INTEGER PRIMARY KEY, t_id INTEGER REFERENCES t (id) ON DELETE CASCADE, "quoted col" TEXT, [bracket] INT, `back` INT);
CREATE UNIQUE INDEX IF NOT EXISTS t_a ON t (a COLLATE NOCASE DESC) WHERE a IS NOT NULL;
CREATE TRIGGER tr AFTER UPDATE OF a ON t WHEN new.a <> old.a BEGIN UPDATE u SET [bracket] = CASE WHEN new.b > 0 THEN 1 ELSE 0 END WHERE t_id = new.id; INSERT INTO w (k, v) VALUES ('x', NULL); END;
INSERT INTO t (id, a) VALUES (1, 'x') ON CONFLICT (id) DO UPDATE SET a = excluded.a WHERE t.a IS NOT excluded.a RETURNING id, a;
INSERT OR REPLACE INTO w (k, v) VALUES ('a', x'00ff');
UPDATE t SET a = u."quoted col" FROM u WHERE u.t_id = t.id;
DELETE FROM u WHERE t_id IN (SELECT id FROM t WHERE b > 1_000) RETURNING *;
WITH RECURSIVE n(i) AS MATERIALIZED (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 10) SELECT i FROM n;
SELECT a, count(*) FILTER (WHERE b > 0) AS pos, row_number() OVER (PARTITION BY a ORDER BY b NULLS LAST) AS rn FROM t GROUP BY a HAVING count(*) > 1 WINDOW win AS (ORDER BY b);
SELECT j ->> '$.x', j -> 'y' FROM t WHERE a IS NOT DISTINCT FROM ?1 AND b BETWEEN :lo AND @hi;
SELECT t.id FROM t RIGHT JOIN u ON u.t_id = t.id FULL OUTER JOIN w ON w.k = t.a;
SELECT unixepoch('now', 'subsec'), datetime('now'), json_group_array(a) FROM t;
ALTER TABLE u RENAME COLUMN "quoted col" TO plain;
ALTER TABLE u DROP COLUMN plain;
ALTER TABLE u ADD COLUMN c TEXT NOT NULL DEFAULT '' CHECK (length(c) < 10);
ALTER TABLE w RENAME TO w2;
DROP INDEX IF EXISTS t_a;
CREATE VIEW v AS SELECT id FROM t;
CREATE VIRTUAL TABLE s USING fts5(body, tokenize = 'porter');
SELECT rowid FROM s WHERE s MATCH 'x*' ORDER BY rank;
PRAGMA foreign_keys = OFF;
PRAGMA main.journal_mode = WAL;
REPLACE INTO w2 VALUES ('b', NULL);
SELECT * FROM t LIMIT 10 OFFSET 5;
SELECT CAST(b AS TEXT) || 'x' COLLATE NOCASE FROM t WHERE a GLOB 'x*' AND a LIKE 'y%' ESCAPE '\';
-- Names: quoted, bracketed, schema-qualified, with spaces and keywords.
CREATE TABLE "order items" ("key" TEXT, [group] INT);
CREATE TEMP TABLE IF NOT EXISTS scratch (x);
CREATE TEMPORARY TABLE scratch2 AS SELECT 1 AS x;
ALTER TABLE main."order items" RENAME TO [order_items];
ALTER TABLE order_items RENAME "key" TO k;
ALTER TABLE `order_items` ADD [select] TEXT;
ALTER TABLE order_items ADD COLUMN "with space" INTEGER REFERENCES t (id);
ALTER TABLE order_items DROP [group];
DROP TABLE IF EXISTS main.scratch;
DROP TABLE "scratch2";
-- Writes: WHERE at the top level, in a subquery, in a CTE, in RETURNING.
UPDATE OR IGNORE t SET a = (SELECT k FROM order_items WHERE k = 'x');
WITH x AS (SELECT id FROM t WHERE b > 1) UPDATE t SET b = 0 WHERE id IN (SELECT id FROM x);
WITH x AS (SELECT id FROM t WHERE b > 1) DELETE FROM t;
DELETE FROM main.t AS tt WHERE tt.id = 1;
UPDATE t SET b = b + 1 /* WHERE in a comment */;
DELETE FROM t -- WHERE in a line comment
;
UPDATE t SET a = 'WHERE' ;
INSERT INTO t (id, a) SELECT id, a FROM t WHERE 0 ON CONFLICT DO NOTHING;
CREATE TRIGGER tr2 BEFORE DELETE ON t BEGIN DELETE FROM u; UPDATE w2 SET v = NULL; END;
-- Columns: RENAME without COLUMN, quoted names, DROP without COLUMN.
ALTER TABLE t RENAME a TO "a two";
ALTER TABLE t RENAME COLUMN [a two] TO a;
ALTER TABLE t DROP j;
-- Indexes: unique or not, IF NOT EXISTS, schema-qualified index names, quoted tables.
CREATE TABLE "order items" (id INTEGER PRIMARY KEY, sku TEXT, qty INTEGER);
CREATE INDEX order_items_sku ON "order items" (sku);
CREATE UNIQUE INDEX IF NOT EXISTS main.order_items_sku_qty ON [order items] (sku, qty) WHERE qty > 0;
CREATE UNIQUE INDEX "unique" ON `order items` (lower(sku));
-- Writes: schema-qualified, OR conflict clauses, WHERE only in a subquery or a CTE.
UPDATE OR IGNORE main."order items" SET qty = 0 WHERE id = 1;
DELETE FROM main.[order items] WHERE sku IN (SELECT sku FROM t WHERE a > 1);
UPDATE "order items" SET qty = (SELECT count(*) FROM t WHERE t.a = 1);
WITH gone AS (SELECT id FROM t WHERE a > 1) DELETE FROM "order items";
WITH src (k) AS (SELECT 'into') INSERT INTO "main"."w" (k) SELECT k FROM src;
INSERT INTO main.[w2] DEFAULT VALUES;
