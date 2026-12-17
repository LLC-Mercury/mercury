package library

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"strconv"
	"strings"

	"modernc.org/sqlite"

	"mercury/internal/library/meta"
)

// A filtered search first finds the documents whose metadata passes the
// filter (one query over the documents table), then looks for passages only
// inside them: both the meaning pass and the word pass are restricted, so a
// narrow filter still returns top_k hits when that many match.

func init() {
	// SQLite's lower() folds ASCII only; filters compare Cyrillic text too.
	_ = sqlite.RegisterDeterministicScalarFunction("mercury_fold", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		switch v := args[0].(type) {
		case string:
			return strings.ToLower(v), nil
		case []byte:
			return strings.ToLower(string(v)), nil
		}
		return args[0], nil
	})
}

// scope is the part of the libraries a filtered search may return.
type scope struct {
	docs     []string
	docsJSON string
	passages map[int64]bool // loaded when the meaning pass needs it
	count    int            // passages the documents hold (their own counters)
	idsJSON  string         // the passage IDs as a JSON array, for a small scope; see wordClause
}

// scope resolves a filter to the documents it allows; nil means no filter.
func (s *Service) scope(ctx context.Context, libs []*Library, f *meta.Filter) (*scope, error) {
	if f.Empty() {
		return nil, nil
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	where, args := filterSQL(f, s.db.PG())
	libsJSON, _ := json.Marshal(libraryIDsOf(libs))
	//nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
	rows, err := s.db.R.QueryContext(ctx, `SELECT d.id, d.passages FROM documents d
		WHERE d.library_id IN (SELECT value FROM json_each(?)) AND d.enabled = 1 AND (`+where+`)`,
		append([]any{string(libsJSON)}, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	sc := &scope{docs: []string{}}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		sc.docs = append(sc.docs, id)
		sc.count += n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	b, _ := json.Marshal(sc.docs)
	sc.docsJSON = string(b)
	return sc, nil
}

// none reports whether the filter left no documents.
func (sc *scope) none() bool { return sc != nil && len(sc.docs) == 0 }

// smallScope is how many passages a filter may allow for the word pass to
// name them one by one (PostgreSQL).
const smallScope = 20000

// wordClause restricts the word index query to the allowed documents. On
// PostgreSQL a small scope is given as passage IDs: with the documents as the
// parameter the cached generic plan walked the index of the query's word (every
// passage of the library holding it) and tested each against the documents,
// 0.7 s for one document of 1350 on a million passages; with the IDs the
// planner looks up just those rows.
func (sc *scope) wordClause(ctx context.Context, s *Service) (string, []any, error) {
	if sc == nil {
		return "", nil, nil
	}
	if s.db.PG() && sc.count <= smallScope {
		if sc.idsJSON == "" {
			rows, err := s.db.R.QueryContext(ctx, `SELECT p.id FROM passages p WHERE p.document_id IN (SELECT value FROM json_each(?))`, sc.docsJSON)
			if err != nil {
				return "", nil, err
			}
			ids := []int64{}
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
					return "", nil, err
				}
				ids = append(ids, id)
			}
			_ = rows.Close()
			if err := rows.Err(); err != nil {
				return "", nil, err
			}
			b, _ := json.Marshal(ids)
			sc.idsJSON = string(b)
		}
		return ` AND rowid IN (SELECT CAST(value AS BIGINT) FROM json_each(?))`, []any{sc.idsJSON}, nil
	}
	return ` AND rowid IN (SELECT p.id FROM passages p WHERE p.document_id IN (SELECT value FROM json_each(?)))`, []any{sc.docsJSON}, nil
}

// nearest is ix.nearest over the allowed passages only.
func (sc *scope) nearest(ctx context.Context, s *Service, ix *memIndex, q []uint64, n int) ([]int64, error) {
	if sc == nil {
		return ix.nearest(q, n), nil
	}
	if ix.doc != nil && ix.docs != nil {
		// The index knows each entry's document: no need to read the passages
		// of the allowed documents from the table (random reads, seconds on
		// a million passages in PostgreSQL).
		return ix.nearestInDocs(q, n, ix.docs.allowed(sc.docs)), nil
	}
	if sc.passages == nil {
		rows, err := s.db.R.QueryContext(ctx, `SELECT p.id FROM passages p WHERE p.document_id IN (SELECT value FROM json_each(?))`, sc.docsJSON)
		if err != nil {
			return nil, err
		}
		sc.passages = map[int64]bool{}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
				return nil, err
			}
			sc.passages[id] = true
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return ix.nearestAmong(q, n, sc.passages), nil
}

// nearestInDocs is nearest restricted to the documents marked in allow.
func (ix *memIndex) nearestInDocs(q []uint64, n int, allow []bool) []int64 {
	if n <= 0 {
		return nil
	}
	type cand struct {
		id int64
		d  uint16
	}
	var cands []cand
	counts := make([]int, ix.words*64+1)
	for i, doc := range ix.doc {
		if int(doc) >= len(allow) || !allow[doc] {
			continue
		}
		d := hamming(ix.bits[i*ix.words:(i+1)*ix.words], q)
		cands = append(cands, cand{ix.ids[i], uint16(d)}) //nolint:gosec // a bit distance between sign vectors, far below 65535
		counts[d]++
	}
	if len(cands) <= n {
		out := make([]int64, len(cands))
		for i, c := range cands {
			out[i] = c.id
		}
		return out
	}
	cut, acc := 0, 0
	for ; cut < len(counts); cut++ {
		acc += counts[cut]
		if acc >= n {
			break
		}
	}
	out := make([]int64, 0, acc)
	for _, c := range cands {
		if int(c.d) <= cut {
			out = append(out, c.id)
		}
	}
	return out
}

// nearestAmong is nearest restricted to the passages in allow.
func (ix *memIndex) nearestAmong(q []uint64, n int, allow map[int64]bool) []int64 {
	if n <= 0 || len(allow) == 0 {
		return nil
	}
	type cand struct {
		id int64
		d  uint16
	}
	var cands []cand
	counts := make([]int, ix.words*64+1)
	for i, id := range ix.ids {
		if !allow[id] {
			continue
		}
		d := hamming(ix.bits[i*ix.words:(i+1)*ix.words], q)
		cands = append(cands, cand{id, uint16(d)}) //nolint:gosec // a bit distance between sign vectors, far below 65535
		counts[d]++
	}
	if len(cands) <= n {
		out := make([]int64, len(cands))
		for i, c := range cands {
			out[i] = c.id
		}
		return out
	}
	cut, acc := 0, 0
	for ; cut < len(counts); cut++ {
		acc += counts[cut]
		if acc >= n {
			break
		}
	}
	out := make([]int64, 0, acc)
	for _, c := range cands {
		if int(c.d) <= cut {
			out = append(out, c.id)
		}
	}
	return out
}

// operand is what a condition's key reads: a built-in column or a metadata value.
// The SQL differs between the databases: SQLite compares json_extract values
// and 0/1 flags, PostgreSQL works on jsonb and real booleans.
type operand struct {
	pg    bool
	val   string // SQL expression of the value (text for metadata on PostgreSQL)
	num   string // SQL expression of the value as a number; "" when it is not one
	typ   string // SQL expression of its JSON type; "" for built-ins
	raw   string // PostgreSQL: the jsonb value
	fixed string // the built-in's type: text or integer
}

func operandOf(key string, pg bool) operand {
	switch key {
	case meta.KeyDocumentName:
		return operand{pg: pg, val: "d.name", fixed: "text"}
	case meta.KeyDocumentID:
		return operand{pg: pg, val: "d.id", fixed: "text"}
	case meta.KeyUploadedAt:
		return operand{pg: pg, val: "(d.created_at / 1000)", num: "(d.created_at / 1000)", fixed: "integer"}
	}
	// The key was validated: lowercase letters, digits and _ only.
	if pg {
		raw := "(mercury_json(d.metadata_json) -> '" + key + "')"
		return operand{pg: true, raw: raw, val: "(" + raw + " #>> '{}')", typ: "jsonb_typeof(" + raw + ")",
			num: "CASE WHEN jsonb_typeof(" + raw + ") = 'number' THEN (" + raw + " #>> '{}')::double precision END"}
	}
	path := "'$." + key + "'"
	return operand{val: "json_extract(d.metadata_json, " + path + ")", num: "json_extract(d.metadata_json, " + path + ")", typ: "json_type(d.metadata_json, " + path + ")"}
}

func (o operand) isText() string {
	if o.typ == "" {
		return o.boolSQL(o.fixed == "text")
	}
	if o.pg {
		return o.typ + " = 'string'"
	}
	return o.typ + " = 'text'"
}

func (o operand) isNum() string {
	if o.typ == "" {
		return o.boolSQL(o.fixed == "integer")
	}
	if o.pg {
		return o.typ + " = 'number'"
	}
	return o.typ + " IN ('integer', 'real')"
}

func (o operand) isBool(b bool) string {
	if o.typ == "" {
		return o.boolSQL(false)
	}
	if o.pg {
		return "(" + o.raw + " = '" + strconv.FormatBool(b) + "'::jsonb)"
	}
	if b {
		return o.typ + " = 'true'"
	}
	return o.typ + " = 'false'"
}

func (o operand) exists() string {
	if o.typ == "" {
		return o.boolSQL(true)
	}
	return "(" + o.typ + " IS NOT NULL AND " + o.typ + " != 'null')"
}

func (o operand) boolSQL(b bool) string {
	if o.pg {
		return strconv.FormatBool(b)
	}
	if b {
		return "1"
	}
	return "0"
}

// truth makes a condition true or false, never NULL, so NOT works on missing keys.
func (o operand) truth(expr string) string {
	if o.pg {
		return "COALESCE((" + expr + "), false)"
	}
	return "COALESCE((" + expr + "), 0)"
}

// eq matches a value as text (ignoring case), as a number and as a boolean,
// whichever forms it has: "2024" from a form matches a stored 2024.
func (o operand) eq(v meta.Value) (string, []any) {
	parts := []string{"(" + o.isText() + " AND mercury_fold(" + o.val + ") = mercury_fold(?))"}
	args := []any{v.Text}
	if v.HasNum {
		parts = append(parts, "("+o.isNum()+" AND "+o.num+" = ?)")
		args = append(args, v.Num)
	}
	if v.HasBool {
		parts = append(parts, o.isBool(v.Bool))
	}
	return o.truth(strings.Join(parts, " OR ")), args
}

var cmpOps = map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}

