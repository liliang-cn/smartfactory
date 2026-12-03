// Package objects keeps what a company's administrators define for themselves: kinds of thing
// (a die, a development project, a supplier's heat of steel, a tent pitch …), each with its own
// fields, and the records of each kind. Nothing here knows any industry: a kind is data.
package objects

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

// Field kinds.
const (
	Text     = "text"
	LongText = "longtext"
	Number   = "number"
	Integer  = "integer"
	Bool     = "bool"
	Date     = "date"
	DateTime = "datetime"
	Select   = "select"
	Ref      = "ref"
)

// Kinds are the field kinds, in the order a form offers them.
var Kinds = []string{Text, LongText, Number, Integer, Bool, Date, DateTime, Select, Ref}

// Field is one field of a kind of thing.
type Field struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	// Kind: text | longtext | number | integer | bool | date | datetime | select | ref
	Kind string `json:"kind"`
	// Options are a select's choices.
	Options []string `json:"options,omitempty"`
	// To is the type a ref points at.
	To       string `json:"to,omitempty"`
	Unit     string `json:"unit,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// Type is a kind of thing a company keeps records of.
type Type struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Title is the field that names a record in lists (default: the first text field).
	Title   string    `json:"title,omitempty"`
	Fields  []Field   `json:"fields"`
	Note    string    `json:"note,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	// Records is how many it has (filled when listed).
	Records int `json:"records"`
}

// Record is one thing of a type.
type Record struct {
	ID   string         `json:"id"`
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
	// Title is what names it in lists (computed).
	Title   string    `json:"title"`
	By      string    `json:"by,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
}

// Problems are what is wrong with what was sent.
type Problems struct{ List []string }

func (p *Problems) Error() string { return strings.Join(p.List, "；") }

var (
	// ErrNotFound: no such type or record.
	ErrNotFound = errors.New("not found")
	// ErrInUse: a type with records, or a record another one points at.
	ErrInUse = errors.New("in use")
)

// InUse says what still uses a type or record.
type InUse struct{ What string }

func (e *InUse) Error() string { return e.What }
func (e *InUse) Unwrap() error { return ErrInUse }

// Service keeps every company's types and records in {data}/objects.db.
type Service struct {
	Now func() time.Time
	db  *sql.DB
	mu  sync.Mutex
}

// Open opens (or creates) {dir}/objects.db.
func Open(dir string) (*Service, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "objects.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS types (company TEXT NOT NULL, id TEXT NOT NULL, json TEXT NOT NULL, PRIMARY KEY (company, id));
CREATE TABLE IF NOT EXISTS records (company TEXT NOT NULL, type TEXT NOT NULL, id TEXT NOT NULL, json TEXT NOT NULL, updated INTEGER NOT NULL,
  PRIMARY KEY (company, type, id));
CREATE INDEX IF NOT EXISTS records_updated ON records (company, type, updated DESC);
CREATE TABLE IF NOT EXISTS seeded (company TEXT PRIMARY KEY);`); err != nil {
		db.Close()
		return nil, err
	}
	return &Service{Now: time.Now, db: db}, nil
}

func (s *Service) Close() error { return s.db.Close() }

var slug = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// Types are a company's types, by name.
func (s *Service) Types(company string) ([]Type, error) {
	rows, err := s.db.Query(`SELECT json, (SELECT COUNT(*) FROM records r WHERE r.company = t.company AND r.type = t.id) FROM types t WHERE company = ?`, company)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Type{}
	for rows.Next() {
		var raw string
		var t Type
		var n int
		if err := rows.Scan(&raw, &n); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(raw), &t) == nil {
			t.Records = n
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Type) int { return strings.Compare(a.Name, b.Name) })
	return out, rows.Err()
}

