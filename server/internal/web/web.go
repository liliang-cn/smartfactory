// Package web serves the twin's front end, its live feed and the MCP endpoint from one port.
package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"

	"smartfactory/internal/agents"
	"smartfactory/internal/anomaly"
	"smartfactory/internal/audit"
	"smartfactory/internal/auth"
	"smartfactory/internal/calib"
	"smartfactory/internal/checks"
	"smartfactory/internal/config"
	"smartfactory/internal/engine"
	"smartfactory/internal/erp"
	"smartfactory/internal/guard"
	"smartfactory/internal/health"
	"smartfactory/internal/knowledge"
	"smartfactory/internal/models"
	"smartfactory/internal/mqttauth"
	"smartfactory/internal/objects"
	"smartfactory/internal/ops"
	"smartfactory/internal/pipelines"
	"smartfactory/internal/plan"
	"smartfactory/internal/series"
	"smartfactory/internal/sfconv"
	"smartfactory/internal/stores"
	"smartfactory/internal/tags"
	"smartfactory/internal/templates"
)

// Protocol is the version of the browser protocol this server speaks (protocol/README.md); it
// must match PROTOCOL in web/src/protocol/sfp.ts.
const Protocol = 1

type Server struct {
	// FirstToken is where a new installation wrote its first administrator's token: the sign-in
	// page points to it while it is there, and it is removed once an administrator has signed in.
	FirstToken string
	Hub        *tags.Hub
	Engine     *engine.Engine
	// Keys are the tokens the server accepts; without one, everyone is a visitor.
	Keys *auth.Keyring
	// Audit keeps who changed what.
	Audit   *audit.Log
	Version string
	Static  fs.FS
	MCP     http.Handler
	Log     *slog.Logger
	// Advisors is the advisor console (DataIntelligence) of each company that has one.
	Advisors map[string]string
	// AdvisorAPI is how the twin reaches each company's advisor on its viewers' behalf.
	AdvisorAPI map[string]Advisor
	// Prefix is the MQTT topic convention's first segment (protocol/devices.md).
	Prefix string
	// Agents are the companies' own assistants (nil when the server keeps no data).
	Agents *agents.Runner
	// Knowledge is the companies' knowledge bases (nil when the server keeps no data).
	Knowledge *knowledge.Base
	// Ops is what the console does; built from the fields above when nil.
	Ops *ops.Ops
	// Saved are the templates saved or imported here.
	Saved *templates.Store
	// Production is the companies' ERP connections and production orders (nil without data).
	Production *erp.Service
	// Calib fits machines' parameters from their stored readings (nil without data).
	Calib *calib.Service
	// Guard judges commands that would reach a machine (nil: they go straight on).
	Guard *guard.Guard
	// Series is the readings equipment sent (nil without data).
	Series *series.Store
	// Devices are the devices registered on the embedded broker (nil without data), MQTT the
	// broker as they reach it (nil when the server runs none).
	Devices *mqttauth.Registry
	MQTT    *ops.MQTT
	// Checks are the forms people fill in by hand at the machines (nil without data).
	Checks *checks.Service
	// History is each company's history database, for those that keep one (the value report).
	History map[string]ops.PlantHistory
	// Hints are readings unusual for their machine (nil without data).
	Hints *anomaly.Detector
	// Models are the ready-made 3D models looks use beside primitives, kept here (nil without data:
	// only the program's own are served).
	Models *models.Catalog
	used   usedModels
	// Stores are the companies' stores, dies and new parts (nil without data).
	Stores *stores.Service
	// Objects are the kinds of thing each company defines, and their records (nil without data).
	Objects *objects.Service
	// Plans are the companies' production plans (nil without data).
	Plans *plan.Service
	// Pipelines manages per-company CDC sync and time-series automation (nil without data).
	Pipelines *pipelines.Service
	// Governance is Athanor beside the installation (nil when ATHANOR_ADDR is unset).
	Governance Governor
	// Health is the server's own vitals (nil: the 运行状况 page says it is off); Model names the
	// language model the assistants use, false when none is set.
	Health *health.Sampler
	Model  func() (string, bool)

	namesOnce sync.Once
	names     map[string]string
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/live", s.live)
	mux.HandleFunc("GET /models/credits", s.modelCredits)
	mux.HandleFunc("GET /models/{file}", s.modelFile)
	// what this server is: the companies it runs, so a page opened without ?company shows its own
	mux.HandleFunc("GET /api/site", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"companies": append([]string{}, s.Engine.CompanyIDs()...), "mustLogin": s.MustLogin()})
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		// each customer's factory is its own: the companies and equipment listed are the caller's
		who := s.caller(r)
		companies := []string{}
		for _, c := range s.Engine.CompanyIDs() {
			if who.Key != "" && who.In(c) {
				companies = append(companies, c)
			}
		}
		writeJSON(w, map[string]any{"ok": true, "version": s.Version, "companies": companies, "stepMs": s.Engine.StepCost().Seconds() * 1000, "savedAt": s.Engine.SavedAt(),
			"sources": s.sourcesFor(func(c string) bool { return who.Key != "" && who.In(c) })})
	})
	// a factory's page asks about its own company (?company=); without it, the caller's companies
	mux.HandleFunc("GET /api/advisors", func(w http.ResponseWriter, r *http.Request) {
		show := s.scoped(r)
		out := map[string]string{}
		for c, url := range s.Advisors {
			if show(c) {
				out[c] = url
			}
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/tags", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		show := s.scoped(r)
		out := s.Hub.Last(q.Get("company"), q.Get("plant"), q.Get("asset"))
		out = slices.DeleteFunc(out, func(t tags.Tag) bool { return !show(t.Company) })
		writeJSON(w, out)
	})
	// companies created at run time, the ones the caller's token covers
	mux.HandleFunc("GET /api/config/directory", func(w http.ResponseWriter, r *http.Request) {
		who := s.caller(r)
		out := []map[string]string{}
		for _, c := range s.Engine.RuntimeDirectory() {
			if who.Key != "" && who.In(c["id"]) {
				out = append(out, c)
			}
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/config/company/{id}", func(w http.ResponseWriter, r *http.Request) {
		company, industries, ok := s.Engine.RuntimeCompany(r.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, "找不到这家公司")
			return
		}
		writeJSON(w, map[string]any{"company": company, "industries": industries})
	})
	// the shapes drawn into a built-in industry pack on this installation, laid over the pack by browsers (null when none)
	mux.HandleFunc("GET /api/config/shapes/{id}", func(w http.ResponseWriter, r *http.Request) {
		o := s.Engine.ShapeOverlay(r.PathValue("id"))
		if o == nil {
			o = json.RawMessage("null")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(o)
	})
	mux.HandleFunc("GET /api/devices/{company}/{plant}", s.deviceMap)
	if s.MCP != nil {
		mux.Handle("/mcp", s.requireToken(s.MCP))
	}
	mux.HandleFunc("GET /api/audit/{company}", s.auditLog)
	s.adminRoutes(mux)
	s.seriesRoutes(mux)
	s.erpRoutes(mux)
	s.calibRoutes(mux)
	s.guardRoutes(mux)
	s.deviceRoutes(mux)
	s.checkRoutes(mux)
	s.storeRoutes(mux)
	s.objectRoutes(mux)
	s.pipelineRoutes(mux)
	s.planRoutes(mux)
	s.valueRoutes(mux)
	s.anomalyRoutes(mux)
	s.pbsRoutes(mux)
	s.scopeRoutes(mux)
	s.advisorRoutes(mux)
	s.agentRoutes(mux)
	s.governedRoutes(mux)
	s.healthRoutes(mux)
	s.sessionRoutes(mux)
	mux.Handle("/", s.static())
	return s.gate(mux)
}

// caller is who made the request.
func (s *Server) caller(r *http.Request) auth.Who { return s.Keys.Of(r) }

// requireToken lets in requests that carry a token, and hands MCP's tools who sent them.
func (s *Server) requireToken(next http.Handler) http.Handler {
	verify := func(_ context.Context, token string, _ *http.Request) (*mcpauth.TokenInfo, error) {
		w, ok := s.Keys.Lookup(token)
		if !ok || w.Role.Narrow() {
			// an ERP token is for the order API alone
			return nil, mcpauth.ErrInvalidToken
		}
		return &mcpauth.TokenInfo{UserID: w.Key, Extra: map[string]any{"who": w}}, nil
	}
	gate := mcpauth.RequireBearerToken(verify, &mcpauth.RequireBearerTokenOptions{AllowMissingExpiration: true})(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Keys.Empty() {
			http.Error(w, "MCP is disabled: add a token to the server config (smartfactory token)", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="smartfactory"`)
		gate.ServeHTTP(w, r)
	})
}

type clientMsg struct {
	Type    string   `json:"type"`
	Company string   `json:"company"`
	Plant   string   `json:"plant"`
	Asset   string   `json:"asset"`
	Cmd     string   `json:"cmd"`
	Arg     *float64 `json:"arg"`
	Scale   float64  `json:"scale"`
	// O is the sending browser, echoed on broadcasts so it can skip its own
	O string `json:"o"`
}

// Visitors may operate the simulated plant (it is a demo), but their actions undo themselves
// after a while so one visitor cannot leave the plant stopped for everyone.
const visitorRevert = 90 * time.Second

var revertOf = map[string]string{"stop": "start", "fault": "reset", "speed": "speed"}

// live is the browser link. The server runs the simulation; a browser watches one company and
// gets frames of the plant it is looking at (and the others now and then), sends commands, and
// as an operator of the company can also change the plant clock and reach real equipment.
func (s *Server) live(w http.ResponseWriter, r *http.Request) {
	// a system's token, or a person's session: looked up again before a command and every few
	// seconds, so a token revoked or an account disabled stops counting at once
	tok, sess := auth.Token(r), auth.SessionOf(r)
	resolve := func() auth.Who {
		if tok != "" {
			w, _ := s.Keys.Lookup(tok)
			return w
		}
		if sess != "" {
			w, _ := s.Keys.Session(sess)
			return w
		}
		return auth.Anonymous
	}
	who := resolve()
	// the page says which company it shows, so the greeting can say what the caller may do there
	first := r.URL.Query().Get("company")
	op := who.Can(first, auth.Operator)
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	out := make(chan any, 64)
	send := func(v any) {
		select {
		case out <- v:
		default:
		}
	}
	// visitors work the demo's machines (their commands undo themselves); a company's own
	// factory lets only its operators and administrators
	commands := func(op bool) bool { return op || !s.Engine.IsSingle() }
	send(map[string]any{"type": "hello", "protocol": Protocol, "operator": op, "commands": commands(op), "role": who.RoleIn(first), "name": who.Name, "sim": true, "version": s.Version, "sources": s.sourcesFor(func(c string) bool { return c == first })})

	var (
		company  string
		frames   <-chan []byte
		setPlant func(string)
		unwatch  = func() {}
		bucket   = 5.0
		refill   = time.Now()
	)
	defer func() { unwatch() }()

	// The reader only reads; everything is handled on this goroutine.
	in := make(chan clientMsg, 16)
	go func() {
		defer cancel()
		for {
			var m clientMsg
			if err := wsjson.Read(ctx, c, &m); err != nil {
				return
			}
			select {
			case in <- m:
			case <-ctx.Done():
				return
			}
		}
	}()

	handle := func(m clientMsg) {
		if m.Type == "cmd" || m.Type == "time" {
			// a token revoked or expired since the link opened stops counting at once
			if now := resolve(); now.Key != who.Key {
				who, op = now, now.Can(company, auth.Operator)
			}
		}
		switch m.Type {
		case "watch":
			if m.Company != company {
				unwatch()
				company = m.Company
				op = who.Can(company, auth.Operator)
				frames, setPlant, unwatch = s.Engine.Watch(company, m.Plant)
			} else if setPlant != nil {
				setPlant(m.Plant)
			}
		case "plant":
			if setPlant != nil {
				setPlant(m.Plant)
			}
		case "cmd":
			if company == "" || m.Asset == "" {
				return
			}
			if !op && s.Engine.IsSingle() {
				// a company's own factory: only its operators and administrators work the machines
				send(map[string]any{"type": "result", "ok": false, "msg": "只有操作员和管理员能操作设备，" + who.RoleIn(company).Label() + "只能看"})
				return
			}
			if !op {
				// token bucket: a burst of 5, then one every 3 s
				bucket = min(5, bucket+time.Since(refill).Seconds()/3)
				refill = time.Now()
				if bucket < 1 {
					send(map[string]any{"type": "result", "ok": false, "msg": "操作太频繁，稍后再试"})
					return
				}
				bucket--
			}
			if op && s.Guard != nil {
				// an operator's command: judged by the company's guard when it reaches a machine
				v := s.Guard.Send(guard.Origin{Who: who, Via: "live", By: "operator", Browser: m.O},
					guard.Command{Company: company, Plant: m.Plant, Asset: m.Asset, Cmd: m.Cmd, Arg: m.Arg})
				msg := v.Msg
				if v.Outcome == guard.Refused {
					msg = "没有执行：" + msg
				}
				send(map[string]any{"type": "result", "ok": v.Outcome == guard.Sent, "msg": msg})
				return
			}
			res := s.Engine.Command(company, m.Plant, m.Asset, m.Cmd, m.Arg)
			if op {
				var err error
				if !res.OK {
					err = errors.New(res.Msg)
				}
				s.Audit.Record(who, "live", company, "command", m.Plant+"/"+m.Asset, commandText(m.Cmd, m.Arg), err)
			}
			if res.OK {
				// Adapters decide what reaches equipment: operators reach everything, visitors
				// only emulated equipment (public sources).
				by, name := "visitor", ""
				if op {
					by, name = "operator", who.Name
				} else {
					s.scheduleRevert(company, m)
				}
				s.Hub.Command(tags.Command{Company: company, Plant: m.Plant, Asset: m.Asset, Cmd: m.Cmd, Arg: m.Arg, By: by, Name: name, Origin: m.O})
			}
			send(map[string]any{"type": "result", "ok": res.OK, "msg": res.Msg})
		case "time":
			if !op {
				send(map[string]any{"type": "result", "ok": false, "msg": "全厂时钟是共享的，只有操作员可以调整"})
				return
			}
			if company != "" {
				s.Engine.SetTimeScale(company, m.Scale)
				s.Audit.Record(who, "live", company, "clock", "", strconv.FormatFloat(m.Scale, 'g', -1, 64)+"×", nil)
			}
		case "hist":
			if company != "" {
				send(map[string]any{"type": "hist", "plant": m.Plant, "asset": m.Asset, "data": json.RawMessage(s.Engine.Hist(company, m.Plant, m.Asset))})
			}
		}
	}

	sub := s.Hub.Subscribe()
	defer s.Hub.Unsubscribe(sub)
	status := time.NewTicker(5 * time.Second)
	defer status.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-in:
			handle(m)
		case f := <-frames:
			if err := c.Write(ctx, websocket.MessageText, f); err != nil {
				return
			}
		case v := <-out:
			if err := wsjson.Write(ctx, c, v); err != nil {
				return
			}
		case e := <-sub.C:
			// operator / MCP actions on the watched company, for the "who did what" toast
			if e.Type == "cmd" && e.Cmd.Company == company && (e.Cmd.By == "operator" || e.Cmd.By == "mcp") {
				if err := wsjson.Write(ctx, c, e); err != nil {
					return
				}
			}
		case <-status.C:
			// a session ended or a token revoked since the link opened: the page learns at once,
			// and a private factory closes the link
			if now := resolve(); now.Key != who.Key {
				who, op = now, now.Can(company, auth.Operator)
				if err := wsjson.Write(ctx, c, map[string]any{"type": "who", "operator": op, "commands": commands(op), "role": who.RoleIn(company), "name": who.Name}); err != nil {
					return
				}
				if who.Key == "" && s.MustLogin() {
					c.Close(websocket.StatusPolicyViolation, "要先登录")
					return
				}
			}
			watching := company
			if watching == "" {
				watching = first
			}
			if err := wsjson.Write(ctx, c, map[string]any{"type": "sources", "sources": s.sourcesFor(func(c string) bool { return c == watching })}); err != nil {
				return
			}
			// readings unusual for their machine: hints, as public as the readings themselves
			if s.Hints != nil && company != "" {
				if err := wsjson.Write(ctx, c, map[string]any{"type": "anomalies", "anomalies": s.Hints.Current(company)}); err != nil {
					return
				}
			}
		}
	}
}

// commandText is a command as the audit log shows it: "speed 1.2", "stop".
func commandText(cmd string, arg *float64) string {
	if arg == nil {
		return cmd
	}
	return cmd + " " + strconv.FormatFloat(*arg, 'g', -1, 64)
}

// auditLog lists a company's changes for its operators and administrators.
func (s *Server) auditLog(w http.ResponseWriter, r *http.Request) {
	c := r.PathValue("company")
	if !s.caller(r).Can(c, auth.Operator) {
		writeError(w, http.StatusForbidden, "需要这家公司操作员以上的令牌")
		return
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.Audit.List(r.Context(), c, before, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, list)
}

func (s *Server) scheduleRevert(company string, m clientMsg) {
	back, ok := revertOf[m.Cmd]
	if !ok {
		return
	}
	one := 1.0
	time.AfterFunc(visitorRevert, func() {
		var arg *float64
		if back == "speed" {
			arg = &one
		}
		if s.Engine.Command(company, m.Plant, m.Asset, back, arg).OK {
			s.Hub.Command(tags.Command{Company: company, Plant: m.Plant, Asset: m.Asset, Cmd: back, Arg: arg, By: "auto"})
		}
	})
}

// scoped says which companies a request may see things of: the one it names (?company=, a
// factory's own page), else those its token covers.
func (s *Server) scoped(r *http.Request) func(string) bool {
	if c := r.URL.Query().Get("company"); c != "" {
		return func(x string) bool { return x == c }
	}
	who := s.caller(r)
	return func(x string) bool { return who.Key != "" && who.In(x) }
}

// sourcesFor is the adapters with only the equipment of the companies show admits; an adapter
// feeding none of them is left out. A factory's page sees its own equipment, never another
// customer's.
func (s *Server) sourcesFor(show func(company string) bool) []tags.SourceStatus {
	out := []tags.SourceStatus{}
	for _, src := range s.sources() {
		var targets, labels []string
		for i, t := range src.Targets {
			if show(strings.SplitN(t, "/", 2)[0]) {
				targets = append(targets, t)
				if i < len(src.Labels) {
					labels = append(labels, src.Labels[i])
				}
			}
		}
		if len(targets) > 0 {
			src.Targets, src.Labels = targets, labels
			out = append(out, src)
		}
	}
	return out
}

// sources adds readable names (company and plant names from the simulation) to each target.
func (s *Server) sources() []tags.SourceStatus {
	out := s.Hub.Sources()
	if s.Engine == nil {
		return out
	}
	s.namesOnce.Do(func() {
		var list []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Plants []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"plants"`
		}
		s.names = map[string]string{}
		if json.Unmarshal([]byte(s.Engine.List()), &list) == nil {
			for _, c := range list {
				for _, p := range c.Plants {
					s.names[c.ID+"/"+p.ID] = c.Name + " " + p.Name
				}
			}
		}
	})
	for i := range out {
		if out[i].Targets == nil {
			out[i].Targets = []string{}
		}
		for _, t := range out[i].Targets {
			parts := strings.SplitN(t, "/", 3)
			label := t
			if len(parts) == 3 {
				if n, ok := s.names[parts[0]+"/"+parts[1]]; ok {
					label = n + " · " + parts[2]
				}
			}
			out[i].Labels = append(out[i].Labels, label)
		}
	}
	return out
}

// static serves the embedded single-page app: hashed assets cached for a year, the page itself
// revalidated every time, and unknown paths falling back to the page.
func (s *Server) static() http.Handler {
	files := http.FileServerFS(s.Static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "没有这个接口")
			return
		}
		if r.URL.Path == "/" {
			// an installation whose factory is not built yet: its console is where to build it
			if len(s.Engine.CompanyIDs()) == 0 {
				http.Redirect(w, r, "/admin", http.StatusFound)
				return
			}
		}
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(s.Static, p); err != nil {
			if path.Ext(p) != "" {
				http.NotFound(w, r)
				return
			}
			r = r.Clone(r.Context())
			// the console is its own page, and so is the phone page for filling forms in
			if p == "admin" || strings.HasPrefix(p, "admin/") {
				r.URL.Path = "/admin.html"
				p = "admin.html"
			} else if p == "check" {
				r.URL.Path = "/check.html"
				p = "check.html"
			} else {
				r.URL.Path = "/"
				p = "index.html"
			}
		}
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}