// filterSQL turns a validated filter into a WHERE expression over documents d.
func filterSQL(f *meta.Filter, pg bool) (string, []any) {
	conds, all := f.Conds()
	parts := make([]string, 0, len(conds))
	var args []any
	for _, c := range conds {
		o := operandOf(c.Key, pg)
		var expr string
		var a []any
		switch c.Op {
		case "eq", "ne":
			expr, a = o.eq(meta.Coerce(c.Value))
			if c.Op == "ne" {
				expr = "NOT " + expr
			}
		case "in", "not_in":
			list, _ := c.Value.([]any)
			ors := make([]string, len(list))
			for i, v := range list {
				var va []any
				ors[i], va = o.eq(meta.Coerce(v))
				a = append(a, va...)
			}
			expr = "(" + strings.Join(ors, " OR ") + ")"
			if c.Op == "not_in" {
				expr = "NOT " + expr
			}
		case "contains":
			expr = o.truth(o.isText() + " AND instr(mercury_fold(" + o.val + "), mercury_fold(?)) > 0")
			a = []any{meta.Coerce(c.Value).Text}
		case "gt", "gte", "lt", "lte":
			// Numbers compare as numbers; other text compares as text, which
			// orders ISO dates like 2024-05-01 correctly.
			v := meta.Coerce(c.Value)
			if v.HasNum {
				expr = o.truth(o.isNum() + " AND " + o.num + " " + cmpOps[c.Op] + " ?")
				a = []any{v.Num}
			} else {
				expr = o.truth(o.isText() + " AND " + o.val + " " + cmpOps[c.Op] + " ?")
				a = []any{v.Text}
			}
		case "exists":
			expr = o.truth(o.exists())
		case "not_exists":
			expr = "NOT " + o.truth(o.exists())
		default:
			expr = o.boolSQL(false)
		}
		parts = append(parts, expr)
		args = append(args, a...)
	}
	if len(parts) == 0 {
		return operand{pg: pg}.boolSQL(true), nil
	}
	join := " AND "
	if !all {
		join = " OR "
	}
	return strings.Join(parts, join), args
}
