package web

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"smartfactory/internal/objects"
)

// What a company defines for itself (/api/objects/{company}): its types, and the records of each.
// And every op of the console by name (/api/ops), as MCP and the agents call them.
func (s *Server) objectRoutes(mux *http.ServeMux) {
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
	done := func(w http.ResponseWriter, err error) { answer(w, map[string]bool{"ok": true}, err) }

	mux.HandleFunc("GET /api/objects/{company}/types", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.ObjectTypes(s.caller(r), r.PathValue("company"))
		answer(w, v, err)
	})
	mux.HandleFunc("GET /api/objects/{company}/types/{type}", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.ObjectType(s.caller(r), r.PathValue("company"), r.PathValue("type"))
		answer(w, v, err)
	})
	mux.HandleFunc("PUT /api/objects/{company}/types/{type}", func(w http.ResponseWriter, r *http.Request) {
		var t objects.Type
		if read(w, r, &t) {
			t.ID = r.PathValue("type")
			v, err := o.SaveObjectType(s.caller(r), via(r), r.PathValue("company"), t)
			answer(w, v, err)
		}
	})
	// ?force=1 deletes its records with it
	mux.HandleFunc("DELETE /api/objects/{company}/types/{type}", func(w http.ResponseWriter, r *http.Request) {
		done(w, o.DeleteObjectType(s.caller(r), via(r), r.PathValue("company"), r.PathValue("type"), r.URL.Query().Get("force") == "1"))
	})
	mux.HandleFunc("GET /api/objects/{company}/export", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.ExportObjects(s.caller(r), r.PathValue("company"))
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/objects/{company}/import", func(w http.ResponseWriter, r *http.Request) {
		var b objects.Bundle
		if read(w, r, &b) {
			done(w, o.ImportObjects(s.caller(r), via(r), r.PathValue("company"), b))
		}
	})
	// ?q=&field=&value=&limit=&offset=
	mux.HandleFunc("GET /api/objects/{company}/records/{type}", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		v, err := o.ObjectRecords(s.caller(r), r.PathValue("company"), r.PathValue("type"),
			objects.Query{Q: q.Get("q"), Field: q.Get("field"), Value: q.Get("value"), Limit: limit, Offset: offset})
		answer(w, v, err)
	})
	mux.HandleFunc("POST /api/objects/{company}/records/{type}", func(w http.ResponseWriter, r *http.Request) {
		var rec objects.Record
		if read(w, r, &rec) {
			v, err := o.CreateObject(s.caller(r), via(r), r.PathValue("company"), r.PathValue("type"), rec)
			answer(w, v, err)
		}
	})
	mux.HandleFunc("GET /api/objects/{company}/records/{type}/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := o.ObjectRecord(s.caller(r), r.PathValue("company"), r.PathValue("type"), r.PathValue("id"))
		answer(w, v, err)
	})
	// {"data": {...}}: the fields given change, null clears one
	mux.HandleFunc("PATCH /api/objects/{company}/records/{type}/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Data map[string]any `json:"data"`
		}
		if read(w, r, &in) {
			v, err := o.UpdateObject(s.caller(r), via(r), r.PathValue("company"), r.PathValue("type"), r.PathValue("id"), in.Data)
			answer(w, v, err)
		}
	})
	mux.HandleFunc("DELETE /api/objects/{company}/records/{type}/{id}", func(w http.ResponseWriter, r *http.Request) {
		done(w, o.DeleteObject(s.caller(r), via(r), r.PathValue("company"), r.PathValue("type"), r.PathValue("id")))
	})

	// every op, with its input schema; and any one called by name with its input
	mux.HandleFunc("GET /api/ops", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, o.Ops())
	})
	mux.HandleFunc("POST /api/ops/{name}", func(w http.ResponseWriter, r *http.Request) {
		op, ok := o.Op(r.PathValue("name"))
		if !ok {
			writeError(w, http.StatusNotFound, "没有这个操作："+r.PathValue("name"))
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		v, err := op.Call(r.Context(), s.caller(r), via(r), raw)
		answer(w, v, err)
	})
}