// deviceMap tells an integrator where every value of a plant lives under the sf convention:
// the MQTT topics, the Modbus registers and the OPC UA nodes, derived from the plant's machines.
func (s *Server) deviceMap(w http.ResponseWriter, r *http.Request) {
	company, plant := r.PathValue("company"), r.PathValue("plant")
	machines := s.Engine.Machines(company, plant)
	if len(machines) == 0 {
		writeError(w, http.StatusNotFound, "找不到这个厂")
		return
	}
	fleet := s.Engine.Fleet(company, plant)
	prefix := cmp.Or(s.Prefix, "sf")
	base := strings.Join([]string{prefix, company, plant}, "/")
	type mbPoint struct {
		Asset    string         `json:"asset"`
		Field    string         `json:"field"`
		Register string         `json:"register"`
		Address  uint16         `json:"address"`
		Kind     string         `json:"kind"`
		Scale    *float64       `json:"scale,omitempty"`
		Map      map[string]any `json:"map,omitempty"`
	}
	type mbCmd struct {
		Asset      string  `json:"asset"`
		Address    uint16  `json:"address"`
		ArgAddress uint16  `json:"argAddress"`
		ArgScale   float64 `json:"argScale"`
	}
	type uaPoint struct {
		Asset string `json:"asset"`
		Field string `json:"field"`
		Node  string `json:"node"`
	}
	type uaCmd struct {
		Asset   string `json:"asset"`
		Node    string `json:"node"`
		ArgNode string `json:"argNode"`
	}
	mb := sfconv.Expand(config.Source{Type: "modbus", Company: company, Plant: plant}, machines, fleet)
	ua := sfconv.Expand(config.Source{Type: "opcua", Company: company, Plant: plant}, machines, fleet)
	mbPoints, uaPoints := []mbPoint{}, []uaPoint{}
	mbCmds, uaCmds := []mbCmd{}, []uaCmd{}
	for _, p := range mb.Points {
		mbPoints = append(mbPoints, mbPoint{p.Asset, p.Field, p.Register, p.Address, p.Kind, p.Scale, p.Map})
	}
	for _, p := range ua.Points {
		uaPoints = append(uaPoints, uaPoint{p.Asset, p.Field, p.Node})
	}
	// every command of a machine goes through the same register / node: list each machine once
	for _, c := range mb.Commands {
		if len(mbCmds) == 0 || mbCmds[len(mbCmds)-1].Asset != c.Asset {
			mbCmds = append(mbCmds, mbCmd{c.Asset, c.Address, *c.ArgAddress, c.ArgScale})
		}
	}
	for _, c := range ua.Commands {
		if len(uaCmds) == 0 || uaCmds[len(uaCmds)-1].Asset != c.Asset {
			uaCmds = append(uaCmds, uaCmd{c.Asset, c.Node, c.ArgNode})
		}
	}
	writeJSON(w, map[string]any{
		"company": company, "plant": plant,
		"mqtt": map[string]string{"data": base + "/{asset}", "field": base + "/{asset}/{field}", "cmd": base + "/{asset}/cmd"},
		"modbus": map[string]any{"points": mbPoints, "commands": mbCmds,
			"codes": map[string]any{"state": sfconv.States, "command": sfconv.Commands}},
		"opcua": map[string]any{"points": uaPoints, "commands": uaCmds},
	})
}

// writeError answers with the protocol's error body, {"error": msg}.
func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}
