// smartfactory serves the digital twin, its protocol adapters and its MCP endpoint, or with
// `edge` runs a protocol gateway in front of real measurements.
//
//	smartfactory [-config smartfactory.json] [-http :4719] [-demo]
//	sudo smartfactory install       a systemd service of its own (sudo smartfactory uninstall)
//	smartfactory edge -config edge.json
//	smartfactory devices -config devices.json
//	smartfactory token -name 张工 -role operator -company huaduan
//	smartfactory version
//
// and, against a running server, the console's commands (cli.go): login, company, industries,
// tokens, kb, orders, calib, guard, device, checks, value, anomalies, activity, agent.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/liliang-cn/agent-go/v3/pkg/pool"
	"github.com/liliang-cn/alchemy/pkg/alchemy"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"smartfactory/internal/adapters"
	"smartfactory/internal/agents"
	"smartfactory/internal/anomaly"
	"smartfactory/internal/athanor"
	"smartfactory/internal/audit"
	"smartfactory/internal/auth"
	"smartfactory/internal/calib"
	"smartfactory/internal/checks"
	"smartfactory/internal/config"
	"smartfactory/internal/devices"
	"smartfactory/internal/edge"
	"smartfactory/internal/engine"
	"smartfactory/internal/erp"
	"smartfactory/internal/guard"
	"smartfactory/internal/health"
	"smartfactory/internal/history"
	"smartfactory/internal/knowledge"
	"smartfactory/internal/mcptools"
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
	sfweb "smartfactory/internal/web"
	"smartfactory/web"
)

var version = "dev"

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	args := os.Args[1:]
	// the command line for administrators, against a running server
	if len(args) > 0 {
		if run, ok := cliCommands[args[0]]; ok {
			if err := run(ctx, args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, red(err.Error()))
				os.Exit(1)
			}
			return
		}
	}
	cmd := "serve"
	if len(args) > 0 && (args[0] == "serve" || args[0] == "edge" || args[0] == "devices" || args[0] == "history" || args[0] == "token" || args[0] == "instance" || args[0] == "install" || args[0] == "uninstall" || args[0] == "backup" || args[0] == "restore" || args[0] == "version") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "version":
		fmt.Println(version)
	case "edge":
		err = runEdge(ctx, args, log)
	case "devices":
		err = runDevices(ctx, args, log)
	case "history":
		err = runHistory(ctx, args, log)
	case "token":
		err = runToken(args)
	case "instance":
		err = runInstance(args)
	case "install":
		err = runInstall(args)
	case "uninstall":
		err = runUninstall(args)
	case "backup":
		err = runBackup(args)
	case "restore":
		err = runRestore(args)
	default:
		err = serve(ctx, args, log)
	}
	if err != nil {
		log.Error(err.Error())
		os.Exit(1)
	}
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// servePprof serves Go's profiles on addr when SF_PPROF names one on this machine (127.0.0.1:port),
// to find what a server spends its time on.
func servePprof(log *slog.Logger) {
	addr := os.Getenv("SF_PPROF")
	if addr == "" {
		return
	}
	if host, _, err := net.SplitHostPort(addr); err != nil || !loopback(host) {
		log.Warn("SF_PPROF must be a loopback address, e.g. 127.0.0.1:46060", "addr", addr)
		return
	}
	// a mux of its own: the profiles are never on the server's public one
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	go func() { log.Warn("profiling", "addr", addr, "err", http.ListenAndServe(addr, mux)) }()
}

