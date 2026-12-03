package athanor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	athanorv1 "github.com/liliang-cn/athanor/proto/athanor/v1"
	cortexv1 "github.com/liliang-cn/cortexdb/v2/pkg/rpc/v1"
)

// A company's own database (its ERP, or whatever holds its customers, parts and orders), read
// into Athanor's brain through Athanor's live-database workflow: the schema is read and every
// column classified, a person decides what leaves the database and what is masked, signs the
// plan they read, and only then is it run — again every few minutes if asked, each run replacing
// what the last one wrote. SmartFactory keeps the connection string (Athanor never stores it) in
// a file only this process can read, and never hands it back to the console.

// ERPConnection is what is kept per company. DSN is the credential.
type ERPConnection struct {
	Driver string `json:"driver"`
	DSN    string `json:"dsn"`
	Schema string `json:"schema,omitempty"`
	// Plan is the newest plan (a draft until it is signed); Signed is the one in force, whose
	// facts are read.
	Plan   string `json:"plan,omitempty"`
	Signed string `json:"signed,omitempty"`
	// Every is minutes between runs; 0 runs only when asked.
	Every     int       `json:"every,omitempty"`
	LastRun   time.Time `json:"lastRun,omitempty"`
	LastError string    `json:"lastError,omitempty"`
}

// ERPColumn is one column of a plan and what happens to it.
type ERPColumn struct {
	Table       string `json:"table"`
	Column      string `json:"column"`
	Type        string `json:"type,omitempty"`
	Kind        string `json:"kind,omitempty"` // the personal-data kind the classifier saw, if any
	Sensitivity int    `json:"sensitivity"`
	Action      string `json:"action"` // keep, mask, hash, redact, generalize, pseudonymize, drop
	Reason      string `json:"reason,omitempty"`
	By          string `json:"by,omitempty"`
	Enters      string `json:"enters,omitempty"` // what a sample value becomes in the brain
}

// ERPPlan is a plan as the console shows it.
type ERPPlan struct {
	ID       string      `json:"id"`
	State    string      `json:"state"` // draft, signed, superseded
	Hash     string      `json:"hash"`
	Source   string      `json:"source"` // the connection string without its password
	SignedBy string      `json:"signedBy,omitempty"`
	SignedAt time.Time   `json:"signedAt,omitempty"`
	Columns  []ERPColumn `json:"columns"`
}

// ERPRun is one run of the plan in force.
type ERPRun struct {
	ID        string    `json:"id"`
	Rows      int64     `json:"rows"`
	Facts     int64     `json:"facts"`
	Retracted int64     `json:"retracted,omitempty"`
	Drift     []string  `json:"drift,omitempty"`
	Gone      []string  `json:"gone,omitempty"`
	Errors    []string  `json:"errors,omitempty"`
	Started   time.Time `json:"started"`
	Ended     time.Time `json:"ended"`
	DryRun    bool      `json:"dryRun,omitempty"`
}

// ERPStatus is a company's connection, without its credential.
type ERPStatus struct {
	Connected bool     `json:"connected"`
	Driver    string   `json:"driver,omitempty"`
	Schema    string   `json:"schema,omitempty"`
	Every     int      `json:"every,omitempty"`
	Plan      *ERPPlan `json:"plan,omitempty"`
	Signed    string   `json:"signed,omitempty"`
	Runs      []ERPRun `json:"runs,omitempty"`
	LastError string   `json:"lastError,omitempty"`
}

// ERPChange overrides the treatment of one column of a draft.
type ERPChange struct {
	Table  string `json:"table"`
	Column string `json:"column"`
	Action string `json:"action"`
	Reason string `json:"reason,omitempty"`
}

var (
	// ErrNoERP is a company with no database connected.
	ErrNoERP = errors.New("没有接入 ERP 数据库")
	// ErrNotDraft is an amendment to a plan already signed: connect again for a new draft.
	ErrNotDraft = errors.New("计划已经签字生效，要改就重新读一次表结构")
	// ErrStaleHash is a signature over a plan that changed since it was read.
	ErrStaleHash = errors.New("计划在你看过之后改过，请刷新后再签")
)

