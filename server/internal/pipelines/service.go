// Package pipelines manages per-company real-time and scheduled data pipelines:
//  1. Database CDC sync (PostgreSQL logical replication, MySQL binlog, or scheduled
//     cursor-based incremental polling for Postgres/MySQL/SQLite) into the company's
//     CortexDB knowledge base with schema-first PII masking and SQLite checkpoints.
//  2. Time-series automation: scheduled equipment trend/downtime digests written into
//     the knowledge base, and real-time anomaly/constraint-violation event triggers with
//     per-asset cooldown and optional Dual-Graph workflow dispatch.
package pipelines

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/liliang-cn/cortexdb/v2/pkg/connector"
	"github.com/liliang-cn/cortexdb/v2/pkg/importflow"

	"smartfactory/internal/anomaly"
	"smartfactory/internal/audit"
	"smartfactory/internal/auth"
	"smartfactory/internal/knowledge"
	"smartfactory/internal/series"
)

var (
	ErrNotFound = errors.New("没有这条数据同步管道")
	ErrUnsigned = errors.New("脱敏计划还没签字生效，不能启动同步")
	ErrNoPlan   = errors.New("请先读取表结构生成脱敏计划")
	ErrInvalid  = errors.New("参数不对")
)

var shanghai = func() *time.Location {
	if l, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return l
	}
	return time.FixedZone("CST", 8*3600)
}()

var pipelineWho = auth.Who{Name: "数据管道", Role: auth.Operator}

// Service runs per-company CDC watchers and time-series scheduled/realtime automation.
type Service struct {
	dir    string
	KB     *knowledge.Base
	Series *series.Store
	Hints  func(company string) []anomaly.Anomaly
	// Triage runs a company's factory_triage workflow when realtime AutoTriage fires (optional).
	Triage func(ctx context.Context, company, asset, symptom string) (workflowID, summary string, err error)
	Audit  *audit.Log
	Log    *slog.Logger
	Now    func() time.Time

	mu             sync.Mutex
	states         map[string]*companyState
	rt             map[string]*cdcRuntime // key: company+"/"+id
	cooldown       map[string]time.Time   // key: company+"/"+asset+"/"+kind
	events         chan TriggerInput
	webhookSem     chan struct{}
	webhookHTTP    *http.Client
	webhookBackoff time.Duration
	runCtx         context.Context
	wg             sync.WaitGroup
}

type companyState struct {
	CDC        []*CDCPipeline `json:"cdc"`
	Series     SeriesPolicy   `json:"series"`
	SeriesRuns []SeriesRun    `json:"series_runs,omitempty"`
	Events     []TriggerEvent `json:"events,omitempty"`
	Webhook    WebhookConfig  `json:"webhook"`
}

// Overview is what the console, REST, MCP, and CLI read for a company's pipelines.
type Overview struct {
	CDC        []CDCView      `json:"cdc"`
	Series     SeriesPolicy   `json:"series"`
	SeriesRuns []SeriesRun    `json:"series_runs"`
	Events     []TriggerEvent `json:"events"`
	Webhook    WebhookView    `json:"webhook"`
}

// Open opens or creates the pipeline store in dir/pipelines.
func Open(dir string, kb *knowledge.Base, ser *series.Store, log *slog.Logger) (*Service, error) {
	pdir := filepath.Join(dir, "pipelines")
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		dir:            pdir,
		KB:             kb,
		Series:         ser,
		Log:            log,
		Now:            time.Now,
		states:         map[string]*companyState{},
		rt:             map[string]*cdcRuntime{},
		cooldown:       map[string]time.Time{},
		events:         make(chan TriggerInput, 128),
		webhookSem:     make(chan struct{}, 16),
		webhookHTTP:    &http.Client{Timeout: 10 * time.Second},
		webhookBackoff: 500 * time.Millisecond,
	}, nil
}

// Run supervises realtime CDC watchers, scheduled CDC polls, scheduled time-series digests,
// and real-time trigger events until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	s.runCtx = ctx
	s.mu.Unlock()

	// Resume any enabled realtime CDC pipelines saved on disk.
	for _, company := range s.knownCompanies() {
		st := s.loadLocked(company)
		for _, p := range st.CDC {
			if p.Enabled && p.Mode == "realtime" && p.Plan != nil && p.Plan.IsSigned() {
				s.startRealtime(ctx, company, p.ID)
			}
		}
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.eventLoop(ctx)
	}()

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.stopAllRealtime()
			s.wg.Wait()
			return
		case <-ticker.C:
			s.runDueSchedules(ctx)
		}
	}
}