func serve(ctx context.Context, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	path := fs.String("config", "", "config file (JSON); optional")
	addr := fs.String("http", "", "HTTP listen address, overrides the config")
	demo := fs.Bool("demo", false, "run every built-in template as a company of its own (development, a showcase)")
	fs.Parse(args)

	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	if *addr != "" {
		cfg.HTTP = *addr
	}
	servePprof(log)
	if *demo {
		cfg.Demo, cfg.Companies = true, nil
	}

	hub := tags.NewHub()
	eng, err := engine.New(log)
	if err != nil {
		return err
	}
	// readings no machine could give are kept but not believed (cfg.Series.Limits, machine specs)
	validator := &series.Validator{Limits: cfg.Series.Limits, Machines: eng.Machines}
	hub.Check = validator.Check
	// every reading equipment sends, kept in the data directory
	var readings *series.Store
	if cfg.Data != "" {
		if readings, err = series.Open(cfg.Data, series.RetentionFrom(cfg.Series), log); err != nil {
			return fmt.Errorf("series: %w", err)
		}
		readings.Start(ctx)
		defer readings.Close()
	}
	// what each measured machine normally reads, and readings unusual for it
	var hints *anomaly.Detector
	if cfg.Data != "" && !cfg.Series.Anomaly.Off {
		st, err := anomaly.Open(cfg.Data)
		if err != nil {
			return fmt.Errorf("anomaly: %w", err)
		}
		if hints, err = anomaly.New(st, anomaly.SettingsFrom(cfg.Series.Anomaly), nil, log); err != nil {
			st.Close()
			return fmt.Errorf("anomaly: %w", err)
		}
	}
	// the limits the ontology puts on readings ("冷藏设备 temp ≤ 4"), compiled with the knowledge base
	var limits *knowledge.Live
	if cfg.Data != "" {
		limits = knowledge.NewLive(filepath.Join(cfg.Data, "knowledge"), log)
		limits.Alert, limits.Sim = eng.Alert, eng.Readings
	}
	var taps []func(tags.Tag)
	for _, tap := range []struct {
		on  bool
		add func(tags.Tag)
	}{{readings != nil, func(t tags.Tag) { readings.Add(t) }}, {hints != nil, func(t tags.Tag) { hints.Add(t) }}, {limits != nil, func(t tags.Tag) { limits.Add(t) }}} {
		if tap.on {
			taps = append(taps, tap.add)
		}
	}
	switch len(taps) {
	case 0:
	case 1:
		hub.Tap = taps[0]
	default:
		hub.Tap = func(t tags.Tag) {
			for _, tap := range taps {
				tap(t)
			}
		}
	}
	eng.Dir = cfg.Data
	switch {
	case cfg.Companies != nil:
		err = eng.Only(cfg.Companies)
	case cfg.Demo:
		// every built-in template runs
	default:
		err = eng.Single()
	}
	if err != nil {
		return err
	}
	eng.LoadConfigs()
	eng.Restore()
	go eng.Run(ctx)
	for _, h := range cfg.History {
		go history.Record(ctx, eng, h.Company, h.DSN, log)
	}
	// Values read from equipment feed the server-side simulation.
	go func() {
		sub := hub.Subscribe()
		defer hub.Unsubscribe(sub)
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-sub.C:
				if e.Type == "tag" {
					eng.Ingest(e.Tag.Company, e.Tag.Plant, e.Tag.Asset, e.Tag.Field, e.Tag.Value, e.Tag.Source)
				}
			}
		}
	}()
	// devices with credentials of their own, and the CA that signs their certificates
	var devs *mqttauth.Registry
	if cfg.Data != "" {
		if devs, err = mqttauth.Open(cfg.Data); err != nil {
			return fmt.Errorf("devices: %w", err)
		}
		defer devs.Close()
		go devs.Run(ctx)
	}
	var broker *adapters.Broker
	if cfg.MQTT.Listen != "" {
		if broker, err = adapters.StartBroker(cfg.MQTT, hub, devs, log); err != nil {
			if errors.Is(err, syscall.EADDRINUSE) {
				return fmt.Errorf("设备上报用的 MQTT 端口 %s 被别的程序占着（同一台机器上开了两个 SmartFactory？）：在配置文件里把 \"mqtt\": {\"listen\": …} 换一个端口，不用设备接入就写成 \"\"：%w", cfg.MQTT.Listen, err)
			}
			return fmt.Errorf("mqtt broker: %w", err)
		}
		defer broker.Close()
	}
	for _, src := range cfg.Sources {
		if src.Convention == "sf" && (src.Type == "modbus" || src.Type == "opcua") {
			ms := eng.Machines(src.Company, src.Plant)
			if len(ms) == 0 {
				log.Error("source skipped: no such plant", "source", src.Name, "plant", src.Company+"/"+src.Plant)
				continue
			}
			src = sfconv.Expand(src, ms, eng.Fleet(src.Company, src.Plant))
		}
		switch src.Type {
		case "mqtt":
			go adapters.RunMQTT(ctx, src, hub, log)
		case "modbus":
			go adapters.RunModbus(ctx, src, hub, log)
		case "opcua":
			go adapters.RunOPCUA(ctx, src, hub, log)
		}
	}

	advisors := map[string]string{}
	advisorAPI := map[string]sfweb.Advisor{}
	// each company's history, read for the value report (recording keeps its own connection)
	plants := map[string]ops.PlantHistory{}
	for _, h := range cfg.History {
		r := &history.Reader{DSN: h.DSN}
		defer r.Close()
		plants[h.Company] = r
		if h.Advisor != "" {
			advisors[h.Company] = h.Advisor
		}
		if h.AdvisorAPI != "" {
			advisorAPI[h.Company] = sfweb.Advisor{API: strings.TrimRight(h.AdvisorAPI, "/"), Token: h.AdvisorToken, Approver: h.ApproverToken}
		}
	}
	var assistants *agents.Runner
	if cfg.Data != "" {
		assistants, err = agents.New(filepath.Join(cfg.Data, "agents"), eng, log)
		if err != nil {
			return fmt.Errorf("assistants: %w", err)
		}
		assistants.Series = readings
		defer assistants.Close()
		if !assistants.Ready() {
			log.Warn("assistants cannot answer: set LLM_BASE_URL, LLM_API_KEY and LLM_MODEL")
		}
	}
	keys, err := auth.NewKeyring(cfg.Token, cfg.Tokens)
	if err != nil {
		return err
	}
	var trail *audit.Log
	if cfg.Data != "" {
		if trail, err = audit.Open(cfg.Data, log); err != nil {
			return fmt.Errorf("audit log: %w", err)
		}
		defer trail.Close()
		// tokens issued in the console (/admin) live here, next to the config file's
		accounts, err := auth.OpenStore(cfg.Data)
		if err != nil {
			return fmt.Errorf("accounts: %w", err)
		}
		defer accounts.Close()
		if err := keys.Attach(accounts); err != nil {
			return fmt.Errorf("accounts: %w", err)
		}
		// a new installation: the first administrator's token, in a file only this user can read
		if token, err := keys.Bootstrap(); err != nil {
			return fmt.Errorf("first token: %w", err)
		} else if token != "" {
			p := filepath.Join(cfg.Data, "initial-admin-token")
			if err := os.WriteFile(p, []byte(token+"\n"), 0o600); err != nil {
				return err
			}
			log.Warn("new installation: open /admin to set up the administrator; the installation code is in "+p, "file", p)
			// one company's private factory: visitors see the sign-in, and equipment on this
			// machine shows credentials like any other
			if !cfg.Demo {
				accounts.SetSetting(sfweb.SettingMustLogin, "1")
				accounts.SetSetting("mqtt_local", "closed")
			}
		}
		if v, _ := accounts.Setting("mqtt_local"); v == "closed" {
			broker.CloseLocal()
		}
	}
	if assistants != nil {
		assistants.Audit = trail
	}
	if hints != nil {
		// started once the activity log is open: hints go into it
		hints.Audit = trail
		hints.Start(ctx)
		defer hints.Close()
	}
	// each company's knowledge base: its process as a graph, its documents linked to it
	var kb *knowledge.Base
	if cfg.Data != "" {
		if kb, err = knowledge.Open(filepath.Join(cfg.Data, "knowledge"), eng, log); err != nil {
			return fmt.Errorf("knowledge: %w", err)
		}
		defer kb.Close()
		// passages get vectors when an embedding model is configured (CORTEXDB_EMBED_*), and
		// questions then find them by meaning as well as by words and the graph
		if kb.Embedder = cortexdb.EmbedderFromEnv(); kb.Embedder != nil {
			log.Info("knowledge: searching by meaning", "model", kb.Embedder.Model(), "dims", kb.Embedder.Dim())
		}
		if assistants != nil {
			assistants.KB = kb
		}
		limits.Audit, limits.Changed = trail, kb.EventsChanged
		kb.Live = limits
		go limits.Run(ctx)
		eng.OnChange = func(company string, deleted bool) {
			if deleted {
				kb.Drop(company)
				return
			}
			if err := kb.SyncProcess(ctx, company); err != nil {
				log.Error("knowledge: process", "company", company, "err", err)
			}
		}
		go func() {
			for _, c := range eng.CompanyIDs() {
				if err := kb.SyncProcess(ctx, c); err != nil {
					log.Error("knowledge: process", "company", c, "err", err)
				}
				if assistants != nil {
					if n, err := assistants.IndexDocs(ctx, c, false); err != nil {
						log.Error("knowledge: documents", "company", c, "err", err)
					} else if n > 0 {
						log.Info("knowledge: documents indexed", "company", c, "docs", n)
					}
				}
			}
		}()
	}
	// the governed knowledge beside the installation (Athanor): each company's vocabulary and its
	// library, extracted under it and kept with where every fact came from
	var governance sfweb.Governor
	if kb != nil && assistants != nil {
		if acfg, ok, err := athanor.ConfigFromEnv(); err != nil {
			return fmt.Errorf("athanor: %w", err)
		} else if ok {
			ac, err := athanor.Dial(acfg)
			if err != nil {
				return err
			}
			defer ac.Close()
			lib := athanor.Library{
				Docs: func(company string) ([]athanor.DocRef, error) {
					docs, err := assistants.Store.Docs(company)
					out := make([]athanor.DocRef, len(docs))
					for i, d := range docs {
						out[i] = athanor.DocRef{ID: d.ID, Title: d.Title, Version: d.Version}
					}
					return out, err
				},
				Text: func(company, id string) (string, error) {
					_, text, err := assistants.DocText(company, id)
					return text, err
				},
				Original: func(company, id string) (string, []byte, string, bool) {
					orig, err := assistants.Store.File(company, id, 0)
					if err != nil || orig.Path == "" {
						return "", nil, "", false
					}
					var media string
					switch strings.ToLower(filepath.Ext(orig.Name)) {
					case ".docx":
						media = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
					case ".pdf":
						media = "application/pdf"
					case ".pptx":
						media = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
					case ".png":
						media = "image/png"
					case ".jpg", ".jpeg":
						media = "image/jpeg"
					case ".webp":
						media = "image/webp"
					default:
						return "", nil, "", false
					}
					data, err := os.ReadFile(orig.Path)
					if err != nil || len(data) == 0 {
						return "", nil, "", false
					}
					return orig.Name, data, media, true
				},
				KnownEntities: func(company string) ([]alchemy.KnownEntity, error) {
					return companyKnownEntities(eng.CompanyConfig(company)), nil
				},
			}
			gov, err := athanor.NewSync(ac, kb.Schema, lib, filepath.Join(cfg.Data, "athanor"), log)
			if err != nil {
				return fmt.Errorf("athanor: %w", err)
			}
			assistants.DocsChanged = gov.Changed
			assistants.Governed = func(ctx context.Context, company string, names []string) (any, error) {
				return gov.Read(ctx, company, names)
			}
			governed := eng.OnChange
			eng.OnChange = func(company string, deleted bool) {
				if governed != nil {
					governed(company, deleted)
				}
				if !deleted {
					gov.Changed(company)
				}
			}
			for _, c := range eng.CompanyIDs() {
				gov.Changed(c)
			}
			go gov.Run(ctx)
			governance = gov
			log.Info("athanor: governing the libraries", "addr", acfg.Addr, "model", acfg.LLM.Name, "embedder", acfg.Embedder.Name)
		}
	}
	// templates saved or imported on this installation
	var saved *templates.Store
	if cfg.Data != "" {
		if saved, err = templates.Open(filepath.Join(cfg.Data, "templates")); err != nil {
			return err
		}
	}
	// production orders from each company's ERP, run by its lines
	var production *erp.Service
	if cfg.Data != "" {
		orders, err := erp.Open(cfg.Data)
		if err != nil {
			return fmt.Errorf("erp: %w", err)
		}
		defer orders.Close()
		production = erp.New(orders, eng, log)
		if assistants != nil {
			assistants.Orders = orders
		}
		// the orders in each company's knowledge base, linked to its customers, products and lines
		if kb != nil {
			kb.Orders = func(company string) ([]knowledge.OrderInfo, error) {
				list, err := orders.List(company, erp.Filter{Limit: 1000})
				out := make([]knowledge.OrderInfo, len(list))
				for i, o := range list {
					out[i] = knowledge.OrderInfo{No: o.No, PartNo: o.PartNo, Name: o.Name, Customer: o.Customer, Plant: o.Plant, PlantName: o.PlantName,
						Line: o.Line, LineName: o.LineName, Status: o.Status, Qty: o.Qty, Good: o.Good, Scrap: o.Scrap, Due: o.Due,
						Started: o.Started, Finished: o.Finished, Updated: o.Updated}
				}
				return out, err
			}
			production.Changed = kb.OrdersChanged
			go kb.RunOrders(ctx)
		}
		go production.Run(ctx)
		synced := eng.OnChange
		eng.OnChange = func(company string, deleted bool) {
			if synced != nil {
				synced(company, deleted)
			}
			if !deleted {
				production.Reroute(company)
			}
		}
	}
	// each machine's model held against its measurements, and parameters fitted from them
	var calibration *calib.Service
	if cfg.Data != "" && readings != nil {
		st, err := calib.Open(cfg.Data)
		if err != nil {
			return fmt.Errorf("calibration: %w", err)
		}
		defer st.Close()
		calibration = calib.New(st, eng, readings, log)
		go calibration.Run(ctx)
		changed := eng.OnChange
		eng.OnChange = func(company string, deleted bool) {
			if changed != nil {
				changed(company, deleted)
			}
			if !deleted {
				if err := calibration.Push(company); err != nil {
					log.Error("calibration", "company", company, "err", err)
				}
			}
		}
	}
	// commands that would reach a machine: the company's rules, and a person's approval for AI
	var cmds *guard.Guard
	if cfg.Data != "" {
		if cmds, err = guard.Open(cfg.Data, eng, hub, trail, log); err != nil {
			return fmt.Errorf("guard: %w", err)
		}
		defer cmds.Close()
		go cmds.Run(ctx)
	}
	// the forms people fill in by hand at the machines: patrol rounds, first-article checks, lab results
	var manual *checks.Service
	if cfg.Data != "" {
		if manual, err = checks.Open(cfg.Data, eng, hub, log); err != nil {
			return fmt.Errorf("checks: %w", err)
		}
		defer manual.Close()
		if assistants != nil {
			assistants.Checks = manual
		}
	}
	// what each company defines for itself: its types of record, and the records
	var objs *objects.Service
	if cfg.Data != "" {
		if objs, err = objects.Open(cfg.Data); err != nil {
			return fmt.Errorf("objects: %w", err)
		}
		defer objs.Close()
		if assistants != nil {
			assistants.Objects = objs
		}
		// the built-in demo companies start with their records
		for _, c := range eng.CompanyIDs() {
			if err := objs.Seed(c, objects.SeedOf(c)); err != nil {
				log.Warn("objects: seed", "company", c, "err", err)
			}
		}
	}
	// the stores (bar by heat, standard parts, finished parts), the dies, and new parts in development
	var store *stores.Service
	if cfg.Data != "" {
		if store, err = stores.Open(cfg.Data, eng, log); err != nil {
			return fmt.Errorf("stores: %w", err)
		}
		defer store.Close()
		store.Categories = func(company string) []stores.Category { return storeCategories(eng, company) }
		store.Products = func(company string) []stores.ProductRef { return storeProducts(eng, company) }
		if trail != nil {
			system := auth.Who{Name: "库房"}
			store.Event = func(company, kind, target, text string) {
				trail.Record(system, "stores", company, kind, target, text, nil)
			}
		}
		go store.Run(ctx)
		if assistants != nil {
			assistants.Stores = store
		}
		// the BOMs in effect in each company's knowledge base: product —uses→ component
		if kb != nil {
			kb.BOMs = func(company string) ([]knowledge.BOMInfo, error) { return bomInfos(store, company) }
			store.BOMChanged = kb.BOMsChanged
			go kb.RunBOMs(ctx)
		}
	}
	// production plans: the open orders laid out on the lines, published to the queues they run
	var plans *plan.Service
	if cfg.Data != "" && production != nil {
		st, err := plan.Open(cfg.Data)
		if err != nil {
			return fmt.Errorf("plans: %w", err)
		}
		defer st.Close()
		plans = plan.New(st, eng, production, log)
		plans.Stores = store
		plans.HistoryOEE = func(company string) (float64, bool) { return historyOEE(ctx, plants[company]) }
		if assistants != nil {
			assistants.Plans = plans
		}
	}
	// what happens to the machines (checks, reading hints, calibrations, AI commands), in each
	// company's knowledge base
	if kb != nil {
		kb.Watch(knowledge.Sources{Checks: manual, Hints: hints, Calib: calibration, Guard: cmds, Audit: trail})
		go kb.RunEvents(ctx)
	}
	ms := mcptools.New(hub, eng, version, trail, cmds)
	var mq *ops.MQTT
	if broker != nil {
		mq = &ops.MQTT{Prefix: cfg.MQTT.Prefix, Listen: broker.Listening}
		if cfg.MQTT.TLS != nil {
			mq.TLS = cfg.MQTT.TLS.Listen
		}
		for u := range cfg.MQTT.Users {
			mq.Shared = append(mq.Shared, u)
		}
	}
	if manual != nil {
		mcptools.AddChecks(ms, manual)
	}
	// ready-made 3D models looks place, kept here once used (the program's own ship in web/public/models)
	var catalogue *models.Catalog
	if cfg.Data != "" {
		if catalogue, err = models.Open(filepath.Join(cfg.Data, "models"), log); err != nil {
			return err
		}
		catalogue.UA = "SmartFactory/" + version + " (+https://github.com/liliang-cn/smartfactory)"
		if assistants != nil {
			assistants.Models = catalogue
		}
	}
	// per-company CDC database sync and time-series scheduled/realtime automation
	var pipes *pipelines.Service
	if cfg.Data != "" {
		if pipes, err = pipelines.Open(cfg.Data, kb, readings, log); err != nil {
			return fmt.Errorf("pipelines: %w", err)
		}
		pipes.Audit = trail
		if hints != nil {
			pipes.Hints = func(company string) []anomaly.Anomaly {
				if rep, err := hints.Report(company); err == nil && rep != nil {
					return rep.Current
				}
				return nil
			}
			hints.OnOpen = func(a anomaly.Anomaly) {
				pipes.NotifyEvent(pipelines.TriggerInput{
					Company: a.Company, Kind: "anomaly", Plant: a.Plant, Asset: a.Asset, Symptom: a.Text,
				})
			}
		}
		if limits != nil {
			limits.OnFire = func(company string, r knowledge.LiveRecord) {
				pipes.NotifyEvent(pipelines.TriggerInput{
					Company: company, Kind: "violation", Plant: r.Plant, Asset: r.Station, Symptom: r.Text,
				})
			}
		}
		if cmds != nil {
			cmds.OnPending = func(r guard.Request) {
				pipes.NotifyGuardPending(r.Company, r.Plant, r.Asset, fmt.Sprintf("%s 发起 %s（%s）", r.Who, r.Cmd, r.ID))
			}
		}
		if assistants != nil {
			pipes.Triage = func(tctx context.Context, company, asset, symptom string) (string, string, error) {
				if !assistants.Ready() {
					return "", "", agents.ErrNoModel
				}
				who := auth.Who{Name: "数据管道", Role: auth.Member, Companies: []string{company}}
				inst, err := assistants.RunWorkflow(tctx, company, agents.WorkflowFactoryTriage, map[string]any{
					"asset": asset, "symptom": symptom,
				}, who)
				if err != nil {
					return "", "", err
				}
				summary := ""
				for _, n := range inst.Nodes {
					if n.ID == "diagnose" && n.Output != nil {
						if rc, ok := n.Output["root_cause"].(string); ok && rc != "" {
							summary = rc
						}
					}
				}
				return inst.ID, summary, nil
			}
		}
		go pipes.Run(ctx)
	}
	ws := &sfweb.Server{
		Hub: hub, Engine: eng, Keys: keys, Audit: trail, Knowledge: kb, Version: version, Saved: saved, Production: production, Calib: calibration, Series: readings, Guard: cmds, Devices: devs, MQTT: mq, Checks: manual, Hints: hints, Static: web.Dist(), Log: log, Advisors: advisors, AdvisorAPI: advisorAPI, Prefix: cfg.MQTT.Prefix, Agents: assistants,
		History: plants, Stores: store, Objects: objs, Plans: plans, Pipelines: pipes, Models: catalogue, Governance: governance,
		// The server usually listens on loopback behind a reverse proxy, which the SDK's DNS
		// rebinding check mistakes for a local-only server; /mcp requires the bearer token anyway.
		MCP: mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return ms }, &mcp.StreamableHTTPOptions{
			Stateless: true, JSONResponse: true, DisableLocalhostProtection: true,
		}),
	}
	if cfg.Data != "" {
		ws.FirstToken = filepath.Join(cfg.Data, "initial-admin-token")
	}
	mcptools.AddValueTool(ms, ws.Operations().ValueTool)
	if readings != nil {
		mcptools.AddTrend(ms, readings)
	}
	if plans != nil {
		o := ws.Operations()
		mcptools.AddPlan(ms, mcptools.PlanTools{
			Status: func(w auth.Who, company string) (any, error) { return o.PlanStatus(w, company) },
			Rush: func(w auth.Who, company, part string, qty int, due, customer string) (any, error) {
				t, err := erp.ParseTime(due)
				if err != nil {
					return nil, err
				}
				if len(strings.TrimSpace(due)) == 10 {
					t = t.Add(17 * time.Hour)
				}
				return o.PlanRush(w, company, plan.RushInput{Part: part, Qty: qty, Due: t, Customer: customer})
			},
		})
	}
	if store != nil {
		o := ws.Operations()
		mcptools.AddBOM(ms, mcptools.BOMTools{
			Query: func(w auth.Who, company, part, rev string, qty float64) (any, error) {
				return o.QueryBOM(w, company, part, rev, qty)
			},
			WhereUsed: func(w auth.Who, company, q string) (any, error) {
				us, err := o.WhereUsed(w, company, q)
				return map[string]any{"query": q, "count": len(us), "uses": us}, err
			},
			Kitting: func(w auth.Who, company, order string) (any, error) { return o.OrderKit(w, company, order) },
			ECOs: func(w auth.Who, company, part string, limit int) (any, error) {
				return o.ChangeRecords(w, company, part, limit)
			},
		})
	}
	if kb != nil {
		mcptools.AddKnowledge(ms, ws.Operations().KnowledgeTools())
		mcptools.AddKnowledgeHarness(ms, ws.Operations().KnowledgeHarnessTools())
	}
	if objs != nil {
		mcptools.AddOps(ms, ws.Operations().OpTools())
	}
	if pipes != nil {
		mcptools.AddPipelines(ms, ws.Operations().PipelineTools())
	}
	if hints != nil {
		// MCP's tool and the assistants' ask the console's operation, with its checks
		o := ws.Operations()
		report := func(w auth.Who, company string) (*anomaly.Report, error) {
			r, err := o.Anomalies(w, company)
			if err != nil {
				return nil, err
			}
			return &r.Report, nil
		}
		mcptools.AddHints(ms, report)
		if assistants != nil {
			assistants.Hints = report
		}
	}
	// the server's own vitals for the console's 运行状况: sampled every 10 s, the last hour kept
	ws.Health = vitals(ctx, cfg.Data, eng, broker)
	if assistants != nil && assistants.Ready() {
		ws.Model = func() (string, bool) { return os.Getenv("LLM_MODEL"), true }
	}
	srv := &http.Server{Addr: cfg.HTTP, Handler: ws.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	mcpState := "disabled (no token)"
	if !keys.Empty() {
		mcpState = "enabled at /mcp (Bearer token)"
	}
	log.Info("smartfactory serving", "version", version, "http", cfg.HTTP, "companies", eng.CompanyIDs(), "sources", len(cfg.Sources), "mcp", mcpState)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	// Let the engine write its final state before the process goes away.
	select {
	case <-eng.Done:
	case <-time.After(10 * time.Second):
		log.Warn("engine did not finish saving in time")
	}
	return nil
}

