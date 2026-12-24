package pipelines

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"

	"smartfactory/internal/anomaly"
	"smartfactory/internal/auth"
)

// SeriesPolicy configures scheduled time-series digests and real-time event triggers per company.
type SeriesPolicy struct {
	Digest  DigestPolicy  `json:"digest"`
	Trigger TriggerPolicy `json:"trigger"`
}

// DigestPolicy periodically summarizes real equipment time-series data into the knowledge base.
type DigestPolicy struct {
	Enabled      bool       `json:"enabled"`
	EveryMinutes int        `json:"every_minutes"`
	WindowHours  int        `json:"window_hours"`
	WriteToKB    bool       `json:"write_to_kb"`
	LastRunAt    *time.Time `json:"last_run_at,omitempty"`
	LastSummary  string     `json:"last_summary,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
}

// TriggerPolicy reacts in real time to equipment reading anomalies and ontology constraint violations.
type TriggerPolicy struct {
	Enabled         bool `json:"enabled"`
	OnAnomaly       bool `json:"on_anomaly"`
	OnViolation     bool `json:"on_violation"`
	CooldownMinutes int  `json:"cooldown_minutes"`
	AutoTriage      bool `json:"auto_triage"`
}

// SeriesRun records one executed time-series digest.
type SeriesRun struct {
	ID            string    `json:"id"`
	At            time.Time `json:"at"`
	WindowHours   int       `json:"window_hours"`
	Machines      int       `json:"machines"`
	StopMinutes   float64   `json:"stop_minutes"`
	Anomalies     int       `json:"anomalies"`
	Violations    int       `json:"violations"`
	KnowledgeID   string    `json:"knowledge_id,omitempty"`
	Summary       string    `json:"summary"`
	Error         string    `json:"error,omitempty"`
}

// TriggerInput is an incoming real-time equipment event pushed by anomaly or live ontology watchers.
type TriggerInput struct {
	Company string
	Kind    string // "anomaly" | "violation"
	Plant   string
	Asset   string
	Symptom string
}

// TriggerEvent records a handled real-time trigger event.
type TriggerEvent struct {
	ID                 string    `json:"id"`
	At                 time.Time `json:"at"`
	Kind               string    `json:"kind"`
	Plant              string    `json:"plant"`
	Asset              string    `json:"asset"`
	Symptom            string    `json:"symptom"`
	Action             string    `json:"action"` // "logged" | "triage" | "triage_failed"
	WorkflowID         string    `json:"workflow_id,omitempty"`
	MatchedExperiences int       `json:"matched_experiences,omitempty"`
	Summary            string    `json:"summary,omitempty"`
	Error              string    `json:"error,omitempty"`
}

func defaultSeriesPolicy() SeriesPolicy {
	return SeriesPolicy{
		Digest: DigestPolicy{
			Enabled:      false,
			EveryMinutes: 60,
			WindowHours:  1,
			WriteToKB:    true,
		},
		Trigger: TriggerPolicy{
			Enabled:         false,
			OnAnomaly:       true,
			OnViolation:     true,
			CooldownMinutes: 30,
			AutoTriage:      true,
		},
	}
}

func normalizeSeriesPolicy(p *SeriesPolicy) {
	if p.Digest.EveryMinutes <= 0 {
		p.Digest.EveryMinutes = 60
	}
	p.Digest.EveryMinutes = max(5, min(p.Digest.EveryMinutes, 7*24*60))
	if p.Digest.WindowHours <= 0 {
		p.Digest.WindowHours = max(1, p.Digest.EveryMinutes/60)
	}
	p.Digest.WindowHours = max(1, min(p.Digest.WindowHours, 24*30))
	if p.Trigger.CooldownMinutes <= 0 {
		p.Trigger.CooldownMinutes = 30
	}
	p.Trigger.CooldownMinutes = max(1, min(p.Trigger.CooldownMinutes, 24*60))
}

// SetSeriesPolicy updates a company's time-series digest and real-time trigger policy.
func (s *Service) SetSeriesPolicy(company string, pol SeriesPolicy) (SeriesPolicy, error) {
	normalizeSeriesPolicy(&pol)
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loadLocked(company)
	// Preserve last run status fields.
	pol.Digest.LastRunAt = st.Series.Digest.LastRunAt
	pol.Digest.LastSummary = st.Series.Digest.LastSummary
	pol.Digest.LastError = st.Series.Digest.LastError
	st.Series = pol
	if err := s.saveLocked(company, st); err != nil {
		return SeriesPolicy{}, err
	}
	return st.Series, nil
}

// RunSeriesDigest aggregates real equipment time-series data for background scheduled runs.
func (s *Service) RunSeriesDigest(ctx context.Context, company string) (SeriesRun, error) {
	return s.RunSeriesDigestAs(ctx, pipelineWho, "pipeline", company)
}

// RunSeriesDigestAs aggregates real equipment time-series data over the configured window,
// optionally writes the structured digest into the company's CortexDB knowledge base, and
// records the audit entry under who/via.
func (s *Service) RunSeriesDigestAs(ctx context.Context, who auth.Who, via, company string) (SeriesRun, error) {
	if s.Series == nil {
		return SeriesRun{}, errors.New("这台服务器没有启用时序读数库")
	}
	s.mu.Lock()
	st := s.loadLocked(company)
	pol := st.Series.Digest
	s.mu.Unlock()

	now := s.Now()
	windowH := max(1, pol.WindowHours)
	from := now.Add(-time.Duration(windowH) * time.Hour)

	stops, err := s.Series.Downtime(company, "", from, now, shanghai)
	if err != nil {
		return SeriesRun{}, err
	}
	if len(stops) > 15 {
		stops = stops[:15]
	}
	var totalStopMin float64
	for _, m := range stops {
		totalStopMin += m.StopMinutes
	}

	var openAnoms []anomaly.Anomaly
	if s.Hints != nil {
		openAnoms = s.Hints(company)
	}
	var violCount int
	var violLines []string
	if s.KB != nil {
		if onto, err := s.KB.OntologyOverview(ctx, company); err == nil {
			for _, c := range onto.Constraints {
				if c.Status == "violated" {
					for _, v := range c.Violations {
						violCount++
						violLines = append(violLines, fmt.Sprintf("- %s：%s", v.Name, v.Text))
					}
				}
			}
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# 时序运行汇总（%s ~ %s，近 %d 小时）\n\n",
		from.In(shanghai).Format("01-02 15:04"), now.In(shanghai).Format("01-02 15:04"), windowH)
	if len(stops) == 0 {
		b.WriteString("本窗口内暂无实测设备停机记录。\n")
	} else {
		fmt.Fprintf(&b, "实测设备停机 %d 台，累计停机 %.1f 分钟：\n", len(stops), totalStopMin)
		for _, m := range stops {
			reason := ""
			if len(m.Reasons) > 0 {
				reason = "，主因：" + m.Reasons[0].Reason
			}
			fmt.Fprintf(&b, "- %s/%s：停机 %.1f 分钟（%d 次，运行占比 %.0f%%%s）\n",
				m.Plant, m.Asset, m.StopMinutes, m.StopCount, m.RunShare*100, reason)
		}
	}
	if len(openAnoms) > 0 {
		fmt.Fprintf(&b, "\n当前读数异常 %d 项：\n", len(openAnoms))
		for _, a := range openAnoms[:min(10, len(openAnoms))] {
			fmt.Fprintf(&b, "- %s/%s %s\n", a.Plant, a.Asset, a.Text)
		}
	}
	if len(violLines) > 0 {
		fmt.Fprintf(&b, "\n当前本体约束告警 %d 项：\n%s\n", violCount, strings.Join(violLines[:min(10, len(violLines))], "\n"))
	}

	summary := fmt.Sprintf("近 %dh：实测停机 %d 台（%.1f 分钟），异常 %d 项，约束告警 %d 项",
		windowH, len(stops), totalStopMin, len(openAnoms), violCount)
	run := SeriesRun{
		ID:          "sd-" + uuid.NewString()[:8],
		At:          now,
		WindowHours: windowH,
		Machines:    len(stops),
		StopMinutes: totalStopMin,
		Anomalies:   len(openAnoms),
		Violations:  violCount,
		Summary:     summary,
	}

	if pol.WriteToKB && s.KB != nil {
		if db, derr := s.KB.DB(company); derr == nil {
			bucket := now.In(shanghai).Format("20060102-1504")
			kid := fmt.Sprintf("series_digest:%s:%s", company, bucket)
			if _, serr := db.SaveKnowledge(ctx, cortexdb.KnowledgeSaveRequest{
				KnowledgeID: kid,
				Title:       fmt.Sprintf("时序运行汇总（%s）", now.In(shanghai).Format("01-02 15:04")),
				Content:     b.String(),
				Collection:  "series_digest",
				Author:      "smartfactory-pipeline",
			}); serr != nil {
				run.Error = serr.Error()
			} else {
				run.KnowledgeID = kid
			}
		}
	}

	s.mu.Lock()
	st = s.loadLocked(company)
	st.Series.Digest.LastRunAt = &now
	st.Series.Digest.LastSummary = summary
	st.Series.Digest.LastError = run.Error
	st.SeriesRuns = append([]SeriesRun{run}, st.SeriesRuns...)
	if len(st.SeriesRuns) > 30 {
		st.SeriesRuns = st.SeriesRuns[:30]
	}
	_ = s.saveLocked(company, st)
	s.mu.Unlock()

	if s.Audit != nil {
		s.Audit.Record(who, via, company, "pipeline.series.digest", run.ID, summary, nil)
	}
	s.NotifyWebhook(company, "digest",
		fmt.Sprintf("时序运行汇总（%s）", now.In(shanghai).Format("01-02 15:04")),
		summary,
		map[string]any{
			"run_id":       run.ID,
			"window_hours": run.WindowHours,
			"machines":     run.Machines,
			"stop_minutes": run.StopMinutes,
			"anomalies":    run.Anomalies,
			"violations":   run.Violations,
			"knowledge_id": run.KnowledgeID,
		},
	)
	return run, nil
}

// NotifyEvent enqueues a real-time equipment anomaly or constraint violation for trigger evaluation.
// Never blocks the caller's hot path.
func (s *Service) NotifyEvent(in TriggerInput) {
	select {
	case s.events <- in:
	default:
		s.Log.Warn("pipelines: trigger queue full, dropping event", "company", in.Company, "asset", in.Asset)
	}
}

func (s *Service) eventLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case in := <-s.events:
			s.handleTrigger(ctx, in)
		}
	}
}

// HandleTriggerSync evaluates a single trigger synchronously (useful in tests and direct invocations).
func (s *Service) HandleTriggerSync(ctx context.Context, in TriggerInput) *TriggerEvent {
	return s.handleTrigger(ctx, in)
}

func (s *Service) handleTrigger(ctx context.Context, in TriggerInput) *TriggerEvent {
	s.mu.Lock()
	st := s.loadLocked(in.Company)
	tr := st.Series.Trigger
	if !tr.Enabled || (in.Kind == "anomaly" && !tr.OnAnomaly) || (in.Kind == "violation" && !tr.OnViolation) {
		s.mu.Unlock()
		return nil
	}
	cdKey := in.Company + "/" + in.Asset + "/" + in.Kind
	now := s.Now()
	if prev, ok := s.cooldown[cdKey]; ok && now.Sub(prev) < time.Duration(max(1, tr.CooldownMinutes))*time.Minute {
		s.mu.Unlock()
		return nil
	}
	s.cooldown[cdKey] = now
	s.mu.Unlock()

	ev := TriggerEvent{
		ID:      "ev-" + uuid.NewString()[:8],
		At:      now,
		Kind:    in.Kind,
		Plant:   in.Plant,
		Asset:   in.Asset,
		Symptom: in.Symptom,
		Action:  "logged",
	}

	// Recall any matching historical floor experiences deterministically.
	if s.KB != nil {
		if rec, err := s.KB.RecallExperiences(ctx, in.Company, cortexdb.ExperienceRecallRequest{
			Query: in.Asset + " " + in.Symptom,
			TopK:  3,
		}); err == nil && len(rec.Experiences) > 0 {
			ev.MatchedExperiences = len(rec.Experiences)
			ev.Summary = "命中历史经验：" + rec.Experiences[0].Lesson
		}
	}

	if tr.AutoTriage && s.Triage != nil {
		tctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		wfID, summary, err := s.Triage(tctx, in.Company, in.Asset, in.Symptom)
		cancel()
		if err != nil {
			ev.Action = "triage_failed"
			ev.Error = err.Error()
		} else {
			ev.Action = "triage"
			ev.WorkflowID = wfID
			if summary != "" {
				ev.Summary = summary
			}
		}
	}

	s.mu.Lock()
	st = s.loadLocked(in.Company)
	st.Events = append([]TriggerEvent{ev}, st.Events...)
	if len(st.Events) > 50 {
		st.Events = st.Events[:50]
	}
	_ = s.saveLocked(in.Company, st)
	s.mu.Unlock()

	if s.Audit != nil {
		s.Audit.Record(pipelineWho, "pipeline", in.Company, "pipeline.trigger", in.Plant+"/"+in.Asset, ev.Action+" "+in.Symptom, nil)
	}
	whBody := in.Symptom
	if ev.Summary != "" {
		whBody += "\n" + ev.Summary
	}
	s.NotifyWebhook(in.Company, "trigger",
		fmt.Sprintf("实时告警（%s）：%s/%s", in.Kind, in.Plant, in.Asset),
		whBody,
		map[string]any{
			"event_id":    ev.ID,
			"kind":        ev.Kind,
			"plant":       ev.Plant,
			"asset":       ev.Asset,
			"action":      ev.Action,
			"workflow_id": ev.WorkflowID,
		},
	)
	return &ev
}
