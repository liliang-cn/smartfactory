package web

import (
	"encoding/json"
	"net/http"

	"smartfactory/internal/pipelines"
)

// pipelineRoutes exposes per-company CDC sync and time-series automation under /api/pipelines/{company}.
func (s *Server) pipelineRoutes(mux *http.ServeMux) {
	o := s.ops()
	answer := func(w http.ResponseWriter, v any, err error) {
		if err != nil {
			writeOpError(w, err)
			return
		}
		writeJSON(w, v)
	}
	read := func(w http.ResponseWriter, r *http.Request, v any) bool {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(v); err != nil {
			writeError(w, http.StatusBadRequest, "请求格式不对："+err.Error())
			return false
		}
		return true
	}

	mux.HandleFunc("GET /api/pipelines/{company}", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.PipelinesOverview(r.Context(), s.caller(r), r.PathValue("company"))
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/pipelines/{company}/cdc", func(w http.ResponseWriter, r *http.Request) {
		var in pipelines.CDCInput
		if !read(w, r, &in) {
			return
		}
		v, err := o.SaveCDC(r.Context(), s.caller(r), via(r), r.PathValue("company"), in)
		answer(w, v, err)
	})
	mux.HandleFunc("DELETE /api/pipelines/{company}/cdc/{id}", func(w http.ResponseWriter, r *http.Request) {
		answer(w, map[string]bool{"ok": true}, o.DeleteCDC(s.caller(r), via(r), r.PathValue("company"), r.PathValue("id")))
	})
	mux.HandleFunc("POST /api/pipelines/{company}/cdc/{id}/introspect", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.IntrospectCDC(r.Context(), s.caller(r), via(r), r.PathValue("company"), r.PathValue("id"))
		answer(w, v, err)
	})
	mux.HandleFunc("PATCH /api/pipelines/{company}/cdc/{id}/plan", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Changes []pipelines.ColumnPatch `json:"changes"`
		}
		if !read(w, r, &in) {
			return
		}
		v, err := o.AmendCDCPlan(r.Context(), s.caller(r), via(r), r.PathValue("company"), r.PathValue("id"), in.Changes)
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/pipelines/{company}/cdc/{id}/sign", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.SignCDCPlan(r.Context(), s.caller(r), via(r), r.PathValue("company"), r.PathValue("id"))
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/pipelines/{company}/cdc/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.StartCDC(r.Context(), s.caller(r), via(r), r.PathValue("company"), r.PathValue("id"))
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/pipelines/{company}/cdc/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.StopCDC(r.Context(), s.caller(r), via(r), r.PathValue("company"), r.PathValue("id"))
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/pipelines/{company}/cdc/{id}/sync", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.SyncCDCNow(r.Context(), s.caller(r), via(r), r.PathValue("company"), r.PathValue("id"))
		answer(w, v, err)
	})
	mux.HandleFunc("PUT /api/pipelines/{company}/series", func(w http.ResponseWriter, r *http.Request) {
		var pol pipelines.SeriesPolicy
		if !read(w, r, &pol) {
			return
		}
		v, err := o.SetSeriesPolicy(s.caller(r), via(r), r.PathValue("company"), pol)
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/pipelines/{company}/series/digest", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.RunSeriesDigest(r.Context(), s.caller(r), via(r), r.PathValue("company"))
		answer(w, v, err)
	})
	mux.HandleFunc("GET /api/pipelines/{company}/tables", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.PipelinesTables(r.Context(), s.caller(r), r.PathValue("company"))
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/pipelines/{company}/tables/query", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			SQL   string `json:"sql"`
			Limit int    `json:"limit"`
		}
		if !read(w, r, &in) {
			return
		}
		v, err := o.PipelinesQuerySQL(r.Context(), s.caller(r), r.PathValue("company"), in.SQL, in.Limit)
		answer(w, v, err)
	})
	mux.HandleFunc("PUT /api/pipelines/{company}/webhook", func(w http.ResponseWriter, r *http.Request) {
		var in pipelines.WebhookInput
		if !read(w, r, &in) {
			return
		}
		v, err := o.SaveWebhook(s.caller(r), via(r), r.PathValue("company"), in)
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/pipelines/{company}/webhook/test", func(w http.ResponseWriter, r *http.Request) {
		answer(w, map[string]bool{"ok": true}, o.TestWebhook(r.Context(), s.caller(r), via(r), r.PathValue("company")))
	})
}