// runToken makes a token: the token itself, shown once, and the entry that goes under "tokens"
// in the server config.
func runToken(args []string) error {
	fs := flag.NewFlagSet("token", flag.ExitOnError)
	name := fs.String("name", "", "who holds it, as the audit log shows it")
	role := fs.String("role", "member", "member | operator | admin | erp (the order API only)")
	companies := fs.String("company", "*", "companies it covers, comma-separated; * for every company")
	expires := fs.String("expires", "", "last day it works, YYYY-MM-DD (optional)")
	fs.Parse(args)
	if strings.TrimSpace(*name) == "" {
		return errors.New("token: -name is required")
	}
	r, err := auth.ParseRole(*role)
	if err != nil {
		return err
	}
	var list []string
	for _, c := range strings.Split(*companies, ",") {
		if c = strings.TrimSpace(c); c != "" && c != "*" {
			list = append(list, c)
		}
	}
	token, entry := auth.NewToken(strings.TrimSpace(*name), r, list, *expires)
	if _, err := auth.NewKeyring("", []config.Key{entry}); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(entry, "", "  ")
	fmt.Printf("token (give it to %s; it is not kept anywhere):\n\n  %s\n\nadd to \"tokens\" in the server config:\n\n%s\n", entry.Name, token, b)
	return nil
}

