package pipelines

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/liliang-cn/cortexdb/v2/pkg/connector"
	"github.com/liliang-cn/cortexdb/v2/pkg/core"
	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"
	"github.com/liliang-cn/cortexdb/v2/pkg/importflow"
	_ "modernc.org/sqlite"
)

// CDCPipeline is one company database sync configuration kept on disk (0600).
type CDCPipeline struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// Driver: postgres | mysql | sqlite
	Driver string `json:"driver"`
	// Mode: realtime (PG logical replication / MySQL binlog) | poll (scheduled incremental cursor)
	Mode string `json:"mode"`
	DSN  string `json:"dsn"`
	// Schema is the database schema (Postgres default "public").
	Schema string `json:"schema,omitempty"`
	// Tables restricts introspection & sync to specific tables (empty = all base tables).
	Tables []string `json:"tables,omitempty"`
	// Realtime options: PG publication+slot, MySQL server_id.
	Publication string `json:"publication,omitempty"`
	Slot        string `json:"slot,omitempty"`
	ServerID    uint32 `json:"server_id,omitempty"`
	// Polling options: EveryMinutes between polls, BatchSize rows per poll, Cursors per table.
	EveryMinutes int                     `json:"every_minutes,omitempty"`
	BatchSize    int                     `json:"batch_size,omitempty"`
	Cursors      []connector.TableCursor `json:"cursors,omitempty"`
	// Schema-first governance: reviewed & signed MaskingPlan + MappingPlan.
	Plan    *connector.MaskingPlan  `json:"plan,omitempty"`
	Mapping *importflow.MappingPlan `json:"mapping,omitempty"`
	Columns map[string][]importflow.Column `json:"columns,omitempty"`

	// Runtime persisted stats.
	EventsTotal int64      `json:"events_total,omitempty"`
	LastSyncAt  *time.Time `json:"last_sync_at,omitempty"`
	LastEventAt *time.Time `json:"last_event_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// CDCInput creates or updates a CDC pipeline. Empty DSN on update preserves the stored credential.
type CDCInput struct {
	ID           string                  `json:"id,omitempty"`
	Name         string                  `json:"name"`
	Driver       string                  `json:"driver"`
	Mode         string                  `json:"mode"`
	DSN          string                  `json:"dsn,omitempty"`
	Schema       string                  `json:"schema,omitempty"`
	Tables       []string                `json:"tables,omitempty"`
	Publication  string                  `json:"publication,omitempty"`
	Slot         string                  `json:"slot,omitempty"`
	ServerID     uint32                  `json:"server_id,omitempty"`
	EveryMinutes int                     `json:"every_minutes,omitempty"`
	BatchSize    int                     `json:"batch_size,omitempty"`
	Cursors      []connector.TableCursor `json:"cursors,omitempty"`
}

// ColumnPatch overrides one column's masking action before signing.
type ColumnPatch struct {
	Table  string               `json:"table"`
	Column string               `json:"column"`
	Action connector.MaskAction `json:"action"`
	Reason string               `json:"reason,omitempty"`
}

// CDCView is the credential-safe status view of a CDC pipeline.
type CDCView struct {
	ID           string                  `json:"id"`
	Name         string                  `json:"name"`
	Enabled      bool                    `json:"enabled"`
	Running      bool                    `json:"running"`
	Driver       string                  `json:"driver"`
	Mode         string                  `json:"mode"`
	Source       string                  `json:"source"` // redacted DSN
	Schema       string                  `json:"schema,omitempty"`
	Tables       []string                `json:"tables,omitempty"`
	Publication  string                  `json:"publication,omitempty"`
	Slot         string                  `json:"slot,omitempty"`
	ServerID     uint32                  `json:"server_id,omitempty"`
	EveryMinutes int                     `json:"every_minutes,omitempty"`
	BatchSize    int                     `json:"batch_size,omitempty"`
	Cursors      []connector.TableCursor `json:"cursors,omitempty"`
	Plan         *connector.MaskingPlan  `json:"plan,omitempty"`
	Signed       bool                    `json:"signed"`
	Checkpoint   *connector.Checkpoint   `json:"checkpoint,omitempty"`
	EventsTotal  int64                   `json:"events_total"`
	LastSyncAt   *time.Time              `json:"last_sync_at,omitempty"`
	LastEventAt  *time.Time              `json:"last_event_at,omitempty"`
	LastError    string                  `json:"last_error,omitempty"`
	UpdatedAt    time.Time               `json:"updated_at"`
}

type cdcRuntime struct {
	cancel  context.CancelFunc
	running atomic.Bool
	events  atomic.Int64
	mu      sync.Mutex
	lastErr string
}

var validID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

// RedactDSN removes passwords from postgres/mysql/sqlite connection strings for display.
func RedactDSN(driver, dsn string) string {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return ""
	}
	if driver == "sqlite" {
		return "sqlite://" + dsn
	}
	if u, err := url.Parse(dsn); err == nil && u.Host != "" {
		if u.User != nil {
			u.User = url.User(u.User.Username())
		}
		return u.String()
	}
	// MySQL DSN form: user:pass@tcp(host:3306)/db
	if at := strings.IndexByte(dsn, '@'); at > 0 {
		left := dsn[:at]
		if col := strings.IndexByte(left, ':'); col >= 0 {
			left = left[:col]
		}
		return driver + "://" + left + "@" + dsn[at+1:]
	}
	return driver + "://***"
}

func (s *Service) rtKey(company, id string) string { return company + "/" + id }

func (s *Service) viewLocked(ctx context.Context, company string, p *CDCPipeline) CDCView {
	v := CDCView{
		ID:           p.ID,
		Name:         p.Name,
		Enabled:      p.Enabled,
		Driver:       p.Driver,
		Mode:         p.Mode,
		Source:       RedactDSN(p.Driver, p.DSN),
		Schema:       p.Schema,
		Tables:       slices.Clone(p.Tables),
		Publication:  p.Publication,
		Slot:         p.Slot,
		ServerID:     p.ServerID,
		EveryMinutes: p.EveryMinutes,
		BatchSize:    p.BatchSize,
		Cursors:      slices.Clone(p.Cursors),
		Plan:         p.Plan,
		Signed:       p.Plan != nil && p.Plan.IsSigned(),
		EventsTotal:  p.EventsTotal,
		LastSyncAt:   p.LastSyncAt,
		LastEventAt:  p.LastEventAt,
		LastError:    p.LastError,
		UpdatedAt:    p.UpdatedAt,
	}
	if rt, ok := s.rt[s.rtKey(company, p.ID)]; ok {
		v.Running = rt.running.Load()
		v.EventsTotal += rt.events.Load()
		rt.mu.Lock()
		if rt.lastErr != "" {
			v.LastError = rt.lastErr
		}
		rt.mu.Unlock()
	}
	if s.KB != nil {
		if db, err := s.KB.DB(company); err == nil {
			if cp, err := connector.NewSQLiteCheckpointStore(db); err == nil {
				if pos, ok, err := cp.Load(ctx, s.sourceKey(company, p.ID)); err == nil && ok {
					v.Checkpoint = &pos
				}
			}
		}
	}
	return v
}

func (s *Service) sourceKey(company, id string) string {
	return "smartfactory:cdc:" + company + ":" + id
}

// SaveCDC creates or updates a CDC pipeline configuration.
func (s *Service) SaveCDC(ctx context.Context, company string, in CDCInput) (CDCView, error) {
	driver := strings.ToLower(strings.TrimSpace(in.Driver))
	if driver != "postgres" && driver != "mysql" && driver != "sqlite" {
		return CDCView{}, errors.New("driver 只能是 postgres、mysql 或 sqlite")
	}
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode == "" {
		if driver == "sqlite" {
			mode = "poll"
		} else {
			mode = "realtime"
		}
	}
	if mode != "realtime" && mode != "poll" {
		return CDCView{}, errors.New("mode 只能是 realtime 或 poll")
	}
	if driver == "sqlite" && mode == "realtime" {
		return CDCView{}, errors.New("sqlite 只支持 poll 定时增量同步")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return CDCView{}, errors.New("请填写同步管道名称")
	}
	id := strings.ToLower(strings.TrimSpace(in.ID))
	if id == "" {
		id = "cdc-" + uuid.NewString()[:8]
	} else if !validID.MatchString(id) {
		return CDCView{}, errors.New("管道 ID 只能用小写字母、数字、- 和 _")
	}
	if mode == "realtime" && driver == "postgres" && (strings.TrimSpace(in.Publication) == "" || strings.TrimSpace(in.Slot) == "") {
		return CDCView{}, errors.New("PostgreSQL 实时 CDC 需要填写 publication 和 slot")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loadLocked(company)
	var existing *CDCPipeline
	for _, p := range st.CDC {
		if p.ID == id {
			existing = p
			break
		}
	}
	dsn := strings.TrimSpace(in.DSN)
	if dsn == "" && existing != nil {
		dsn = existing.DSN
	}
	if dsn == "" {
		return CDCView{}, errors.New("请填写数据库连接串")
	}

	every := in.EveryMinutes
	if mode == "poll" {
		if every <= 0 {
			every = 5
		}
		every = min(every, 7*24*60)
	}
	batch := in.BatchSize
	if batch <= 0 {
		batch = 500
	}
	srvID := in.ServerID
	if driver == "mysql" && mode == "realtime" && srvID == 0 {
		srvID = 1001
	}

	now := s.Now()
	if existing == nil {
		existing = &CDCPipeline{ID: id}
		st.CDC = append(st.CDC, existing)
	} else if existing.DSN != dsn || existing.Driver != driver || existing.Schema != strings.TrimSpace(in.Schema) {
		// Source changed: require re-introspect & re-sign.
		existing.Plan = nil
		existing.Mapping = nil
		existing.Columns = nil
		existing.Enabled = false
	}
	existing.Name = name
	existing.Driver = driver
	existing.Mode = mode
	existing.DSN = dsn
	existing.Schema = strings.TrimSpace(in.Schema)
	existing.Tables = slices.Clone(in.Tables)
	existing.Publication = strings.TrimSpace(in.Publication)
	existing.Slot = strings.TrimSpace(in.Slot)
	existing.ServerID = srvID
	existing.EveryMinutes = every
	existing.BatchSize = batch
	if len(in.Cursors) > 0 {
		existing.Cursors = slices.Clone(in.Cursors)
	}
	existing.UpdatedAt = now
	if err := s.saveLocked(company, st); err != nil {
		return CDCView{}, err
	}
	return s.viewLocked(ctx, company, existing), nil
}

// DeleteCDC stops and removes a CDC pipeline.
func (s *Service) DeleteCDC(company, id string) error {
	s.stopRealtime(company, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loadLocked(company)
	before := len(st.CDC)
	st.CDC = slices.DeleteFunc(st.CDC, func(p *CDCPipeline) bool { return p.ID == id })
	if len(st.CDC) == before {
		return ErrNotFound
	}
	return s.saveLocked(company, st)
}

// IntrospectCDC reads the database schema (read-only), classifies PII columns, and saves
// an unsigned MaskingPlan draft + default MappingPlan and polling cursors.
func (s *Service) IntrospectCDC(ctx context.Context, company, id string) (CDCView, error) {
	s.mu.Lock()
	st := s.loadLocked(company)
	p := findPipeline(st.CDC, id)
	if p == nil {
		s.mu.Unlock()
		return CDCView{}, ErrNotFound
	}
	cfg := *p
	s.mu.Unlock()

	src, err := openSchemaSource(cfg)
	if err != nil {
		return CDCView{}, fmt.Errorf("连接源库失败：%w", err)
	}
	defer src.Close()

	schemas, err := src.Schemas(ctx)
	if err != nil {
		return CDCView{}, fmt.Errorf("读取表结构失败：%w", err)
	}
	if len(schemas) == 0 {
		return CDCView{}, errors.New("目标库里没有找到可读取的表")
	}

	plan, err := connector.BuildMaskingPlan(ctx, src, connector.NewRuleClassifier(), connector.PlanOptions{
		DefaultAction:   connector.ActionKeep,
		ScanTextColumns: true,
	})
	if err != nil {
		return CDCView{}, fmt.Errorf("生成脱敏计划失败：%w", err)
	}

	mapping, cols, cursors := buildDefaultMappingAndCursors(schemas, cfg.Cursors)

	s.mu.Lock()
	defer s.mu.Unlock()
	st = s.loadLocked(company)
	p = findPipeline(st.CDC, id)
	if p == nil {
		return CDCView{}, ErrNotFound
	}
	p.Plan = &plan
	p.Mapping = &mapping
	p.Columns = cols
	if len(p.Cursors) == 0 {
		p.Cursors = cursors
	}
	p.Enabled = false
	p.LastError = ""
	p.UpdatedAt = s.Now()
	if err := s.saveLocked(company, st); err != nil {
		return CDCView{}, err
	}
	return s.viewLocked(ctx, company, p), nil
}

// AmendCDCPlan updates column masking actions on a pipeline's plan and clears any existing signature.
func (s *Service) AmendCDCPlan(ctx context.Context, company, id string, patches []ColumnPatch) (CDCView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loadLocked(company)
	p := findPipeline(st.CDC, id)
	if p == nil {
		return CDCView{}, ErrNotFound
	}
	if p.Plan == nil {
		return CDCView{}, ErrNoPlan
	}
	validAction := map[connector.MaskAction]bool{
		connector.ActionKeep: true, connector.ActionMask: true, connector.ActionHash: true,
		connector.ActionRedact: true, connector.ActionGeneralize: true,
		connector.ActionPseudonymize: true, connector.ActionDrop: true,
	}
	for _, ch := range patches {
		if !validAction[ch.Action] {
			return CDCView{}, fmt.Errorf("%w：不支持的脱敏动作 %s", ErrInvalid, ch.Action)
		}
		found := false
		for i := range p.Plan.Columns {
			c := &p.Plan.Columns[i]
			if c.Table == ch.Table && c.Column == ch.Column {
				c.Action = ch.Action
				c.Source = "human"
				if ch.Reason != "" {
					c.Reason = ch.Reason
				}
				found = true
				break
			}
		}
		if !found {
			return CDCView{}, fmt.Errorf("%w：表结构里没有 %s.%s", ErrInvalid, ch.Table, ch.Column)
		}
	}
	p.Plan.SignedBy = ""
	p.Plan.SignedAt = time.Time{}
	p.UpdatedAt = s.Now()
	if err := s.saveLocked(company, st); err != nil {
		return CDCView{}, err
	}
	return s.viewLocked(ctx, company, p), nil
}

// SignCDCPlan signs the reviewed MaskingPlan so the pipeline is permitted to run.
func (s *Service) SignCDCPlan(ctx context.Context, company, id, by string) (CDCView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loadLocked(company)
	p := findPipeline(st.CDC, id)
	if p == nil {
		return CDCView{}, ErrNotFound
	}
	if p.Plan == nil {
		return CDCView{}, ErrNoPlan
	}
	now := s.Now()
	p.Plan.Sign(by, now)
	p.UpdatedAt = now
	if err := s.saveLocked(company, st); err != nil {
		return CDCView{}, err
	}
	return s.viewLocked(ctx, company, p), nil
}

// StartCDC enables a signed CDC pipeline (launching the realtime watcher or enabling scheduled polling).
func (s *Service) StartCDC(ctx context.Context, company, id string) (CDCView, error) {
	s.mu.Lock()
	st := s.loadLocked(company)
	p := findPipeline(st.CDC, id)
	if p == nil {
		s.mu.Unlock()
		return CDCView{}, ErrNotFound
	}
	if p.Plan == nil || !p.Plan.IsSigned() {
		s.mu.Unlock()
		return CDCView{}, ErrUnsigned
	}
	p.Enabled = true
	p.LastError = ""
	p.UpdatedAt = s.Now()
	mode := p.Mode
	runCtx := s.runCtx
	if runCtx == nil {
		runCtx = context.Background()
	}
	if err := s.saveLocked(company, st); err != nil {
		s.mu.Unlock()
		return CDCView{}, err
	}
	s.mu.Unlock()

	if mode == "realtime" {
		s.startRealtime(runCtx, company, id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p = findPipeline(s.loadLocked(company).CDC, id)
	return s.viewLocked(ctx, company, p), nil
}

// StopCDC pauses a CDC pipeline and stops any running realtime watcher.
func (s *Service) StopCDC(ctx context.Context, company, id string) (CDCView, error) {
	s.stopRealtime(company, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loadLocked(company)
	p := findPipeline(st.CDC, id)
	if p == nil {
		return CDCView{}, ErrNotFound
	}
	p.Enabled = false
	p.UpdatedAt = s.Now()
	if err := s.saveLocked(company, st); err != nil {
		return CDCView{}, err
	}
	return s.viewLocked(ctx, company, p), nil
}

// SyncCDCNow performs one immediate incremental sync pass for a signed polling pipeline.
func (s *Service) SyncCDCNow(ctx context.Context, company, id string) (CDCView, error) {
	if s.KB == nil {
		return CDCView{}, errors.New("这台服务器没有启用知识库")
	}
	s.mu.Lock()
	st := s.loadLocked(company)
	p := findPipeline(st.CDC, id)
	if p == nil {
		s.mu.Unlock()
		return CDCView{}, ErrNotFound
	}
	if p.Plan == nil || !p.Plan.IsSigned() {
		s.mu.Unlock()
		return CDCView{}, ErrUnsigned
	}
	cfg := *p
	s.mu.Unlock()

	if cfg.Mode == "realtime" {
		return s.StartCDC(ctx, company, id)
	}
	n, err := s.runCDCPass(ctx, company, cfg)

	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	st = s.loadLocked(company)
	p = findPipeline(st.CDC, id)
	if p == nil {
		return CDCView{}, ErrNotFound
	}
	p.LastSyncAt = &now
	if err != nil {
		p.LastError = err.Error()
	} else {
		p.LastError = ""
		if n > 0 {
			p.EventsTotal += n
			p.LastEventAt = &now
		}
	}
	p.UpdatedAt = now
	_ = s.saveLocked(company, st)
	return s.viewLocked(ctx, company, p), err
}

func (s *Service) startRealtime(parent context.Context, company, id string) {
	key := s.rtKey(company, id)
	s.stopRealtime(company, id)

	ctx, cancel := context.WithCancel(parent)
	rt := &cdcRuntime{cancel: cancel}
	rt.running.Store(true)
	s.mu.Lock()
	s.rt[key] = rt
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer rt.running.Store(false)
		backoff := 2 * time.Second
		for {
			if ctx.Err() != nil {
				return
			}
			s.mu.Lock()
			p := findPipeline(s.loadLocked(company).CDC, id)
			if p == nil || !p.Enabled || p.Plan == nil || !p.Plan.IsSigned() {
				s.mu.Unlock()
				return
			}
			cfg := *p
			s.mu.Unlock()

			n, err := s.runCDCPass(ctx, company, cfg)
			now := s.Now()
			s.mu.Lock()
			st := s.loadLocked(company)
			if p := findPipeline(st.CDC, id); p != nil {
				p.LastSyncAt = &now
				if n > 0 {
					p.EventsTotal += n
					p.LastEventAt = &now
				}
				if err != nil && !errors.Is(err, context.Canceled) {
					p.LastError = err.Error()
				} else if err == nil {
					p.LastError = ""
				}
				_ = s.saveLocked(company, st)
			}
			s.mu.Unlock()

			if ctx.Err() != nil {
				return
			}
			if err != nil {
				rt.mu.Lock()
				rt.lastErr = err.Error()
				rt.mu.Unlock()
				s.Log.Warn("pipelines: realtime cdc stream interrupted, retrying", "company", company, "id", id, "err", err, "backoff", backoff)
			} else {
				backoff = 2 * time.Second
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 30*time.Second)
		}
	}()
}

func (s *Service) stopRealtime(company, id string) {
	key := s.rtKey(company, id)
	s.mu.Lock()
	rt, ok := s.rt[key]
	if ok {
		delete(s.rt, key)
	}
	s.mu.Unlock()
	if ok && rt.cancel != nil {
		rt.cancel()
	}
}

func (s *Service) stopAllRealtime() {
	s.mu.Lock()
	all := make([]*cdcRuntime, 0, len(s.rt))
	for k, rt := range s.rt {
		all = append(all, rt)
		delete(s.rt, k)
	}
	s.mu.Unlock()
	for _, rt := range all {
		if rt.cancel != nil {
			rt.cancel()
		}
	}
}

func (s *Service) runCDCPass(ctx context.Context, company string, cfg CDCPipeline) (int64, error) {
	db, err := s.KB.DB(company)
	if err != nil {
		return 0, err
	}
	kp, err := s.companyKey(company)
	if err != nil {
		return 0, err
	}
	vault, err := s.companyVault(company)
	if err != nil {
		return 0, err
	}
	desens, err := connector.NewDesensitizer(*cfg.Plan, connector.DesensitizerOptions{
		Tenant:      company,
		KeyProvider: kp,
		Vault:       vault,
	})
	if err != nil {
		return 0, err
	}
	cp, err := connector.NewSQLiteCheckpointStore(db)
	if err != nil {
		return 0, err
	}
	src, err := openChangeSource(cfg)
	if err != nil {
		return 0, err
	}
	defer src.Close()

	mapping := importflow.MappingPlan{}
	if cfg.Mapping != nil {
		mapping = cloneMapping(*cfg.Mapping)
	}
	// Strip Table from the per-row Watcher mapping because Watcher invokes importflow
	// one row at a time (which would overwrite the imported table on every row).
	// Instead, we capture change events and sync the typed SQLite tables atomically.
	watcherMapping := cloneMapping(mapping)
	for tbl, tp := range watcherMapping.Tables {
		if tp.Table != nil {
			tp.Table = nil
			watcherMapping.Tables[tbl] = tp
		}
	}

	var pendingMu sync.Mutex
	pendingTables := map[string][]connector.ChangeEvent{}
	var count atomic.Int64
	wrapped := &countingSource{
		inner: src,
		count: &count,
		onEvent: func(ev connector.ChangeEvent) error {
			tp, ok := mapping.Tables[ev.Table]
			if !ok || tp.Skip || tp.Table == nil {
				return nil
			}
			if cfg.Mode == "realtime" {
				return s.syncImportedTable(ctx, db, company, cfg, mapping, desens, ev.Table, []connector.ChangeEvent{ev})
			}
			pendingMu.Lock()
			pendingTables[ev.Table] = append(pendingTables[ev.Table], ev)
			pendingMu.Unlock()
			return nil
		},
	}
	w, err := connector.NewWatcher(db, wrapped, connector.WatcherOptions{
		SourceKey:    s.sourceKey(company, cfg.ID),
		Desensitizer: desens,
		Mapping:      watcherMapping,
		Checkpoint:   cp,
		Columns:      cfg.Columns,
	})
	if err != nil {
		return 0, err
	}
	if err := w.Run(ctx); err != nil {
		return count.Load(), err
	}
	if len(pendingTables) > 0 {
		if err := s.syncImportedTables(ctx, db, company, cfg, mapping, desens, pendingTables); err != nil {
			return count.Load(), err
		}
	}
	return count.Load(), nil
}

// ListCDCTables returns all imported SQLite tables stored in the company's CortexDB.
func (s *Service) ListCDCTables(ctx context.Context, company string) ([]cortexdb.ImportedTable, error) {
	if s.KB == nil {
		return nil, errors.New("这台服务器没有启用知识库")
	}
	db, err := s.KB.DB(company)
	if err != nil {
		return nil, err
	}
	tables, err := db.ListImportedTables(ctx)
	if err != nil {
		return nil, err
	}
	if tables == nil {
		tables = []cortexdb.ImportedTable{}
	}
	return tables, nil
}

// QueryCDCTable executes a read-only SELECT query against the company's CDC imported SQLite tables.
func (s *Service) QueryCDCTable(ctx context.Context, company, query string, limit int) (*cortexdb.ImportedTableQueryResponse, error) {
	if s.KB == nil {
		return nil, errors.New("这台服务器没有启用知识库")
	}
	sqlText := strings.TrimSpace(query)
	if sqlText == "" {
		return nil, fmt.Errorf("%w：请提供 SQL 查询语句", ErrInvalid)
	}
	upper := strings.ToUpper(sqlText)
	if !strings.HasPrefix(upper, "SELECT") && !strings.HasPrefix(upper, "WITH") {
		return nil, fmt.Errorf("%w：只允许执行只读 SELECT / WITH 查询", ErrInvalid)
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	db, err := s.KB.DB(company)
	if err != nil {
		return nil, err
	}
	res, err := db.QueryImportedTables(ctx, cortexdb.ImportedTableQueryRequest{
		SQL:       sqlText,
		MaxRows:   limit,
		TimeoutMS: 10000,
	})
	if err != nil {
		if errors.Is(err, core.ErrGuardedReadRefused) {
			return nil, fmt.Errorf("%w：%v", ErrInvalid, err)
		}
		return nil, err
	}
	return res, nil
}

func (s *Service) syncImportedTables(
	ctx context.Context,
	db *cortexdb.DB,
	company string,
	cfg CDCPipeline,
	mapping importflow.MappingPlan,
	desens *connector.Desensitizer,
	pending map[string][]connector.ChangeEvent,
) error {
	names := make([]string, 0, len(pending))
	for tbl := range pending {
		names = append(names, tbl)
	}
	sort.Strings(names)
	for _, tbl := range names {
		if err := s.syncImportedTable(ctx, db, company, cfg, mapping, desens, tbl, pending[tbl]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) syncImportedTable(
	ctx context.Context,
	db *cortexdb.DB,
	company string,
	cfg CDCPipeline,
	mapping importflow.MappingPlan,
	desens *connector.Desensitizer,
	table string,
	events []connector.ChangeEvent,
) error {
	tp := mapping.Tables[table]
	if tp.Skip || tp.Table == nil || len(events) == 0 {
		return nil
	}
	targetName := table
	if tp.Table.Name != "" {
		targetName = tp.Table.Name
	}

	rawCols := cfg.Columns[table]
	if len(rawCols) == 0 {
		seen := map[string]bool{}
		for _, ev := range events {
			for k := range ev.Row.Values {
				seen[k] = true
			}
		}
		names := make([]string, 0, len(seen))
		for k := range seen {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, n := range names {
			rawCols = append(rawCols, importflow.Column{Name: n, Type: cortexdb.ImportedTypeText})
		}
	}

	// Keep only columns permitted by the signed MaskingPlan (mirrors Desensitizer.keptColumns).
	keptCols := make([]cortexdb.ImportedColumn, 0, len(rawCols))
	keptSet := make(map[string]bool, len(rawCols))
	for _, c := range rawCols {
		action := connector.ActionDrop
		if cfg.Plan != nil {
			if r, ok := cfg.Plan.RuleFor(table, c.Name); ok {
				action = r.Action
			} else if cfg.Plan.TextScanFor(table, c.Name) {
				action = connector.ActionKeep
			}
		}
		if action == connector.ActionDrop {
			continue
		}
		colType := normalizeColumnType(c.Type)
		if action != connector.ActionKeep {
			colType = cortexdb.ImportedTypeText
		}
		keptCols = append(keptCols, cortexdb.ImportedColumn{Name: c.Name, Type: colType})
		keptSet[c.Name] = true
	}
	if len(keptCols) == 0 {
		return nil
	}

	// Determine stable primary key columns for upserts/deletes.
	var keyCols []string
	for _, tc := range cfg.Cursors {
		if tc.Table == table {
			for _, k := range tc.KeyColumns {
				if keptSet[k] {
					keyCols = append(keyCols, k)
				}
			}
			break
		}
	}
	if len(keyCols) == 0 && tp.RAG != nil && tp.RAG.IDColumn != "" && keptSet[tp.RAG.IDColumn] {
		keyCols = []string{tp.RAG.IDColumn}
	}
	if len(keyCols) == 0 {
		keyCols = []string{keptCols[0].Name}
	}

	// Load existing rows if this imported table already exists.
	var existingName string
	if existingTables, err := db.ListImportedTables(ctx); err == nil {
		for _, t := range existingTables {
			if t.SourceTable == targetName {
				existingName = t.Name
				break
			}
		}
	}

	var rows [][]any
	keyIdx := map[string]int{}
	if existingName != "" {
		const pageSize = 5000
		for offset := 0; ; offset += pageSize {
			q := fmt.Sprintf("SELECT * FROM %s LIMIT %d OFFSET %d", quoteIdent(existingName), pageSize, offset)
			res, err := db.QueryImportedTables(ctx, cortexdb.ImportedTableQueryRequest{
				SQL:     q,
				MaxRows: pageSize,
			})
			if err != nil {
				return err
			}
			colPos := make(map[string]int, len(res.Columns))
			for i, c := range res.Columns {
				colPos[c] = i
			}
			for _, erow := range res.Rows {
				mapped := make([]any, len(keptCols))
				for i, kc := range keptCols {
					if pos, ok := colPos[kc.Name]; ok && pos < len(erow) {
						mapped[i] = erow[pos]
					}
				}
				k := compositeKeyFromRow(mapped, keptCols, keyCols)
				if idx, ok := keyIdx[k]; ok {
					rows[idx] = mapped
				} else {
					keyIdx[k] = len(rows)
					rows = append(rows, mapped)
				}
			}
			if len(res.Rows) < pageSize {
				break
			}
		}
	}

	// Apply desensitized incremental events on top of existing rows.
	for _, ev := range events {
		if ev.Op == connector.OpDelete {
			keyRec := importflow.Record{Table: table, Values: map[string]string{}, Nulls: map[string]bool{}}
			for k, v := range ev.Key {
				keyRec.Values[k] = v
			}
			dkey, err := desens.Apply(ctx, keyRec)
			if err != nil {
				return err
			}
			k := compositeKeyFromMap(dkey.Values, keyCols)
			if idx, ok := keyIdx[k]; ok {
				rows[idx] = nil
				delete(keyIdx, k)
			}
			continue
		}
		drow, err := desens.Apply(ctx, ev.Row)
		if err != nil {
			return err
		}
		mapped := make([]any, len(keptCols))
		for i, kc := range keptCols {
			mapped[i] = typedTableValue(kc.Type, drow, kc.Name)
		}
		k := compositeKeyFromMap(drow.Values, keyCols)
		if idx, ok := keyIdx[k]; ok {
			rows[idx] = mapped
		} else {
			keyIdx[k] = len(rows)
			rows = append(rows, mapped)
		}
	}

	// Compact non-deleted rows and replace the imported table atomically.
	finalRows := make([][]any, 0, len(rows))
	for _, r := range rows {
		if r != nil {
			finalRows = append(finalRows, r)
		}
	}
	w, err := db.BeginImportedTable(ctx, cortexdb.ImportedTableSpec{
		SourceTable: targetName,
		Source:      "cdc:" + cfg.Driver,
		Provenance: map[string]string{
			"pipeline_id": cfg.ID,
			"company":     company,
		},
		Columns: keptCols,
	})
	if err != nil {
		return err
	}
	const batchSize = 500
	for i := 0; i < len(finalRows); i += batchSize {
		end := min(i+batchSize, len(finalRows))
		if err := w.Append(ctx, finalRows[i:end]); err != nil {
			_ = w.Abort(context.WithoutCancel(ctx))
			return err
		}
	}
	if _, err := w.Commit(ctx); err != nil {
		_ = w.Abort(context.WithoutCancel(ctx))
		return err
	}
	return nil
}

func normalizeColumnType(raw string) string {
	t := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	switch {
	case t == cortexdb.ImportedTypeInteger || strings.Contains(t, "int"):
		return cortexdb.ImportedTypeInteger
	case t == cortexdb.ImportedTypeNumber || strings.Contains(t, "real") || strings.Contains(t, "floa") ||
		strings.Contains(t, "doub") || strings.Contains(t, "num") || strings.Contains(t, "dec"):
		return cortexdb.ImportedTypeNumber
	case t == cortexdb.ImportedTypeTimestamp || strings.Contains(t, "time") || strings.Contains(t, "date"):
		return cortexdb.ImportedTypeTimestamp
	default:
		return cortexdb.ImportedTypeText
	}
}

func typedTableValue(colType string, rec importflow.Record, col string) any {
	if rec.Nulls[col] {
		return nil
	}
	v, ok := rec.Values[col]
	if !ok {
		return nil
	}
	switch colType {
	case cortexdb.ImportedTypeInteger:
		if v == "" {
			return nil
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	case cortexdb.ImportedTypeNumber:
		if v == "" {
			return nil
		}
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	case cortexdb.ImportedTypeTimestamp:
		if v == "" {
			return nil
		}
	}
	return v
}

func compositeKeyFromMap(vals map[string]string, keyCols []string) string {
	parts := make([]string, len(keyCols))
	for i, k := range keyCols {
		parts[i] = vals[k]
	}
	return strings.Join(parts, "\x1f")
}

func compositeKeyFromRow(row []any, cols []cortexdb.ImportedColumn, keyCols []string) string {
	idxByName := make(map[string]int, len(cols))
	for i, c := range cols {
		idxByName[c.Name] = i
	}
	parts := make([]string, len(keyCols))
	for i, k := range keyCols {
		if pos, ok := idxByName[k]; ok && pos < len(row) && row[pos] != nil {
			parts[i] = fmt.Sprint(row[pos])
		}
	}
	return strings.Join(parts, "\x1f")
}

// countingSource wraps a ChangeSource while preserving checkpoint interfaces if supported.
type countingSource struct {
	inner   connector.ChangeSource
	count   *atomic.Int64
	onEvent func(connector.ChangeEvent) error
}

func (c *countingSource) Changes(ctx context.Context, fn func(connector.ChangeEvent) error) error {
	return c.inner.Changes(ctx, func(ev connector.ChangeEvent) error {
		if err := fn(ev); err != nil {
			return err
		}
		if c.onEvent != nil {
			if err := c.onEvent(ev); err != nil {
				return err
			}
		}
		c.count.Add(1)
		return nil
	})
}

func (c *countingSource) Close() error { return c.inner.Close() }

func (c *countingSource) WatermarkJSON() (string, error) {
	type wm interface{ WatermarkJSON() (string, error) }
	if x, ok := c.inner.(wm); ok {
		return x.WatermarkJSON()
	}
	return "", nil
}

func (c *countingSource) LoadWatermarks(cursor string) error {
	type wm interface{ LoadWatermarks(string) error }
	if x, ok := c.inner.(wm); ok {
		return x.LoadWatermarks(cursor)
	}
	return nil
}

func (c *countingSource) Position() string {
	type pos interface{ Position() string }
	if x, ok := c.inner.(pos); ok {
		return x.Position()
	}
	return ""
}

func (c *countingSource) ResumeFrom(p string) error {
	type pos interface{ ResumeFrom(string) error }
	if x, ok := c.inner.(pos); ok {
		return x.ResumeFrom(p)
	}
	return nil
}

func openSchemaSource(cfg CDCPipeline) (importflow.Source, error) {
	opts := connector.SourceOptions{Schema: cfg.Schema, Tables: cfg.Tables, SampleSize: 5}
	switch cfg.Driver {
	case "postgres":
		return connector.NewPostgresSource(cfg.DSN, opts)
	case "mysql":
		return connector.NewMySQLSource(cfg.DSN, opts)
	case "sqlite":
		return newSQLiteSource(cfg.DSN, cfg.Tables)
	default:
		return nil, fmt.Errorf("unsupported driver %q", cfg.Driver)
	}
}

func openChangeSource(cfg CDCPipeline) (connector.ChangeSource, error) {
	switch cfg.Mode {
	case "realtime":
		switch cfg.Driver {
		case "postgres":
			tables := map[string][]string{}
			for _, tc := range cfg.Cursors {
				if len(tc.KeyColumns) > 0 {
					tables[tc.Table] = tc.KeyColumns
				}
			}
			return connector.NewPostgresCDCSource(cfg.DSN, connector.PostgresCDCOptions{
				Publication: cfg.Publication,
				Slot:        cfg.Slot,
				Tables:      tables,
				CreateSlot:  true,
			})
		case "mysql":
			tables := map[string][]string{}
			for _, tc := range cfg.Cursors {
				if len(tc.KeyColumns) > 0 {
					tables[tc.Table] = tc.KeyColumns
				}
			}
			return connector.NewMySQLBinlogSource(cfg.DSN, connector.MySQLBinlogOptions{
				ServerID: cfg.ServerID,
				Tables:   tables,
			})
		default:
			return nil, fmt.Errorf("realtime mode not supported for %s", cfg.Driver)
		}
	case "poll":
		if len(cfg.Cursors) == 0 {
			return nil, errors.New("定时增量模式需要至少一张表的游标列（cursors）")
		}
		if cfg.Driver == "sqlite" {
			return newSQLitePollingSource(cfg.DSN, cfg.Cursors, cfg.BatchSize)
		}
		drv := cfg.Driver
		if drv == "postgres" {
			drv = "pgx"
		}
		return connector.NewPollingChangeSource(drv, cfg.DSN, connector.PollingOptions{
			Tables:    cfg.Cursors,
			BatchSize: cfg.BatchSize,
		})
	default:
		return nil, fmt.Errorf("unknown mode %q", cfg.Mode)
	}
}

func buildDefaultMappingAndCursors(schemas []importflow.Schema, existing []connector.TableCursor) (importflow.MappingPlan, map[string][]importflow.Column, []connector.TableCursor) {
	mapping := importflow.MappingPlan{Tables: map[string]importflow.TablePlan{}}
	cols := map[string][]importflow.Column{}
	cursors := make([]connector.TableCursor, 0, len(schemas))

	for _, sc := range schemas {
		cols[sc.Table] = slices.Clone(sc.Columns)
		pk := ""
		var cursorCol string
		var parts []string
		for _, col := range sc.Columns {
			parts = append(parts, fmt.Sprintf("%s={%s}", col.Name, col.Name))
			lower := strings.ToLower(col.Name)
			if pk == "" && (lower == "id" || strings.HasSuffix(lower, "_id") || lower == "no" || lower == "code") {
				pk = col.Name
			}
			if cursorCol == "" && (lower == "updated_at" || lower == "modified_at" || lower == "updated" || lower == "mtime" || lower == "ts" || lower == "created_at") {
				cursorCol = col.Name
			}
		}
		if pk == "" && len(sc.Columns) > 0 {
			pk = sc.Columns[0].Name
		}
		if cursorCol == "" {
			cursorCol = pk
		}
		mapping.Tables[sc.Table] = importflow.TablePlan{
			RAG: &importflow.RAGPlan{
				Namespace:   "cdc:" + sc.Table,
				ContentTmpl: sc.Table + ": " + strings.Join(parts, ", "),
				IDColumn:    pk,
			},
			Table: &importflow.TableStorePlan{Name: sc.Table},
		}
		if cursorCol != "" && pk != "" {
			cursors = append(cursors, connector.TableCursor{
				Table:        sc.Table,
				CursorColumn: cursorCol,
				KeyColumns:   []string{pk},
			})
		}
	}
	mapping = importflow.KeepTables(mapping, schemas)
	if len(existing) > 0 {
		return mapping, cols, existing
	}
	return mapping, cols, cursors
}

func findPipeline(list []*CDCPipeline, id string) *CDCPipeline {
	for _, p := range list {
		if p.ID == id {
			return p
		}
	}
	return nil
}

// ---- SQLite local source & incremental cursor poller (for local ERP/MES SQLite DBs & E2E tests) ----

type sqliteSource struct {
	db     *sql.DB
	tables []string
}

func newSQLiteSource(dsn string, tables []string) (*sqliteSource, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return &sqliteSource{db: db, tables: tables}, nil
}

func (s *sqliteSource) Close() error { return s.db.Close() }

func (s *sqliteSource) Schemas(ctx context.Context) ([]importflow.Schema, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil {
			if len(s.tables) == 0 || slices.Contains(s.tables, n) {
				names = append(names, n)
			}
		}
	}
	rows.Close()

	out := make([]importflow.Schema, 0, len(names))
	for _, tbl := range names {
		crows, err := s.db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, quoteIdent(tbl)))
		if err != nil {
			return nil, err
		}
		var cols []importflow.Column
		for crows.Next() {
			var cid, notnull, pk int
			var name, typ string
			var dflt sql.NullString
			if err := crows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err == nil {
				cols = append(cols, importflow.Column{Name: name, Type: normalizeColumnType(typ)})
			}
		}
		crows.Close()
		var sample []importflow.Record
		_ = s.ReadTable(ctx, tbl, func(r importflow.Record) error {
			if len(sample) < 5 {
				sample = append(sample, r)
			}
			return nil
		})
		out = append(out, importflow.Schema{Table: tbl, Columns: cols, Sample: sample})
	}
	return out, nil
}

func (s *sqliteSource) Records(ctx context.Context, fn func(importflow.Record) error) error {
	schemas, err := s.Schemas(ctx)
	if err != nil {
		return err
	}
	for _, sc := range schemas {
		if err := s.ReadTable(ctx, sc.Table, fn); err != nil {
			return err
		}
	}
	return nil
}

func (s *sqliteSource) ReadTable(ctx context.Context, table string, fn func(importflow.Record) error) error {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`SELECT * FROM %s`, quoteIdent(table)))
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	return scanSQLiteRows(table, cols, rows, fn)
}

type sqlitePollingSource struct {
	db         *sql.DB
	cursors    []connector.TableCursor
	batch      int
	watermarks map[string]string
}

func newSQLitePollingSource(dsn string, cursors []connector.TableCursor, batch int) (*sqlitePollingSource, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	if batch <= 0 {
		batch = 500
	}
	return &sqlitePollingSource{db: db, cursors: cursors, batch: batch, watermarks: map[string]string{}}, nil
}

func (p *sqlitePollingSource) Close() error { return p.db.Close() }

func (p *sqlitePollingSource) WatermarkJSON() (string, error) {
	b, err := json.Marshal(p.watermarks)
	return string(b), err
}

func (p *sqlitePollingSource) LoadWatermarks(cursor string) error {
	if cursor == "" {
		return nil
	}
	return json.Unmarshal([]byte(cursor), &p.watermarks)
}

func (p *sqlitePollingSource) Changes(ctx context.Context, fn func(connector.ChangeEvent) error) error {
	for _, tc := range p.cursors {
		wm := p.watermarks[tc.Table]
		var rows *sql.Rows
		var err error
		if wm == "" {
			q := fmt.Sprintf(`SELECT * FROM %s ORDER BY %s ASC LIMIT ?`, quoteIdent(tc.Table), quoteIdent(tc.CursorColumn))
			rows, err = p.db.QueryContext(ctx, q, p.batch)
		} else {
			q := fmt.Sprintf(`SELECT * FROM %s WHERE %s > ? ORDER BY %s ASC LIMIT ?`, quoteIdent(tc.Table), quoteIdent(tc.CursorColumn), quoteIdent(tc.CursorColumn))
			rows, err = p.db.QueryContext(ctx, q, wm, p.batch)
		}
		if err != nil {
			return err
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			return err
		}
		err = scanSQLiteRows(tc.Table, cols, rows, func(r importflow.Record) error {
			key := map[string]string{}
			for _, k := range tc.KeyColumns {
				key[k] = r.Values[k]
			}
			if err := fn(connector.ChangeEvent{Op: connector.OpUpdate, Table: tc.Table, Key: key, Row: r}); err != nil {
				return err
			}
			if cv, ok := r.Values[tc.CursorColumn]; ok && cv != "" {
				p.watermarks[tc.Table] = cv
			}
			return nil
		})
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func scanSQLiteRows(table string, cols []string, rows *sql.Rows, fn func(importflow.Record) error) error {
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	rowNum := 0
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		m := make(map[string]string, len(cols))
		nulls := map[string]bool{}
		for i, c := range cols {
			switch v := vals[i].(type) {
			case nil:
				m[c] = ""
				nulls[c] = true
			case []byte:
				m[c] = string(v)
			default:
				m[c] = fmt.Sprint(v)
			}
		}
		if err := fn(importflow.Record{Table: table, Row: rowNum, Values: m, Nulls: nulls}); err != nil {
			return err
		}
		rowNum++
	}
	return rows.Err()
}

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// SortedCDCTables returns unique table names present in a MaskingPlan.
func SortedCDCTables(plan *connector.MaskingPlan) []string {
	if plan == nil {
		return nil
	}
	set := map[string]bool{}
	for _, c := range plan.Columns {
		set[c.Table] = true
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