// Type is one of a company's types.
func (s *Service) Type(company, id string) (*Type, error) {
	var raw string
	err := s.db.QueryRow(`SELECT json FROM types WHERE company = ? AND id = ?`, company, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var t Type
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return nil, err
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM records WHERE company = ? AND type = ?`, company, id).Scan(&t.Records)
	return &t, nil
}

// SaveType creates a type or replaces one's name and fields. A field taken away leaves its values
// in the records until they are next saved; a record is checked against the fields when it is.
func (s *Service) SaveType(company string, t Type) (*Type, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.ID = strings.TrimSpace(t.ID)
	t.Name = strings.TrimSpace(t.Name)
	var p []string
	if !slug.MatchString(t.ID) {
		p = append(p, "编号用小写字母开头，只用小写字母、数字和下划线，最长 40 个字符")
	}
	if t.Name == "" || utf8.RuneCountInString(t.Name) > 40 {
		p = append(p, "名称要填，最长 40 个字")
	}
	if len(t.Fields) == 0 {
		p = append(p, "至少要有一个字段")
	}
	if len(t.Fields) > 60 {
		p = append(p, "字段最多 60 个")
	}
	seen := map[string]bool{}
	for i := range t.Fields {
		f := &t.Fields[i]
		f.Key, f.Label, f.Unit = strings.TrimSpace(f.Key), strings.TrimSpace(f.Label), strings.TrimSpace(f.Unit)
		at := fmt.Sprintf("第 %d 个字段", i+1)
		if f.Label != "" {
			at = "字段「" + f.Label + "」"
		}
		switch {
		case !slug.MatchString(f.Key):
			p = append(p, at+"的编号用小写字母开头，只用小写字母、数字和下划线")
		case seen[f.Key]:
			p = append(p, at+"的编号 "+f.Key+" 重复了")
		}
		seen[f.Key] = true
		if f.Label == "" {
			f.Label = f.Key
		}
		if !slices.Contains(Kinds, f.Kind) {
			p = append(p, fmt.Sprintf("%s的类型 %q 不认识，可以是 %s", at, f.Kind, strings.Join(Kinds, "、")))
		}
		if f.Kind == Select {
			var opts []string
			for _, o := range f.Options {
				if o = strings.TrimSpace(o); o != "" && !slices.Contains(opts, o) {
					opts = append(opts, o)
				}
			}
			f.Options = opts
			if len(opts) == 0 {
				p = append(p, at+"是选项，要列出可选的值")
			}
		} else {
			f.Options = nil
		}
		if f.Kind == Ref {
			if f.To != t.ID {
				var n int
				s.db.QueryRow(`SELECT COUNT(*) FROM types WHERE company = ? AND id = ?`, company, f.To).Scan(&n)
				if n == 0 {
					p = append(p, fmt.Sprintf("%s指向的类型 %q 不存在", at, f.To))
				}
			}
		} else {
			f.To = ""
		}
	}
	if t.Title != "" && !slices.ContainsFunc(t.Fields, func(f Field) bool { return f.Key == t.Title }) {
		p = append(p, "做标题的字段 "+t.Title+" 不在字段里")
	}
	if len(p) > 0 {
		return nil, &Problems{p}
	}
	now := s.Now()
	t.Created, t.Updated = now, now
	if old, err := s.Type(company, t.ID); err == nil {
		t.Created = old.Created
	}
	t.Records = 0
	raw, _ := json.Marshal(t)
	if _, err := s.db.Exec(`INSERT INTO types (company, id, json) VALUES (?, ?, ?) ON CONFLICT (company, id) DO UPDATE SET json = excluded.json`, company, t.ID, string(raw)); err != nil {
		return nil, err
	}
	return s.Type(company, t.ID)
}

// DeleteType deletes a type. One that has records is deleted with them only when force is set;
// one another type points at is not deleted.
func (s *Service) DeleteType(company, id string, force bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.Type(company, id)
	if err != nil {
		return err
	}
	types, err := s.Types(company)
	if err != nil {
		return err
	}
	for _, o := range types {
		if o.ID == id {
			continue
		}
		for _, f := range o.Fields {
			if f.Kind == Ref && f.To == id {
				return &InUse{fmt.Sprintf("「%s」的字段「%s」指向它，先改掉那个字段", o.Name, f.Label)}
			}
		}
	}
	if t.Records > 0 && !force {
		return &InUse{fmt.Sprintf("「%s」还有 %d 条记录", t.Name, t.Records)}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM records WHERE company = ? AND type = ?`, company, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM types WHERE company = ? AND id = ?`, company, id); err != nil {
		return err
	}
	return tx.Commit()
}

// Query picks records: those whose values contain Q (any field), or whose field Field is Value.
type Query struct {
	Q      string
	Field  string
	Value  string
	Limit  int
	Offset int
}

// Page is a page of records and how many matched in all.
type Page struct {
	Records []Record `json:"records"`
	Total   int      `json:"total"`
}

// Records are a type's records, the latest changed first.
func (s *Service) Records(company, typ string, q Query) (*Page, error) {
	t, err := s.Type(company, typ)
	if err != nil {
		return nil, err
	}
	if q.Limit <= 0 {
		q.Limit = 100
	}
	q.Limit = min(q.Limit, 500)
	where := `company = ? AND type = ?`
	args := []any{company, typ}
	if q.Q = strings.TrimSpace(q.Q); q.Q != "" {
		where += ` AND instr(lower(json_extract(json, '$.data')), lower(?)) > 0`
		args = append(args, q.Q)
	}
	if q.Field != "" {
		if !slug.MatchString(q.Field) {
			return nil, &Problems{[]string{"字段编号不对：" + q.Field}}
		}
		where += ` AND CAST(json_extract(json, '$.data.` + q.Field + `') AS TEXT) = ?`
		args = append(args, q.Value)
	}
	out := &Page{Records: []Record{}}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM records WHERE `+where, args...).Scan(&out.Total); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT json FROM records WHERE `+where+` ORDER BY updated DESC, id LIMIT ? OFFSET ?`, append(args, q.Limit, max(q.Offset, 0))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var r Record
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(raw), &r) == nil {
			r.Title = t.title(r)
			out.Records = append(out.Records, r)
		}
	}
	return out, rows.Err()
}

// Record is one record.
func (s *Service) Record(company, typ, id string) (*Record, error) {
	t, err := s.Type(company, typ)
	if err != nil {
		return nil, err
	}
	r, err := s.get(company, typ, id)
	if err != nil {
		return nil, err
	}
	r.Title = t.title(*r)
	return r, nil
}

func (s *Service) get(company, typ, id string) (*Record, error) {
	var raw string
	err := s.db.QueryRow(`SELECT json FROM records WHERE company = ? AND type = ? AND id = ?`, company, typ, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var r Record
	return &r, json.Unmarshal([]byte(raw), &r)
}

// title names a record: its title field, else its first text field with a value, else its id.
func (t *Type) title(r Record) string {
	if t.Title != "" {
		if v := text(r.Data[t.Title]); v != "" {
			return v
		}
	}
	for _, f := range t.Fields {
		if f.Kind == Text || f.Kind == Select {
			if v := text(r.Data[f.Key]); v != "" {
				return v
			}
		}
	}
	return r.ID
}

func text(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// Create adds a record (its id made up unless given).
func (s *Service) Create(company, typ, by string, r Record) (*Record, error) {
	return s.write(company, typ, by, r, false)
}

// Update changes a record: the fields given replace its values, null clears one, the rest stay.
func (s *Service) Update(company, typ, id, by string, data map[string]any) (*Record, error) {
	return s.write(company, typ, by, Record{ID: id, Data: data}, true)
}

func (s *Service) write(company, typ, by string, r Record, update bool) (*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.Type(company, typ)
	if err != nil {
		return nil, err
	}
	now := s.Now()
	r.ID = strings.TrimSpace(r.ID)
	data := map[string]any{}
	if update {
		old, err := s.get(company, typ, r.ID)
		if err != nil {
			return nil, err
		}
		data = old.Data
		r.Created = old.Created
		for k, v := range r.Data {
			if v == nil {
				delete(data, k)
			} else {
				data[k] = v
			}
		}
	} else {
		if r.ID == "" {
			b := make([]byte, 6)
			rand.Read(b)
			r.ID = hex.EncodeToString(b)
		} else if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`).MatchString(r.ID) {
			return nil, &Problems{[]string{"记录编号只用字母、数字和 . _ -，最长 64 个字符"}}
		}
		if _, err := s.get(company, typ, r.ID); err == nil {
			return nil, &Problems{[]string{"已经有编号 " + r.ID + " 的记录"}}
		}
		for k, v := range r.Data {
			if v != nil {
				data[k] = v
			}
		}
		r.Created = now
	}
	clean, err := s.check(company, t, data)
	if err != nil {
		return nil, err
	}
	r.Type, r.Data, r.Updated, r.By, r.Title = typ, clean, now, by, ""
	raw, _ := json.Marshal(r)
	if _, err := s.db.Exec(`INSERT INTO records (company, type, id, json, updated) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (company, type, id) DO UPDATE SET json = excluded.json, updated = excluded.updated`, company, typ, r.ID, string(raw), now.UnixMilli()); err != nil {
		return nil, err
	}
	r.Title = t.title(r)
	return &r, nil
}