func runEdge(ctx context.Context, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("edge", flag.ExitOnError)
	path := fs.String("config", "edge.json", "edge gateway config (JSON)")
	fs.Parse(args)
	cfg, err := edge.Load(*path)
	if err != nil {
		return err
	}
	log.Info("smartfactory edge starting", "version", version, "scrape", cfg.Scrape, "metrics", len(cfg.Metrics))
	return edge.Run(ctx, cfg, log)
}

func runDevices(ctx context.Context, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("devices", flag.ExitOnError)
	path := fs.String("config", "devices.json", "emulated equipment config (JSON)")
	fs.Parse(args)
	cfg, err := devices.Load(*path)
	if err != nil {
		return err
	}
	eng, err := engine.New(log)
	if err != nil {
		return err
	}
	log.Info("smartfactory devices starting", "version", version, "plants", len(cfg.Plants))
	return devices.Run(ctx, cfg, eng, log)
}

// runHistory: `history model` prints the advisor's semantic model of the history database;
// `history backfill` fills a company's database with what its plants would have done over the
// past days, simulated offline, ending where live recording takes over.
func runHistory(ctx context.Context, args []string, log *slog.Logger) error {
	if len(args) == 0 || (args[0] != "model" && args[0] != "backfill" && args[0] != "load") {
		return errors.New("usage: smartfactory history model | history backfill|load -config file -company id [-days 30] [-warmup 3] [-reset]")
	}
	if args[0] == "model" {
		_, err := os.Stdout.Write(history.Model)
		return err
	}
	fs := flag.NewFlagSet("history "+args[0], flag.ExitOnError)
	path := fs.String("config", "", "server config with the company's history database")
	company := fs.String("company", "", "company id")
	days := fs.Int("days", 30, "days of history to simulate")
	warmup := fs.Float64("warmup", 3, "days simulated first and not recorded, so the plants are in a steady state")
	reset := fs.Bool("reset", false, "empty the database first")
	dt := fs.Float64("dt", 1, "simulation step, seconds")
	fs.Parse(args[1:])
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	dsn := ""
	for _, h := range cfg.History {
		if h.Company == *company {
			dsn = h.DSN
		}
	}
	if dsn == "" {
		return fmt.Errorf("no history database for company %q in %s", *company, *path)
	}
	st, err := history.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	if *reset {
		if err := st.Reset(ctx); err != nil {
			return err
		}
	}
	if args[0] == "load" {
		return loadHistory(ctx, st, log)
	}
	eng, err := engine.NewOffline(log)
	if err != nil {
		return err
	}
	eng.Dir = cfg.Data
	eng.LoadConfigs()
	if err := st.WriteDims(ctx, eng.HistoryDims(*company)); err != nil {
		return err
	}
	end := time.Now().Truncate(time.Hour)
	start := end.Add(-time.Duration(*days) * 24 * time.Hour)
	log.Info("history backfill", "company", *company, "from", start.Format("2006-01-02 15:04"), "to", end.Format("2006-01-02 15:04"), "warmup days", *warmup)
	if !eng.Advance(*company, *warmup*86400, *dt) {
		return fmt.Errorf("no company %q", *company)
	}
	eng.HistoryOn(*company, start)
	t0 := time.Now()
	for h := 0; h < *days*24; h++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		eng.Advance(*company, 3600, *dt)
		if _, err := st.Write(ctx, eng.History(*company, false), start.Add(time.Duration(h+1)*time.Hour)); err != nil {
			return err
		}
		if (h+1)%24 == 0 {
			log.Info("history backfill", "day", (h+1)/24, "of", *days, "elapsed", time.Since(t0).Round(time.Second))
		}
	}
	log.Info("history backfill done", "db", st.Summary(ctx))
	return nil
}