// erpLocks serialises each company's ERP acts.
var erpLocks sync.Map // company -> *sync.Mutex

func erpLock(company string) func() {
	m, _ := erpLocks.LoadOrStore(company, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (s *Sync) erpPath(company string) string { return filepath.Join(s.dir, company+".erp.json") }

func (s *Sync) erpLoad(company string) (*ERPConnection, error) {
	b, err := os.ReadFile(s.erpPath(company))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c ERPConnection
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// erpSave writes the connection readable by this process's user only: it holds a password.
func (s *Sync) erpSave(company string, c *ERPConnection) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.erpPath(company) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.erpPath(company))
}

// erpStatus maps Athanor's refusals onto the ones the console words.
func erpStatus(err error) error {
	switch status.Code(err) {
	case codes.FailedPrecondition:
		if strings.Contains(err.Error(), "changed since") {
			return ErrStaleHash
		}
		if strings.Contains(err.Error(), "superseded") {
			return ErrNotDraft
		}
	case codes.PermissionDenied:
		return errors.New("Athanor 不允许连接这个数据库地址（ATHANOR_LIVEDB_HOSTS）")
	}
	if st, ok := status.FromError(err); ok {
		return errors.New(st.Message())
	}
	return err
}

// planJSON mirrors the part of Athanor's livedb.Plan the console shows.
type planJSON struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Hash   string `json:"hash"`
	Source struct {
		Redacted string `json:"redacted"`
	} `json:"source"`
	SignedBy string    `json:"signed_by"`
	SignedAt time.Time `json:"signed_at"`
	Columns  []struct {
		Table       string `json:"table"`
		Column      string `json:"column"`
		Type        string `json:"type"`
		Kind        string `json:"pii_kind"`
		Sensitivity int    `json:"sensitivity"`
		Action      string `json:"action"`
		Reason      string `json:"reason"`
		By          string `json:"by"`
		Enters      string `json:"enters"`
	} `json:"columns"`
}

func erpPlan(p *athanorv1.LivedbPlan) (*ERPPlan, error) {
	var j planJSON
	if err := json.Unmarshal(p.GetPlanJson(), &j); err != nil {
		return nil, fmt.Errorf("athanor plan: %w", err)
	}
	out := &ERPPlan{ID: p.GetId(), State: p.GetState(), Hash: p.GetHash(), Source: j.Source.Redacted, SignedBy: j.SignedBy, SignedAt: j.SignedAt}
	for _, c := range j.Columns {
		out.Columns = append(out.Columns, ERPColumn{Table: c.Table, Column: c.Column, Type: c.Type, Kind: c.Kind, Sensitivity: c.Sensitivity,
			Action: c.Action, Reason: c.Reason, By: c.By, Enters: c.Enters})
	}
	return out, nil
}

func erpRun(r *athanorv1.LivedbRun) ERPRun {
	t := func(s string) time.Time { v, _ := time.Parse(time.RFC3339Nano, s); return v }
	return ERPRun{ID: r.GetId(), Rows: r.GetRowsRead(), Facts: r.GetTriples(), Retracted: r.GetRetracted(), Drift: r.GetDrift(), Gone: r.GetGone(),
		Errors: r.GetErrors(), Started: t(r.GetStartedAt()), Ended: t(r.GetEndedAt()), DryRun: r.GetDryRun()}
}

// ERP is the company's connection: its newest plan and the last runs of the one in force.
func (s *Sync) ERP(ctx context.Context, company string) (ERPStatus, error) {
	c, err := s.erpLoad(company)
	if err != nil || c == nil {
		return ERPStatus{}, err
	}
	out := ERPStatus{Connected: true, Driver: c.Driver, Schema: c.Schema, Every: c.Every, Signed: c.Signed, LastError: c.LastError}
	if c.Plan != "" {
		p, err := s.c.gov.GetLivedbPlan(s.c.auth(ctx), &athanorv1.GetLivedbPlanRequest{Id: c.Plan})
		if err != nil {
			return out, erpStatus(err)
		}
		if out.Plan, err = erpPlan(p); err != nil {
			return out, err
		}
	}
	if c.Signed != "" {
		runs, err := s.c.gov.ListLivedbRuns(s.c.auth(ctx), &athanorv1.ListLivedbRunsRequest{Plan: c.Signed, Limit: 10})
		if err != nil {
			return out, erpStatus(err)
		}
		for _, r := range runs.GetRuns() {
			out.Runs = append(out.Runs, erpRun(r))
		}
	}
	return out, nil
}