// check keeps the values of the type's fields, each made the field's kind, and says what is wrong.
func (s *Service) check(company string, t *Type, data map[string]any) (map[string]any, error) {
	out := map[string]any{}
	var p []string
	known := map[string]bool{}
	for _, f := range t.Fields {
		known[f.Key] = true
		v, ok := data[f.Key]
		if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" && f.Kind != Text && f.Kind != LongText {
			ok = false
		}
		if !ok || v == nil {
			if f.Required {
				p = append(p, "「"+f.Label+"」要填")
			}
			continue
		}
		x, err := s.value(company, f, v)
		if err != nil {
			p = append(p, "「"+f.Label+"」"+err.Error())
			continue
		}
		if x == "" && f.Required {
			p = append(p, "「"+f.Label+"」要填")
			continue
		}
		out[f.Key] = x
	}
	for k := range data {
		if !known[k] {
			p = append(p, "没有字段 "+k)
		}
	}
	if len(p) > 0 {
		slices.Sort(p)
		return nil, &Problems{p}
	}
	return out, nil
}

func (s *Service) value(company string, f Field, v any) (any, error) {
	str, isStr := v.(string)
	if isStr {
		str = strings.TrimSpace(str)
	}
	switch f.Kind {
	case Text, LongText:
		if !isStr {
			return text(v), nil
		}
		limit := 200
		if f.Kind == LongText {
			limit = 20000
		}
		if utf8.RuneCountInString(str) > limit {
			return nil, fmt.Errorf("最长 %d 个字", limit)
		}
		return str, nil
	case Number, Integer:
		var n float64
		switch x := v.(type) {
		case float64:
			n = x
		case int:
			n = float64(x)
		case int64:
			n = float64(x)
		case string:
			var err error
			if n, err = strconv.ParseFloat(str, 64); err != nil {
				return nil, fmt.Errorf("要填数字，%q 不是", str)
			}
		default:
			return nil, fmt.Errorf("要填数字")
		}
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, fmt.Errorf("要填数字")
		}
		if f.Kind == Integer && n != math.Trunc(n) {
			return nil, fmt.Errorf("要填整数")
		}
		return n, nil
	case Bool:
		switch x := v.(type) {
		case bool:
			return x, nil
		case string:
			switch strings.ToLower(str) {
			case "true", "1", "是", "yes":
				return true, nil
			case "false", "0", "否", "no":
				return false, nil
			}
		}
		return nil, fmt.Errorf("要填是或否")
	case Date:
		if !isStr {
			return nil, fmt.Errorf("要填日期")
		}
		if _, err := time.Parse("2006-01-02", str); err != nil {
			return nil, fmt.Errorf("日期写成 2026-11-28 这样")
		}
		return str, nil
	case DateTime:
		if !isStr {
			return nil, fmt.Errorf("要填时间")
		}
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02 15:04:05"} {
			if at, err := time.ParseInLocation(layout, str, time.Local); err == nil {
				return at.Format(time.RFC3339), nil
			}
		}
		return nil, fmt.Errorf("时间写成 2026-11-28 14:30 这样")
	case Select:
		if !isStr || !slices.Contains(f.Options, str) {
			return nil, fmt.Errorf("只能是 %s", strings.Join(f.Options, "、"))
		}
		return str, nil
	case Ref:
		if !isStr {
			return nil, fmt.Errorf("要填记录编号")
		}
		if _, err := s.get(company, f.To, str); err != nil {
			return nil, fmt.Errorf("指向的记录 %s 不存在", str)
		}
		return str, nil
	}
	return nil, fmt.Errorf("类型不认识")
}