// loadHistory stores what scripts/backfill.mjs prints: the dims, then one line per simulated hour.
func loadHistory(ctx context.Context, st *history.Store, log *slog.Logger) error {
	in := bufio.NewReader(os.Stdin)
	n := 0
	for {
		line, err := in.ReadBytes('\n')
		if len(line) > 0 {
			var rec struct {
				Dims    json.RawMessage `json:"dims"`
				At      int64           `json:"at"`
				History json.RawMessage `json:"history"`
			}
			if err := json.Unmarshal(line, &rec); err != nil {
				return fmt.Errorf("line %d: %w", n+1, err)
			}
			if rec.Dims != nil {
				if err := st.WriteDims(ctx, string(rec.Dims)); err != nil {
					return err
				}
			} else if _, err := st.Write(ctx, string(rec.History), time.UnixMilli(rec.At)); err != nil {
				return err
			}
			n++
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	log.Info("history loaded", "lines", n, "db", st.Summary(ctx))
	return nil
}

// vitals samples the server's vitals until ctx ends. Requests to the language model are counted
// where every model client's connection picks its proxy, which stays the environment's.
func vitals(ctx context.Context, data string, eng *engine.Engine, broker *adapters.Broker) *health.Sampler {
	var calls atomic.Int64
	pool.SetProxy(func(r *http.Request) (*url.URL, error) {
		calls.Add(1)
		return http.ProxyFromEnvironment(r)
	})
	p := health.Probes{
		StepMs: func() float64 { return eng.StepCost().Seconds() * 1000 },
		Viewers: func() int {
			n := 0
			for _, v := range eng.Watchers() {
				n += v
			}
			return n
		},
		ModelCalls: calls.Load,
	}
	if broker != nil {
		p.Devices = func() int { return int(atomic.LoadInt64(&broker.Info.ClientsConnected)) }
	}
	h := health.New(data, p)
	go h.Run(ctx.Done())
	return h
}

// historyOEE is a company's OEE over the last 7 days of its history database.
func historyOEE(ctx context.Context, h ops.PlantHistory) (float64, bool) {
	if h == nil {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	to := time.Now()
	days, err := h.Days(ctx, to.AddDate(0, 0, -7), to)
	if err != nil {
		return 0, false
	}
	var planned, good float64
	for _, d := range days {
		planned += d.PlannedS
		good += d.GoodIdealS
	}
	if planned < 3600 {
		return 0, false
	}
	return good / planned, true
}

// companyKnownEntities builds alchemy KnownEntity grounding entries from a company's authoritative
// stations, lines, and products so governed document extraction aligns to the live twin registry.
func companyKnownEntities(raw string) []alchemy.KnownEntity {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var m knowledge.Model
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []alchemy.KnownEntity
	add := func(id, typ, name string, aliases ...string) {
		name = strings.TrimSpace(name)
		typ = strings.TrimSpace(typ)
		if name == "" || typ == "" {
			return
		}
		key := typ + "\x00" + strings.ToLower(name)
		if seen[key] {
			return
		}
		seen[key] = true
		var cleanAliases []string
		aliasSeen := map[string]bool{strings.ToLower(name): true}
		for _, a := range aliases {
			a = strings.TrimSpace(a)
			if a == "" || aliasSeen[strings.ToLower(a)] {
				continue
			}
			aliasSeen[strings.ToLower(a)] = true
			cleanAliases = append(cleanAliases, a)
		}
		out = append(out, alchemy.KnownEntity{ID: id, Type: typ, Name: name, Aliases: cleanAliases})
	}
	for _, p := range m.Plants {
		for _, l := range p.Lines {
			add("line:"+l.ID, "产线", l.Name, l.ID)
			if l.Product.Name != "" {
				typ := "产品"
				if len(l.Product.Classes) > 0 && strings.TrimSpace(l.Product.Classes[0]) != "" {
					typ = l.Product.Classes[0]
				}
				add("product:"+l.Product.Key, typ, l.Product.Name, l.Product.PartNo, l.Product.Key)
			}
			for _, st := range l.Stations {
				typ := "设备"
				if len(st.Classes) > 0 && strings.TrimSpace(st.Classes[0]) != "" {
					typ = st.Classes[0]
				}
				name := st.Name
				if name == "" {
					name = st.Label
				}
				if name == "" {
					name = st.Code
				}
				add("station:"+st.ID, typ, name, st.Code, st.Label, st.ID)
			}
		}
	}
	return out
}