// proposeOptions: a column with nothing personal in it is kept, and the classifier's call on
// every personal one stands until a person changes it. The installation is the company's own;
// what leaves its database is still decided column by column before anything is read.
const proposeOptions = `{"default_action":"keep","note":"SmartFactory"}`

// ConnectERP reads the database's schema into a new draft plan. The connection is kept only once
// Athanor could read it. An empty dsn reads the connected database's schema again (a column was
// added, or a treatment is to change) with the connection kept.
func (s *Sync) ConnectERP(ctx context.Context, company, driver, dsn, schema string) (ERPStatus, error) {
	driver, dsn, schema = strings.TrimSpace(driver), strings.TrimSpace(dsn), strings.TrimSpace(schema)
	if dsn == "" {
		kept, err := s.erpLoad(company)
		if err != nil {
			return ERPStatus{}, err
		}
		if kept == nil {
			return ERPStatus{}, errors.New("要填连接串")
		}
		driver, dsn, schema = kept.Driver, kept.DSN, kept.Schema
	}
	if driver != "postgres" && driver != "mysql" {
		return ERPStatus{}, errors.New("数据库类型只能是 postgres 或 mysql")
	}
	unlock := erpLock(company)
	p, err := s.c.gov.ProposeLivedbPlan(s.c.auth(ctx), &athanorv1.ProposeLivedbPlanRequest{Driver: driver, Dsn: dsn, Schema: schema, OptionsJson: []byte(proposeOptions)})
	if err != nil {
		unlock()
		return ERPStatus{}, erpStatus(err)
	}
	c, err := s.erpLoad(company)
	if err != nil {
		unlock()
		return ERPStatus{}, err
	}
	if c == nil {
		c = &ERPConnection{Every: 60}
	}
	if c.DSN != dsn {
		c.Signed = "" // another database: the plan in force was signed for the old one
	}
	c.Driver, c.DSN, c.Schema, c.Plan, c.LastError = driver, dsn, schema, p.GetId(), ""
	err = s.erpSave(company, c)
	unlock()
	if err != nil {
		return ERPStatus{}, err
	}
	return s.ERP(ctx, company)
}

// AmendERP changes columns of the draft; by is who decided.
func (s *Sync) AmendERP(ctx context.Context, company string, changes []ERPChange, by string) (ERPStatus, error) {
	c, err := s.erpLoad(company)
	if err != nil {
		return ERPStatus{}, err
	}
	if c == nil || c.Plan == "" {
		return ERPStatus{}, ErrNoERP
	}
	b, _ := json.Marshal(changes)
	if _, err := s.c.gov.AmendLivedbPlan(s.c.auth(ctx), &athanorv1.AmendLivedbPlanRequest{Id: c.Plan, ChangesJson: b, By: by}); err != nil {
		return ERPStatus{}, erpStatus(err)
	}
	return s.ERP(ctx, company)
}

// SignERP puts the draft the signer read (hash) in force and runs it.
func (s *Sync) SignERP(ctx context.Context, company, hash, by string) (ERPStatus, error) {
	unlock := erpLock(company)
	c, err := s.erpLoad(company)
	if err == nil && (c == nil || c.Plan == "") {
		err = ErrNoERP
	}
	if err != nil {
		unlock()
		return ERPStatus{}, err
	}
	if _, err := s.c.gov.SignLivedbPlan(s.c.auth(ctx), &athanorv1.SignLivedbPlanRequest{Id: c.Plan, Hash: hash, By: by, Note: "SmartFactory"}); err != nil {
		unlock()
		return ERPStatus{}, erpStatus(err)
	}
	c.Signed = c.Plan
	err = s.erpSave(company, c)
	unlock()
	if err != nil {
		return ERPStatus{}, err
	}
	if _, err := s.RunERP(ctx, company, false); err != nil {
		s.log.Warn("athanor: erp run after signing", "company", company, "err", err)
	}
	return s.ERP(ctx, company)
}