// Delete deletes a record no other record points at.
func (s *Service) Delete(company, typ, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.get(company, typ, id); err != nil {
		return err
	}
	types, err := s.Types(company)
	if err != nil {
		return err
	}
	for _, o := range types {
		for _, f := range o.Fields {
			if f.Kind != Ref || f.To != typ {
				continue
			}
			var n int
			s.db.QueryRow(`SELECT COUNT(*) FROM records WHERE company = ? AND type = ? AND json_extract(json, '$.data.`+f.Key+`') = ?`, company, o.ID, id).Scan(&n)
			if n > 0 {
				return &InUse{fmt.Sprintf("「%s」有 %d 条记录的「%s」指向它", o.Name, n, f.Label)}
			}
		}
	}
	_, err = s.db.Exec(`DELETE FROM records WHERE company = ? AND type = ? AND id = ?`, company, typ, id)
	return err
}

// Bundle is a company's types and records as a file: what a template or a seed carries.
type Bundle struct {
	Types   []Type              `json:"types"`
	Records map[string][]Record `json:"records,omitempty"`
}

// Import writes a bundle's types (those that refer to others after them) and then its records.
// Records of an existing id are replaced.
func (s *Service) Import(company, by string, b Bundle) error {
	pending := slices.Clone(b.Types)
	for len(pending) > 0 {
		var next []Type
		var last error
		for _, t := range pending {
			if _, err := s.SaveType(company, t); err != nil {
				next, last = append(next, t), err
			}
		}
		if len(next) == len(pending) {
			return fmt.Errorf("类型「%s」：%w", next[0].Name, last)
		}
		pending = next
	}
	// records pointed at first: a type's records after those of the types it refers to
	order := []string{}
	var visit func(id string, path []string)
	visit = func(id string, path []string) {
		if slices.Contains(order, id) || slices.Contains(path, id) {
			return
		}
		for _, t := range b.Types {
			if t.ID == id {
				for _, f := range t.Fields {
					if f.Kind == Ref && f.To != id {
						visit(f.To, append(path, id))
					}
				}
			}
		}
		order = append(order, id)
	}
	for _, t := range b.Types {
		visit(t.ID, nil)
	}
	for _, typ := range order {
		for _, r := range b.Records[typ] {
			if _, err := s.get(company, typ, r.ID); err == nil {
				if _, err := s.Update(company, typ, r.ID, by, r.Data); err != nil {
					return fmt.Errorf("%s/%s：%w", typ, r.ID, err)
				}
				continue
			}
			if _, err := s.Create(company, typ, by, r); err != nil {
				return fmt.Errorf("%s/%s：%w", typ, r.ID, err)
			}
		}
	}
	return nil
}

