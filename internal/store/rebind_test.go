package store

import "testing"

func TestRebind(t *testing.T) {
	for in, want := range map[string]string{
		`SELECT a FROM t WHERE x = ? AND y = ?`:                                `SELECT a FROM t WHERE x = $1 AND y = $2`,
		`SELECT ?1, ?2, ?1`:                                                    `SELECT $1, $2, $1`,
		`SELECT '?' || "q?" -- why?` + "\n" + `, ?`:                            `SELECT '?' || "q?" -- why?` + "\n" + `, $1`,
		`WHERE name LIKE ? ESCAPE '\' AND note LIKE 'a%'`:                      `WHERE name ILIKE $1 ESCAPE '\' AND note ILIKE 'a%'`,
		`SELECT IFNULL(a, 0), instr(a, ?), json_extract(c, '$.x.y')`:           `SELECT COALESCE(a, 0), strpos(a, $1), mercury_json_extract(c, '$.x.y')`,
		`SELECT value FROM json_each(?)`:                                       `SELECT value FROM mercury_json_each($1)`,
		`INSERT OR IGNORE INTO t(a) VALUES (?)`:                                `INSERT  INTO t(a) VALUES ($1) ON CONFLICT DO NOTHING`,
		`SELECT CASE WHEN ? THEN a ELSE ? END`:                                 `SELECT CASE WHEN $1 <> 0 THEN a ELSE $2 END`,
		`SELECT like_count, ilike FROM t WHERE x = 1 OR y = 2`:                 `SELECT like_count, ilike FROM t WHERE x = 1 OR y = 2`,
		`/*mercury:raw*/CREATE FUNCTION f() RETURNS text AS $$ SELECT '?' $$;`: `CREATE FUNCTION f() RETURNS text AS $$ SELECT '?' $$;`,
	} {
		if got := rebind(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}
