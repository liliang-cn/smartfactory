package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"smartfactory/internal/athanor"
	"smartfactory/internal/auth"
)

// Governor is Athanor beside the installation (internal/athanor's Sync): where each document of
// a company's library stands in it, and the company's own database read through a signed plan.
type Governor interface {
	Status(company string) (vocabulary string, docs []athanor.DocStatus)
	ERP(ctx context.Context, company string) (athanor.ERPStatus, error)
	ConnectERP(ctx context.Context, company, driver, dsn, schema string) (athanor.ERPStatus, error)
	AmendERP(ctx context.Context, company string, changes []athanor.ERPChange, by string) (athanor.ERPStatus, error)
	SignERP(ctx context.Context, company, hash, by string) (athanor.ERPStatus, error)
	RunERP(ctx context.Context, company string, dry bool) (athanor.ERPRun, error)
	SetERPEvery(company string, minutes int) error
	DisconnectERP(company string) error
}

// governedRoutes: /api/library/{company}/governance is where the library stands in Athanor (for
// anyone who may see the company); /api/library/{company}/erpdb is its database connection, for
// its administrators.
func (s *Server) governedRoutes(mux *http.ServeMux) {
	g := s.Governance
	company := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		c := r.PathValue("company")
		if !slices.Contains(s.Engine.CompanyIDs(), c) {
			writeError(w, http.StatusNotFound, "找不到这家公司")
			return "", false
		}
		return c, true
	}
	admin := func(w http.ResponseWriter, r *http.Request) (string, auth.Who, bool) {
		c, ok := company(w, r)
		if !ok {
			return "", auth.Who{}, false
		}
		who := s.caller(r)
		if !who.Can(c, auth.Admin) {
			writeError(w, http.StatusForbidden, "需要这家公司"+auth.Admin.Label()+"以上的令牌")
			return "", who, false
		}
		if g == nil {
			writeError(w, http.StatusServiceUnavailable, "这台服务器没有接 Athanor（ATHANOR_ADDR）")
			return "", who, false
		}
		return c, who, true
	}
	answer := func(w http.ResponseWriter, v any, err error) {
		switch {
		case err == nil:
			writeJSON(w, v)
		case errors.Is(err, athanor.ErrNoERP), errors.Is(err, athanor.ErrNoPrevJob):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, athanor.ErrStaleHash), errors.Is(err, athanor.ErrNotDraft):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusBadGateway, err.Error())
		}
	}

	mux.HandleFunc("GET /api/library/{company}/governance", func(w http.ResponseWriter, r *http.Request) {
		c, ok := company(w, r)
		if !ok {
			return
		}
		if g == nil {
			writeJSON(w, map[string]any{"enabled": false})
			return
		}
		vocab, docs := g.Status(c)
		if docs == nil {
			docs = []athanor.DocStatus{}
		}
		writeJSON(w, map[string]any{"enabled": true, "vocabulary": vocab, "docs": docs})
	})
	mux.HandleFunc("GET /api/library/{company}/governance/diff/{doc}", func(w http.ResponseWriter, r *http.Request) {
		c, _, ok := admin(w, r)
		if !ok {
			return
		}
		type docDiffer interface {
			DiffDoc(ctx context.Context, company, docID string) (*athanor.JobDiff, error)
		}
		differ, ok := g.(docDiffer)
		if !ok {
			writeError(w, http.StatusNotImplemented, "当前治理服务不支持版本对比")
			return
		}
		v, err := differ.DiffDoc(r.Context(), c, r.PathValue("doc"))
		answer(w, v, err)
	})

	mux.HandleFunc("GET /api/library/{company}/erpdb", func(w http.ResponseWriter, r *http.Request) {
		c, _, ok := admin(w, r)
		if !ok {
			return
		}
		v, err := g.ERP(r.Context(), c)
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/library/{company}/erpdb", func(w http.ResponseWriter, r *http.Request) {
		c, who, ok := admin(w, r)
		if !ok {
			return
		}
		var in struct {
			Driver string `json:"driver"`
			DSN    string `json:"dsn"`
			Schema string `json:"schema"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		v, err := g.ConnectERP(r.Context(), c, in.Driver, in.DSN, in.Schema)
		s.Audit.Record(who, "page", c, "erpdb.connect", in.Driver, v.Signed, err)
		answer(w, v, err)
	})
	mux.HandleFunc("PATCH /api/library/{company}/erpdb/plan", func(w http.ResponseWriter, r *http.Request) {
		c, who, ok := admin(w, r)
		if !ok {
			return
		}
		var in struct {
			Changes []athanor.ERPChange `json:"changes"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		v, err := g.AmendERP(r.Context(), c, in.Changes, who.Name)
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/library/{company}/erpdb/sign", func(w http.ResponseWriter, r *http.Request) {
		c, who, ok := admin(w, r)
		if !ok {
			return
		}
		var in struct {
			Hash string `json:"hash"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		if strings.TrimSpace(in.Hash) == "" {
			writeError(w, http.StatusBadRequest, "签字要带上你看过的计划（hash）")
			return
		}
		v, err := g.SignERP(r.Context(), c, in.Hash, who.Name)
		target := ""
		if v.Plan != nil {
			target = v.Plan.ID
		}
		s.Audit.Record(who, "page", c, "erpdb.sign", target, in.Hash, err)
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/library/{company}/erpdb/run", func(w http.ResponseWriter, r *http.Request) {
		c, who, ok := admin(w, r)
		if !ok {
			return
		}
		var in struct {
			Dry bool `json:"dry"`
		}
		if r.ContentLength > 0 && !readJSON(w, r, &in) {
			return
		}
		run, err := g.RunERP(r.Context(), c, in.Dry)
		if !in.Dry {
			s.Audit.Record(who, "page", c, "erpdb.run", run.ID, "", err)
		}
		answer(w, run, err)
	})
	mux.HandleFunc("PUT /api/library/{company}/erpdb/every", func(w http.ResponseWriter, r *http.Request) {
		c, who, ok := admin(w, r)
		if !ok {
			return
		}
		var in struct {
			Minutes int `json:"minutes"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		err := g.SetERPEvery(c, in.Minutes)
		s.Audit.Record(who, "page", c, "erpdb.every", "", "", err)
		if err != nil {
			answer(w, nil, err)
			return
		}
		v, err := g.ERP(r.Context(), c)
		answer(w, v, err)
	})
	mux.HandleFunc("DELETE /api/library/{company}/erpdb", func(w http.ResponseWriter, r *http.Request) {
		c, who, ok := admin(w, r)
		if !ok {
			return
		}
		err := g.DisconnectERP(c)
		s.Audit.Record(who, "page", c, "erpdb.disconnect", "", "", err)
		answer(w, map[string]bool{"ok": true}, err)
	})
}