// Export is a company's types and records as a bundle.
func (s *Service) Export(company string) (*Bundle, error) {
	types, err := s.Types(company)
	if err != nil {
		return nil, err
	}
	b := &Bundle{Types: types, Records: map[string][]Record{}}
	for i := range b.Types {
		b.Types[i].Records = 0
		p, err := s.Records(company, b.Types[i].ID, Query{Limit: 500})
		if err != nil {
			return nil, err
		}
		for off := 500; off < p.Total; off += 500 {
			more, err := s.Records(company, b.Types[i].ID, Query{Limit: 500, Offset: off})
			if err != nil {
				return nil, err
			}
			p.Records = append(p.Records, more.Records...)
		}
		for j := range p.Records {
			p.Records[j].Title = ""
		}
		b.Records[b.Types[i].ID] = p.Records
	}
	return b, nil
}

// Seed imports a bundle into a company the first time only (a company that deletes what it was
// seeded with is not given it again).
func (s *Service) Seed(company string, b *Bundle) error {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM seeded WHERE company = ?`, company).Scan(&n)
	if n > 0 || b == nil {
		return nil
	}
	if err := s.Import(company, "", *b); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO seeded (company) VALUES (?)`, company)
	return err
}

// Forget drops a company's types and records (the company was deleted).
func (s *Service) Forget(company string) error {
	for _, q := range []string{`DELETE FROM records WHERE company = ?`, `DELETE FROM types WHERE company = ?`, `DELETE FROM seeded WHERE company = ?`} {
		if _, err := s.db.Exec(q, company); err != nil {
			return err
		}
	}
	return nil
}