// RunERP runs the plan in force; a dry run reads and masks and writes nothing.
func (s *Sync) RunERP(ctx context.Context, company string, dry bool) (ERPRun, error) {
	unlock := erpLock(company)
	defer unlock()
	c, err := s.erpLoad(company)
	if err != nil {
		return ERPRun{}, err
	}
	if c == nil || c.Signed == "" {
		return ERPRun{}, errors.New("还没有签字生效的计划")
	}
	r, err := s.c.gov.RunLivedbPlan(s.c.auth(ctx), &athanorv1.RunLivedbPlanRequest{Plan: c.Signed, Dsn: c.DSN, DryRun: dry})
	if dry {
		if err != nil {
			return ERPRun{}, erpStatus(err)
		}
		return erpRun(r), nil
	}
	c.LastRun, c.LastError = time.Now(), ""
	if err != nil {
		err = erpStatus(err)
		c.LastError = err.Error()
	} else if len(r.GetErrors()) > 0 {
		c.LastError = r.GetErrors()[0]
	}
	if serr := s.erpSave(company, c); serr != nil && err == nil {
		err = serr
	}
	if err != nil {
		return ERPRun{}, err
	}
	return erpRun(r), nil
}

// SetERPEvery sets the minutes between runs; 0 runs only when asked.
func (s *Sync) SetERPEvery(company string, minutes int) error {
	unlock := erpLock(company)
	defer unlock()
	c, err := s.erpLoad(company)
	if err != nil {
		return err
	}
	if c == nil {
		return ErrNoERP
	}
	c.Every = max(0, min(minutes, 7*24*60))
	return s.erpSave(company, c)
}