func (s *Service) knownCompanies() []string {
	files, _ := filepath.Glob(filepath.Join(s.dir, "*.json"))
	out := make([]string, 0, len(files))
	for _, f := range files {
		name := filepath.Base(f)
		if strings.HasSuffix(name, ".tmp") {
			continue
		}
		out = append(out, strings.TrimSuffix(name, ".json"))
	}
	slices.Sort(out)
	return out
}

func (s *Service) statePath(company string) string {
	return filepath.Join(s.dir, company+".json")
}

func (s *Service) loadLocked(company string) *companyState {
	if st, ok := s.states[company]; ok {
		return st
	}
	st := &companyState{
		CDC:     []*CDCPipeline{},
		Series:  defaultSeriesPolicy(),
		Webhook: defaultWebhookConfig(),
	}
	if b, err := os.ReadFile(s.statePath(company)); err == nil {
		_ = json.Unmarshal(b, st)
	}
	if st.CDC == nil {
		st.CDC = []*CDCPipeline{}
	}
	normalizeSeriesPolicy(&st.Series)
	normalizeWebhookConfig(&st.Webhook)
	s.states[company] = st
	return st
}

// saveLocked persists the company state with mode 0600 (contains CDC credentials).
func (s *Service) saveLocked(company string, st *companyState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.statePath(company) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.statePath(company))
}

func (s *Service) companyKey(company string) (connector.KeyProvider, error) {
	p := filepath.Join(s.dir, company+".key")
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		b = make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return connector.StaticKeyProvider(b), nil
}

func (s *Service) companyVault(company string) (connector.Vault, error) {
	return connector.OpenSQLiteVault(filepath.Join(s.dir, company+".vault.db"))
}

// Overview returns all CDC pipelines (with DSNs redacted), time-series policy, recent runs, and trigger events.
func (s *Service) Overview(ctx context.Context, company string) Overview {
	s.mu.Lock()
	st := s.loadLocked(company)
	views := make([]CDCView, len(st.CDC))
	for i, p := range st.CDC {
		views[i] = s.viewLocked(ctx, company, p)
	}
	pol := st.Series
	runs := slices.Clone(st.SeriesRuns)
	evs := slices.Clone(st.Events)
	wh := st.Webhook.view()
	s.mu.Unlock()
	if runs == nil {
		runs = []SeriesRun{}
	}
	if evs == nil {
		evs = []TriggerEvent{}
	}
	return Overview{CDC: views, Series: pol, SeriesRuns: runs, Events: evs, Webhook: wh}
}

func (s *Service) runDueSchedules(ctx context.Context) {
	now := s.Now()
	for _, company := range s.knownCompanies() {
		// 1. Scheduled CDC polling pipelines
		s.mu.Lock()
		st := s.loadLocked(company)
		var dueCDC []string
		for _, p := range st.CDC {
			if !p.Enabled || p.Mode != "poll" || p.Plan == nil || !p.Plan.IsSigned() {
				continue
			}
			every := max(1, p.EveryMinutes)
			if p.LastSyncAt == nil || now.Sub(*p.LastSyncAt) >= time.Duration(every)*time.Minute {
				dueCDC = append(dueCDC, p.ID)
			}
		}
		digestDue := st.Series.Digest.Enabled &&
			(st.Series.Digest.LastRunAt == nil || now.Sub(*st.Series.Digest.LastRunAt) >= time.Duration(max(5, st.Series.Digest.EveryMinutes))*time.Minute)
		s.mu.Unlock()

		for _, id := range dueCDC {
			if _, err := s.SyncCDCNow(ctx, company, id); err != nil {
				s.Log.Warn("pipelines: scheduled cdc sync", "company", company, "id", id, "err", err)
			}
		}
		if digestDue {
			if _, err := s.RunSeriesDigest(ctx, company); err != nil {
				s.Log.Warn("pipelines: scheduled series digest", "company", company, "err", err)
			}
		}
	}
}

func cloneMapping(m importflow.MappingPlan) importflow.MappingPlan {
	b, _ := json.Marshal(m)
	var out importflow.MappingPlan
	_ = json.Unmarshal(b, &out)
	return out
}