// DisconnectERP forgets the connection and its credential. What its runs wrote stays in the
// brain under the plan that permitted it, and is no longer read.
func (s *Sync) DisconnectERP(company string) error {
	unlock := erpLock(company)
	defer unlock()
	err := os.Remove(s.erpPath(company))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// runDueERP runs every company's plan whose time has come.
func (s *Sync) runDueERP(ctx context.Context) {
	files, _ := filepath.Glob(filepath.Join(s.dir, "*.erp.json"))
	for _, f := range files {
		company := strings.TrimSuffix(filepath.Base(f), ".erp.json")
		c, err := s.erpLoad(company)
		if err != nil || c == nil || c.Signed == "" || c.Every <= 0 {
			continue
		}
		if time.Since(c.LastRun) < time.Duration(c.Every)*time.Minute {
			continue
		}
		if _, err := s.RunERP(ctx, company, false); err != nil {
			s.log.Warn("athanor: erp run", "company", company, "err", err)
		}
	}
}

// ERPRecord is one row of the company's database as the brain holds it.
type ERPRecord struct {
	Table  string            `json:"table"`
	Key    string            `json:"key"`
	Fields map[string]string `json:"fields"`
	// Links are the rows this one points at by foreign key, as "table key".
	Links map[string]string `json:"links,omitempty"`
	Read  string            `json:"read"` // when the run that wrote it read the database
	Grade string            `json:"grade"`
}

const maxRecords = 30

const (
	erpSubjects = `MATCH (s)-[r]->(o) WHERE r._source = $source AND (s.value CONTAINS $name OR o.value CONTAINS $name)
RETURN DISTINCT s.value LIMIT 12`
	erpPointing = `MATCH (s)-[r]->(o) WHERE r._source = $source AND o.value IN $subjects
RETURN DISTINCT s.value LIMIT 20`
	erpTriples = `MATCH (s)-[r]->(o) WHERE r._source = $source AND s.value IN $subjects
RETURN s.value, r.predicate, o.value, r._at, r._grade LIMIT 1000`
)

const (
	iriPrefix  = "urn:cortexdb:"
	propPrefix = "urn:cortexdb:prop:"
	relPrefix  = "urn:cortexdb:rel:"
)

// rowOf reads a row's table and key out of its IRI: urn:cortexdb:<namespace>:<table>:<key>.
func rowOf(iri string) (table, key string, ok bool) {
	rest, found := strings.CutPrefix(iri, iriPrefix)
	if !found {
		return "", "", false
	}
	_, id, found := strings.Cut(rest, ":")
	if !found {
		return "", "", false
	}
	table, key, found = strings.Cut(id, ":")
	return table, key, found && table != "" && key != ""
}

func (c *Client) cypher(ctx context.Context, query string, params map[string]any) ([][]any, error) {
	args, _ := json.Marshal(map[string]any{"query": query, "params": params})
	res, err := cortexv1.NewToolsServiceClient(c.conn).CallTool(c.auth(ctx), &cortexv1.CallToolRequest{Name: "graph_cypher_query", ArgsJson: string(args)})
	if err != nil {
		return nil, fmt.Errorf("athanor brain: %w", err)
	}
	var r struct {
		Rows  [][]any `json:"rows"`
		Error string  `json:"error"`
	}
	if err := json.Unmarshal([]byte(res.GetResultJson()), &r); err != nil {
		return nil, fmt.Errorf("athanor brain: %w", err)
	}
	if r.Error != "" {
		return nil, fmt.Errorf("athanor brain: %s", r.Error)
	}
	return r.Rows, nil
}

// Records is what the database said about each name, under the plan in force: the rows that
// mention it, and the rows that point at those (a customer's orders, an order's shipments).
func (c *Client) Records(ctx context.Context, plan string, names []string) ([]ERPRecord, error) {
	source := "athanor:livedb:" + plan
	seen := map[string]bool{}
	var subjects []string
	add := func(rows [][]any) {
		for _, row := range rows {
			if v, _ := row[0].(string); v != "" && !seen[v] {
				seen[v] = true
				subjects = append(subjects, v)
			}
		}
	}
	for _, name := range names {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		rows, err := c.cypher(ctx, erpSubjects, map[string]any{"source": source, "name": name})
		if err != nil {
			return nil, err
		}
		add(rows)
	}
	if len(subjects) == 0 {
		return []ERPRecord{}, nil
	}
	rows, err := c.cypher(ctx, erpPointing, map[string]any{"source": source, "subjects": subjects})
	if err != nil {
		return nil, err
	}
	add(rows)
	if len(subjects) > maxRecords {
		subjects = subjects[:maxRecords]
	}
	rows, err = c.cypher(ctx, erpTriples, map[string]any{"source": source, "subjects": subjects})
	if err != nil {
		return nil, err
	}
	byIRI := map[string]*ERPRecord{}
	for _, row := range rows {
		str := func(i int) string {
			if i < len(row) {
				if v, ok := row[i].(string); ok {
					return v
				}
			}
			return ""
		}
		table, key, ok := rowOf(str(0))
		if !ok {
			continue
		}
		rec := byIRI[str(0)]
		if rec == nil {
			rec = &ERPRecord{Table: table, Key: key, Fields: map[string]string{}, Read: str(3), Grade: str(4)}
			byIRI[str(0)] = rec
		}
		pred, obj := str(1), str(2)
		switch {
		case strings.HasPrefix(pred, propPrefix):
			rec.Fields[strings.TrimPrefix(pred, propPrefix)] = obj
		case strings.HasPrefix(pred, relPrefix):
			if t, k, ok := rowOf(obj); ok {
				if rec.Links == nil {
					rec.Links = map[string]string{}
				}
				rec.Links[strings.TrimPrefix(pred, relPrefix)] = t + " " + k
			}
		}
	}
	out := make([]ERPRecord, 0, len(byIRI))
	for _, iri := range subjects {
		if rec := byIRI[iri]; rec != nil {
			out = append(out, *rec)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Table < out[j].Table })
	return out, nil
}
