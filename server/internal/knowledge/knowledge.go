// Package knowledge is each company's knowledge base: its process as a graph (plants, lines,
// stations in order, products, machines, suppliers, customers) laid out by the engine, its
// production orders linked to the customer, product and line of each, what recently happened to
// its machines (checks, reading hints, calibrations, AI commands) linked to the station, and its
// documents cut into passages and linked to the things in that graph they name. Questions are answered from all of
// them at once: a passage that names a machine is found from a question that only names the
// station built from it, a customer's orders from a question that names the customer. It is a
// CortexDB file per company, without embeddings (BM25 plus a personalized PageRank walk over the
// graph, started from the things the question names).
package knowledge

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"
	"github.com/liliang-cn/cortexdb/v2/pkg/graph"

	"smartfactory/internal/engine"
)

// Base holds every company's knowledge, opened when first used.
type Base struct {
	dir string
	eng *engine.Engine
	log *slog.Logger

	mu  sync.Mutex
	dbs map[string]*company

	// Embedder, when set, gives passages vectors, so a question finds them by meaning as well
	// as by words and the graph (CortexDB searches both). Set it before the first company opens.
	Embedder *cortexdb.OpenAIEmbedder
	// each company's ontology (ontology.go)
	ontos map[string]*ontoDB
	// Live checks the ontology's limits on readings (live.go); nil checks none.
	Live *Live

	// Orders reads a company's production orders (from the ERP connection); nil keeps none.
	Orders func(company string) ([]OrderInfo, error)
	omu    sync.Mutex
	dirty  map[string]bool
	kick   chan struct{}

	// What happened to a company's machines (events.go); nil keeps none of that kind.
	Checks       func(company string, since time.Time) ([]CheckInfo, error)
	Rounds       func(company string) ([]RoundInfo, error)
	Anomalies    func(company string, since time.Time) ([]AnomalyInfo, error)
	Calibrations func(company string) ([]CalibInfo, error)
	Commands     func(company string, since time.Time) ([]CommandInfo, error)
	edirty       map[string]bool

	// BOMs reads a company's BOMs in effect (bom.go); nil keeps none.
	BOMs   func(company string) ([]BOMInfo, error)
	bmu    sync.Mutex
	bdirty map[string]bool
	bkick  chan struct{}
	ekick  chan struct{}

	// each company's live view (view.go), once opened
	vmu   sync.Mutex
	views map[string]*view
}

type company struct {
	mu sync.Mutex // one writer at a time
	db *cortexdb.DB
}

func Open(dir string, eng *engine.Engine, log *slog.Logger) (*Base, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Base{dir: dir, eng: eng, log: log, dbs: map[string]*company{}, ontos: map[string]*ontoDB{}, dirty: map[string]bool{}, kick: make(chan struct{}, 1),
		edirty: map[string]bool{}, ekick: make(chan struct{}, 1),
		bdirty: map[string]bool{}, bkick: make(chan struct{}, 1)}, nil
}

func (b *Base) Close() {
	b.closeViews()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.dbs {
		c.db.Close()
	}
	b.dbs = map[string]*company{}
	for _, o := range b.ontos {
		o.mu.Lock()
		if o.db != nil {
			o.db.Close()
			o.db = nil
		}
		o.mu.Unlock()
	}
	b.ontos = map[string]*ontoDB{}
}

func (b *Base) open(id string) (*company, error) {
	if !engine.ValidID.MatchString(id) {
		return nil, fmt.Errorf("company %q", id)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if c, ok := b.dbs[id]; ok {
		return c, nil
	}
	// a base written with another embedding model (or none) has vectors this one cannot compare
	// with: it is written again from scratch, from the process, the orders, the events and the
	// documents, which all come back by themselves once their state files are gone
	sig, mark := b.embedSig(), filepath.Join(b.dir, id+".embed")
	prev, _ := os.ReadFile(mark)
	reset := strings.TrimSpace(string(prev)) != sig
	if reset {
		for _, f := range []string{id + ".db", id + ".db-wal", id + ".db-shm", id + ".process.json", id + ".orders.json", id + ".events.json", id + ".boms.json"} {
			os.Remove(filepath.Join(b.dir, f))
		}
	}
	// no inference rules are declared: the maintainer would only poll the change feed
	opts := []cortexdb.Option{cortexdb.WithAutoInference(false)}
	if b.Embedder != nil {
		opts = append(opts, cortexdb.WithEmbedder(b.Embedder))
	}
	db, err := cortexdb.Open(cortexdb.DefaultConfig(filepath.Join(b.dir, id+".db")), opts...)
	if err != nil {
		return nil, err
	}
	if reset {
		if err := os.WriteFile(mark, []byte(sig), 0o644); err != nil {
			db.Close()
			return nil, err
		}
		if sig != "" || len(prev) > 0 {
			b.log.Info("knowledge: written again for the embedding model", "company", id, "model", cmp.Or(sig, "none"))
		}
		go func() {
			b.OrdersChanged(id)
			b.EventsChanged(id)
			b.BOMsChanged(id)
		}()
	}
	c := &company{db: db}
	b.dbs[id] = c
	return c, nil
}

// embedSig names the embedding model the base is written with, "" for none.
func (b *Base) embedSig() string {
	if b.Embedder == nil {
		return ""
	}
	return fmt.Sprintf("%s %d", b.Embedder.Model(), b.Embedder.Dim())
}

// Drop forgets a deleted company's knowledge.
func (b *Base) Drop(id string) {
	b.closeView(id)
	b.mu.Lock()
	if c, ok := b.dbs[id]; ok {
		c.db.Close()
		delete(b.dbs, id)
	}
	b.dropOntology(id)
	b.mu.Unlock()
	if b.Live != nil {
		b.Live.Set(id, nil)
	}
	if engine.ValidID.MatchString(id) {
		for _, f := range []string{id + ".db", id + ".db-wal", id + ".db-shm", id + ".process.json", id + ".orders.json", id + ".events.json", id + ".embed"} {
			os.Remove(filepath.Join(b.dir, f))
		}
	}
}

// ---- the process ----

// Model is a company's process as the engine lays it out.
type Model struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Plants []Plant `json:"plants"`
	// Ontology is its industry packs' and its own, merged (nil: none declared).
	Ontology *Ontology `json:"ontology,omitempty"`
}

type Plant struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Hall          string   `json:"hall"`
	Site          string   `json:"site"`
	Industry      string   `json:"industry"`
	Unit          string   `json:"unit"`
	Warehouse     string   `json:"warehouse"`
	FinishedGoods string   `json:"finishedGoods"`
	Carriers      []string `json:"carriers"`
	// Areas are its 车间 in order, each with the ids of its lines: one, the hall, when it lists none.
	Areas []Area `json:"areas"`
	Lines []Line `json:"lines"`
}

// Area is a plant's 车间 (the area level of the plant breakdown): a zone holding some of its lines.
type Area struct {
	Code  string   `json:"code"`
	Name  string   `json:"name"`
	Note  string   `json:"note"`
	Lines []string `json:"lines"`
}

// areas is the plant's areas; a model written before plants had areas has one, the hall, with every line.
func (p Plant) areas() []Area {
	if len(p.Areas) > 0 {
		return p.Areas
	}
	a := Area{Code: "A1", Name: cmp.Or(p.Hall, "生产车间")}
	for _, l := range p.Lines {
		a.Lines = append(a.Lines, l.ID)
	}
	return []Area{a}
}

// areaOf is the area a line stands in.
func (p Plant) areaOf(line string) Area {
	as := p.areas()
	for _, a := range as {
		if slices.Contains(a.Lines, line) {
			return a
		}
	}
	return as[0]
}

type Line struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Note string `json:"note"`
	// Area is the code of the area it stands in.
	Area     string    `json:"area"`
	Product  Product   `json:"product"`
	Stations []Station `json:"stations"`
}

type Product struct {
	Key       string   `json:"key"`
	Name      string   `json:"name"`
	Stages    []string `json:"stages"`
	PartNo    string   `json:"partNo"`
	Material  string   `json:"material"`
	Weight    float64  `json:"weight"`
	Customers []string `json:"customers"`
	Suppliers []string `json:"suppliers"`
	// Variants are the part numbers of the family a line can run.
	Variants []string `json:"variants"`
	// Classes are the ontology's classes it is bound to; Individual the named thing it is.
	Classes    []string `json:"classes"`
	Individual string   `json:"individual"`
}

type Station struct {
	ID    string  `json:"id"`
	Label string  `json:"label"`
	Name  string  `json:"name"`
	Code  string  `json:"code"`
	Cycle float64 `json:"cycle"`
	Makes string  `json:"makes"`
	Kind  string  `json:"kind"`
	// Machine is the pack's key of its machine; Classes the ontology's classes that machine is bound to.
	Machine string   `json:"machine"`
	Classes []string `json:"classes"`
}

// The kinds of things in the graph, and how they relate.
const (
	TCompany  = "company"
	TPlant    = "plant"
	TArea     = "area"
	TLine     = "line"
	TStation  = "station"
	TMachine  = "machine"
	TProduct  = "product"
	TSupplier = "supplier"
	TCustomer = "customer"
	TOrder    = "order"
	// a component in a BOM: a forging, a bought-in or standard part, raw material, a consumable
	TComponent = "component"
	// what happened to a machine: a check filled in on it, a hint that a reading is unusual, its
	// calibration, a command an AI sent it, a reading out of the ontology's limits
	TCheck       = "check"
	TAnomaly     = "anomaly"
	TCalibration = "calibration"
	TCommand     = "command"
	TViolation   = "violation"

	RHasPlant   = "has_plant"
	RHasArea    = "has_area"
	RHasLine    = "has_line"
	RMakes      = "makes"
	RHasStation = "has_station"
	RIsA        = "is_a"
	RFeeds      = "feeds"
	RSupplies   = "supplies"
	RSoldTo     = "sold_to"
	// an order is for a customer, of a product, and runs on a line
	RForCustomer = "for_customer"
	ROfProduct   = "of_product"
	RRunsOn      = "runs_on"
	// a part uses its components (its BOM), and is a part number of a product family
	RUses      = "uses"
	RVariantOf = "variant_of"
	// each of what happened is linked to the station it happened on
	RCheckedOn  = "checked_on"
	RSeenOn     = "seen_on"
	RCalibrates = "calibrates"
	RTargets    = "targets"
	RBreachedOn = "breached_on"
)

// relations are the relation types the graph keeps (the rest are CortexDB's own: mentions, …).
var relations = []string{RHasPlant, RHasArea, RHasLine, RMakes, RHasStation, RIsA, RFeeds, RSupplies, RSoldTo, RForCustomer, ROfProduct, RRunsOn,
	RCheckedOn, RSeenOn, RCalibrates, RTargets, RBreachedOn, RUses, RVariantOf}

func (b *Base) model(id string) (*Model, error) {
	js := b.eng.ProcessModel(id)
	if js == "null" {
		return nil, fmt.Errorf("no company %q", id)
	}
	var m Model
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// names gives each thing in the model the name it is known by in the graph. A line or station
// name that recurs in another plant gets the plant's name in front ("二厂 HP-101").
type names struct {
	area    map[string]string // plant/area code → name
	line    map[string]string // plant/line → name
	station map[string]string // plant/station → name
}

func nameModel(m *Model) names {
	n := names{area: map[string]string{}, line: map[string]string{}, station: map[string]string{}}
	lineCount, stCount, areaCount := map[string]int{}, map[string]int{}, map[string]int{}
	for _, p := range m.Plants {
		for _, a := range p.areas() {
			areaCount[a.Name]++
		}
	}
	for _, p := range m.Plants {
		for _, a := range p.areas() {
			n.area[p.ID+"/"+a.Code] = a.Name
			// two plants' 生产车间, or an area named like its plant: the plant's name in front
			if areaCount[a.Name] > 1 || a.Name == p.Name {
				n.area[p.ID+"/"+a.Code] = p.Name + " " + a.Name
			}
		}
	}
	for _, p := range m.Plants {
		for _, l := range p.Lines {
			lineCount[l.Name]++
			for _, s := range l.Stations {
				stCount[s.ID]++
			}
		}
	}
	for _, p := range m.Plants {
		for _, l := range p.Lines {
			n.line[p.ID+"/"+l.ID] = l.Name
			if lineCount[l.Name] > 1 {
				n.line[p.ID+"/"+l.ID] = p.Name + " " + l.Name
			}
			for _, s := range l.Stations {
				n.station[p.ID+"/"+s.ID] = s.ID
				if stCount[s.ID] > 1 {
					n.station[p.ID+"/"+s.ID] = p.Name + " " + s.ID
				}
			}
		}
	}
	return n
}

// item is one passage the base keeps, with the things it is about.
type item struct {
	id, title, text string
	meta            map[string]string
	ents            []cortexdb.ToolEntityInput
	rels            []cortexdb.ToolRelationInput
}

func (it *item) ent(name, typ, desc string) {
	for _, e := range it.ents {
		if e.Name == name && e.Type == typ {
			return
		}
	}
	it.ents = append(it.ents, cortexdb.ToolEntityInput{Name: name, Type: typ, Description: desc, ChunkIDs: []string{chunkID(it.id)}})
}

func (it *item) rel(from, typ, to string) {
	it.rels = append(it.rels, cortexdb.ToolRelationInput{From: from, To: to, Type: typ, ChunkIDs: []string{chunkID(it.id)}})
}

func chunkID(kid string) string { return "chunk:" + kid + ":000" }

// processItems writes the model out as passages: the company, each plant, each line with its
// stations in order, each product with its suppliers and customers.
func processItems(m *Model) []item {
	n := nameModel(m)
	var out []item
	co := item{id: "proc:company", title: m.Name, meta: map[string]string{"kind": "process"}}
	co.ent(m.Name, TCompany, "")
	var plants []string
	for _, p := range m.Plants {
		lines := 0
		for range p.Lines {
			lines++
		}
		plants = append(plants, fmt.Sprintf("%s（%s，%d 条线）", p.Name, p.Hall, lines))
		co.ent(p.Name, TPlant, p.Hall)
		co.rel(m.Name, RHasPlant, p.Name)
	}
	co.text = fmt.Sprintf("%s有 %d 个工厂：%s。", m.Name, len(m.Plants), strings.Join(plants, "、"))
	out = append(out, co)

	products := map[string]Product{}
	var order []string
	for _, p := range m.Plants {
		pl := item{id: "proc:plant:" + p.ID, title: m.Name + " " + p.Name, meta: map[string]string{"kind": "process", "plant": p.ID}}
		pl.ent(p.Name, TPlant, p.Hall)
		var lines []string
		for _, l := range p.Lines {
			ln := n.line[p.ID+"/"+l.ID]
			pl.ent(ln, TLine, l.Note)
			pl.rel(p.Name, RHasLine, ln)
			lines = append(lines, fmt.Sprintf("%s（%s，%d 台设备）", ln, l.Product.Name, len(l.Stations)))
		}
		var areas []string
		for _, a := range p.areas() {
			an := n.area[p.ID+"/"+a.Code]
			pl.ent(an, TArea, a.Note)
			pl.rel(p.Name, RHasArea, an)
			areas = append(areas, fmt.Sprintf("%s（%d 条线）", an, len(a.Lines)))
		}
		site := "车间"
		if p.Site == "outdoor" {
			site = "户外场地"
		}
		where := fmt.Sprintf("%s「%s」", site, p.Hall)
		if len(p.Areas) > 1 {
			where = fmt.Sprintf("分 %d 个车间：%s", len(p.Areas), strings.Join(areas, "、"))
		}
		pl.text = fmt.Sprintf("%s的%s，%s，行业：%s。有 %d 条线：%s。原料存放在%s，成品放在%s%s。",
			m.Name, p.Name, where, p.Industry, len(p.Lines), strings.Join(lines, "、"), p.Warehouse, p.FinishedGoods,
			func() string {
				if len(p.Carriers) == 0 {
					return ""
				}
				return "，由" + strings.Join(uniq(p.Carriers), "、") + "运给客户"
			}())
		out = append(out, pl)
		out = append(out, areaItems(m, n, p)...)

		for _, l := range p.Lines {
			ln := n.line[p.ID+"/"+l.ID]
			ar := p.areaOf(l.ID)
			an := n.area[p.ID+"/"+ar.Code]
			it := item{id: "proc:line:" + p.ID + ":" + l.ID, title: p.Name + " " + l.Name, meta: map[string]string{"kind": "process", "plant": p.ID, "area": ar.Code, "line": l.ID}}
			it.ent(ln, TLine, l.Note)
			// the area's passage declares its lines (declared twice, a relation shows twice)
			it.ent(an, TArea, ar.Note)
			it.ent(l.Product.Name, TProduct, l.Product.PartNo)
			it.rel(ln, RMakes, l.Product.Name)
			var steps []string
			var prev string
			slowest := Station{}
			for i, s := range l.Stations {
				sn := n.station[p.ID+"/"+s.ID]
				it.ent(sn, TStation, s.Name)
				it.ent(s.Label, TMachine, "")
				it.rel(ln, RHasStation, sn)
				it.rel(sn, RIsA, s.Label)
				if prev != "" {
					it.rel(prev, RFeeds, sn)
				}
				prev = sn
				step := fmt.Sprintf("%d. %s %s，节拍 %g 秒", i+1, s.Name, s.ID, s.Cycle)
				if s.Name != s.Label {
					step += "（" + s.Label + "）"
				}
				if s.Makes != "" && readable(s.Makes) {
					step += "，做成" + s.Makes
				}
				steps = append(steps, step)
				if s.Cycle > slowest.Cycle {
					slowest = s
				}
			}
			it.text = fmt.Sprintf("%s %s%s在%s，生产%s。工序依次是：\n%s\n最慢的工序是 %s %s（%g 秒），决定这条线的节拍。",
				p.Name, l.Name, paren(l.Note), ar.Name, l.Product.Name, strings.Join(steps, "\n"), slowest.ID, slowest.Name, slowest.Cycle)
			out = append(out, it)
			out = append(out, stationItems(n, p, l, ln)...)
			if _, ok := products[l.Product.Key]; !ok {
				products[l.Product.Key] = l.Product
				order = append(order, l.Product.Key)
			}
		}
	}
	for _, k := range order {
		pr := products[k]
		it := item{id: "proc:product:" + k, title: pr.Name, meta: map[string]string{"kind": "process", "product": k}}
		it.ent(pr.Name, TProduct, pr.PartNo)
		var b strings.Builder
		fmt.Fprintf(&b, "%s", pr.Name)
		if pr.PartNo != "" {
			fmt.Fprintf(&b, "（零件号 %s）", pr.PartNo)
		}
		if vs := uniq(pr.Variants); len(vs) > 1 || len(vs) == 1 && vs[0] != pr.PartNo {
			fmt.Fprintf(&b, "，可做料号 %s", strings.Join(vs, "、"))
		}
		if pr.Material != "" {
			fmt.Fprintf(&b, "，材料 %s", pr.Material)
		}
		if pr.Weight > 0 {
			fmt.Fprintf(&b, "，单件 %g kg", pr.Weight)
		}
		if len(pr.Stages) > 0 && readable(pr.Stages[0]) {
			fmt.Fprintf(&b, "。工序状态：%s", strings.Join(pr.Stages, " → "))
		}
		for _, s := range uniq(pr.Suppliers) {
			it.ent(s, TSupplier, "")
			it.rel(s, RSupplies, pr.Name)
		}
		for _, c := range uniq(pr.Customers) {
			it.ent(c, TCustomer, "")
			it.rel(pr.Name, RSoldTo, c)
		}
		if len(pr.Suppliers) > 0 {
			fmt.Fprintf(&b, "。原材料供应商：%s", strings.Join(uniq(pr.Suppliers), "、"))
		}
		if len(pr.Customers) > 0 {
			fmt.Fprintf(&b, "。客户：%s", strings.Join(uniq(pr.Customers), "、"))
		}
		b.WriteString("。")
		it.text = b.String()
		out = append(out, it)
	}
	return out
}

// areaItems are one passage per area (车间) of a plant: its lines and every machine in it, by tag,
// so "压铸车间有哪些设备" is answered by the passage about 压铸车间.
func areaItems(m *Model, n names, p Plant) []item {
	areas := p.areas()
	out := make([]item, 0, len(areas))
	for _, a := range areas {
		an := n.area[p.ID+"/"+a.Code]
		it := item{id: "proc:area:" + p.ID + ":" + a.Code, title: p.Name + " " + a.Name, meta: map[string]string{"kind": "process", "plant": p.ID, "area": a.Code}}
		it.ent(an, TArea, a.Note)
		it.ent(p.Name, TPlant, p.Hall)
		var lines, machines []string
		count := 0
		for _, l := range p.Lines {
			if !slices.Contains(a.Lines, l.ID) {
				continue
			}
			ln := n.line[p.ID+"/"+l.ID]
			it.ent(ln, TLine, l.Note)
			it.rel(an, RHasLine, ln)
			lines = append(lines, fmt.Sprintf("%s（%s）", ln, l.Product.Name))
			for _, s := range l.Stations {
				machines = append(machines, n.station[p.ID+"/"+s.ID]+" "+s.Name)
				count++
			}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s是%s%s的车间（编码 %s）%s", an, m.Name, p.Name, a.Code, paren(a.Note))
		if len(lines) == 0 {
			b.WriteString("，现在没有产线。")
		} else {
			fmt.Fprintf(&b, "，有 %d 条线：%s。共 %d 台设备：%s。", len(lines), strings.Join(lines, "、"), count, strings.Join(machines, "、"))
		}
		it.text = b.String()
		out = append(out, it)
	}
	return out
}

// stationItems are one passage per station of a line: where it is, what it is, what comes before
// and after it, so "HP-101 的上游" is answered by the passage about HP-101.
func stationItems(n names, p Plant, l Line, ln string) []item {
	out := make([]item, 0, len(l.Stations))
	ar := p.areaOf(l.ID)
	for i, s := range l.Stations {
		sn := n.station[p.ID+"/"+s.ID]
		it := item{id: "proc:station:" + p.ID + ":" + s.ID, title: sn + " " + s.Name, meta: map[string]string{"kind": "process", "plant": p.ID, "area": ar.Code, "line": l.ID, "station": s.ID}}
		it.ent(sn, TStation, s.Name)
		it.ent(s.Label, TMachine, "")
		it.ent(ln, TLine, l.Note)
		var b strings.Builder
		fmt.Fprintf(&b, "%s 是%s%s %s的第 %d 道工序：%s", sn, p.Name, ar.Name, l.Name, i+1, s.Name)
		if s.Name != s.Label {
			fmt.Fprintf(&b, "（%s）", s.Label)
		}
		fmt.Fprintf(&b, "，节拍 %g 秒", s.Cycle)
		if s.Makes != "" && readable(s.Makes) {
			fmt.Fprintf(&b, "，做成%s", s.Makes)
		}
		// the neighbours are named in the text only: declared, every station's passage would sit
		// next to two others and a walk from one station would spread along the whole line
		if i > 0 {
			up := l.Stations[i-1]
			fmt.Fprintf(&b, "。上游（上一道）是 %s %s", n.station[p.ID+"/"+up.ID], up.Name)
		} else {
			b.WriteString("。它是这条线的第一道，上游是原料")
		}
		if i+1 < len(l.Stations) {
			dn := l.Stations[i+1]
			fmt.Fprintf(&b, "；下游（下一道）是 %s %s。", n.station[p.ID+"/"+dn.ID], dn.Name)
		} else {
			b.WriteString("；它是最后一道，下游是成品。")
		}
		it.text = b.String()
		out = append(out, it)
	}
	return out
}

func paren(s string) string {
	if s == "" {
		return ""
	}
	return "（" + s + "）"
}

// readable reports whether a stage name is written for people (a config's own keys, like
// "billet", are not).
func readable(s string) bool {
	for _, r := range s {
		if r > 127 {
			return true
		}
	}
	return false
}

func uniq(s []string) []string {
	out := []string{}
	for _, x := range s {
		if x != "" && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// processFormat changes whenever processItems writes differently, so every base is written again.
const processFormat = "7"

// processState is what was last written for a company's process, so an unchanged process is not
// written again.
type processState struct {
	Hash string   `json:"hash"`
	IDs  []string `json:"ids"`
}

func (b *Base) statePath(id string) string { return filepath.Join(b.dir, id+".process.json") }

// SyncProcess writes the company's process into its knowledge base, if it changed since the
// last time.
func (b *Base) SyncProcess(ctx context.Context, id string) error {
	m, err := b.model(id)
	if err != nil {
		return err
	}
	// the ontology, and the limits it puts on readings, follow the process and the ontology
	if b.Live != nil {
		b.Live.Set(id, liveWatches(m))
	}
	if err := b.syncOntology(ctx, id, m); err != nil {
		b.log.Error("knowledge: ontology", "company", id, "err", err)
	}
	pm := *m
	pm.Ontology = nil
	raw, _ := json.Marshal(pm)
	sum := sha256.Sum256(append(raw, processFormat...))
	hash := hex.EncodeToString(sum[:])
	var st processState
	if prev, err := os.ReadFile(b.statePath(id)); err == nil {
		json.Unmarshal(prev, &st)
	}
	if st.Hash == hash {
		return nil
	}
	c, err := b.open(id)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	items := processItems(m)
	keep := map[string]bool{}
	for _, it := range items {
		keep[it.id] = true
	}
	for _, old := range st.IDs {
		if !keep[old] {
			c.db.DeleteKnowledge(ctx, cortexdb.KnowledgeDeleteRequest{KnowledgeID: old})
		}
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		if err := save(ctx, c.db, it); err != nil {
			return fmt.Errorf("%s: %w", it.id, err)
		}
		ids = append(ids, it.id)
	}
	prune(ctx, c.db, nil)
	out, _ := json.Marshal(processState{Hash: hash, IDs: ids})
	return os.WriteFile(b.statePath(id), out, 0o644)
}

// prune removes the nodes CortexDB's own extraction adds beside the ones declared here: the
// prefixes of codes ("HP" of HP-101, which would tie every press of every plant together) and
// passage titles read as names ("一厂 曲轴 1 线" beside the line 曲轴 1 线). A walk over the graph
// leaks through them into everything that shares a prefix. Given the names to keep of some kinds
// (orders, checks …), it also removes the nodes of those kinds not among them.
const pruneExtractedProducer = "smartfactory.prune_extracted"

func prune(ctx context.Context, db *cortexdb.DB, keep map[string]map[string]bool) {
	types := []string{"entity"}
	for k := range keep {
		types = append(types, k)
	}
	nodes, err := db.Graph().ListNodes(ctx, &graph.GraphFilter{NodeTypes: types})
	if err != nil {
		return
	}
	var extractedIDs, staleIDs []string
	for _, n := range nodes {
		if n.NodeType == "entity" {
			extractedIDs = append(extractedIDs, n.ID)
			continue
		}
		if names, ok := keep[n.NodeType]; ok {
			name, _ := n.Properties["name"].(string)
			if name == "" {
				name = n.Content
			}
			if names[name] {
				continue
			}
		}
		staleIDs = append(staleIDs, n.ID)
	}
	if len(extractedIDs) > 0 {
		// SaveKnowledge always runs CortexDB's built-in heuristic extractor, creating untyped
		// "entity" nodes beside our declared entities. Deleting them via DeleteNodesBatch
		// archives all their synthetic mentions/co_occurs edges into graph_edge_history, which
		// immediately triggers GraphHealth's supersession alert on a fresh SyncProcess. Tag these
		// deletions and strip only their synthetic history entries so real domain history stays.
		pctx := graph.WithInvalidation(ctx, graph.Invalidation{
			Reason:   graph.ReasonPruned,
			Producer: pruneExtractedProducer,
		})
		for _, chunk := range chunkStrings(extractedIDs, 200) {
			db.Graph().DeleteNodesBatch(pctx, chunk)
		}
		if sqlDB := db.SQL(); sqlDB != nil {
			_, _ = sqlDB.ExecContext(ctx, `DELETE FROM graph_edge_history WHERE producer = ?`, pruneExtractedProducer)
			_, _ = sqlDB.ExecContext(ctx, `DELETE FROM graph_node_history WHERE producer = ?`, pruneExtractedProducer)
		}
	}
	if len(staleIDs) > 0 {
		for _, chunk := range chunkStrings(staleIDs, 200) {
			db.Graph().DeleteNodesBatch(ctx, chunk)
		}
	}
}

func chunkStrings(xs []string, size int) [][]string {
	if len(xs) <= size {
		return [][]string{xs}
	}
	out := make([][]string, 0, (len(xs)+size-1)/size)
	for i := 0; i < len(xs); i += size {
		out = append(out, xs[i:min(i+size, len(xs))])
	}
	return out
}

func save(ctx context.Context, db *cortexdb.DB, it item) error {
	_, err := db.SaveKnowledge(ctx, cortexdb.KnowledgeSaveRequest{
		KnowledgeID: it.id, Title: it.title, Content: it.text, ChunkSize: 8000, Metadata: it.meta,
		Entities: it.ents, Relations: it.rels,
	})
	return err
}

// ---- documents ----

// Part is one passage of a document as the library cut it.
type Part struct {
	Seq     int
	Heading string
	Text    string
}

// vocabulary is the names in the company's graph, with their kinds, longest first: what a
// question is matched against.
func (b *Base) vocabulary(id string) [][2]string {
	m, err := b.model(id)
	if err != nil {
		return nil
	}
	n := nameModel(m)
	seen := map[string]string{}
	add := func(name, typ string) {
		if len([]rune(name)) >= 2 {
			if _, ok := seen[name]; !ok {
				seen[name] = typ
			}
		}
	}
	for _, p := range m.Plants {
		add(p.Name, TPlant)
		for _, l := range p.Lines {
			add(n.line[p.ID+"/"+l.ID], TLine)
			add(l.Product.Name, TProduct)
			for _, s := range uniq(l.Product.Suppliers) {
				add(s, TSupplier)
			}
			for _, c := range uniq(l.Product.Customers) {
				add(c, TCustomer)
			}
			for _, s := range l.Stations {
				add(n.station[p.ID+"/"+s.ID], TStation)
				add(s.Label, TMachine)
			}
		}
	}
	add(m.Name, TCompany)
	for _, v := range append(b.orderVocabulary(id), b.bomVocabulary(id)...) {
		add(v[0], v[1])
	}
	out := make([][2]string, 0, len(seen))
	for k, v := range seen {
		out = append(out, [2]string{k, v})
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := len([]rune(out[i][0])), len([]rune(out[j][0])); a != b {
			return a > b
		}
		return out[i][0] < out[j][0]
	})
	return out
}

// linkTerms is every way a document can name something in the company's process graph: names,
// station numbers and machine codes, line names, part numbers — the terms a document is linked
// to the process by.
func (b *Base) linkTerms(id string) []term {
	m, err := b.model(id)
	if err != nil {
		return nil
	}
	return terms(m)
}

func docID(doc string, seq int) string { return fmt.Sprintf("doc:%s:%03d", doc, seq) }

// AddDoc keeps a document's passages, each linked to the machines, stations, lines, products,
// suppliers and customers of the process it names.
func (b *Base) AddDoc(ctx context.Context, company, doc, title string, parts []Part) error {
	c, err := b.open(company)
	if err != nil {
		return err
	}
	vocab := b.linkTerms(company)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range parts {
		// a document's first heading is usually its title again
		heading := strings.TrimPrefix(strings.TrimPrefix(p.Heading, title), " › ")
		t := title
		if heading != "" {
			t += " › " + heading
		}
		it := item{id: docID(doc, p.Seq), title: t, text: p.Text, meta: map[string]string{"kind": "doc", "doc": doc, "doc_title": title, "heading": heading, "part": fmt.Sprint(p.Seq)}}
		for _, e := range link(vocab, heading+"\n"+p.Text) {
			it.ent(e.name, e.typ, "")
		}
		if err := save(ctx, c.db, it); err != nil {
			return err
		}
	}
	prune(ctx, c.db, nil)
	return nil
}

// RemoveDoc forgets a document's passages.
func (b *Base) RemoveDoc(ctx context.Context, company, doc string, parts int) {
	c, err := b.open(company)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range parts {
		c.db.DeleteKnowledge(ctx, cortexdb.KnowledgeDeleteRequest{KnowledgeID: docID(doc, i)})
	}
}

// HasDoc reports whether a document's passages are in the base.
func (b *Base) HasDoc(ctx context.Context, company, doc string) bool {
	c, err := b.open(company)
	if err != nil {
		return false
	}
	_, err = c.db.GetKnowledge(ctx, cortexdb.KnowledgeGetRequest{KnowledgeID: docID(doc, 0)})
	return err == nil
}

// ---- asking ----

// Passage is one piece of what the base knows, found for a question.
type Passage struct {
	// From: doc (a document in the library) | process (the company's process) | order (a
	// production order) | check | anomaly | calibration | command | violation (what happened to a
	// machine) | digest (periodic series digest) | cdc (imported external table row)
	From  string `json:"from"`
	Title string `json:"title"`
	// Doc and Part locate a document passage (read_doc reads around it).
	Doc      string   `json:"doc,omitempty"`
	Part     int      `json:"part"`
	Text     string   `json:"text"`
	Entities []string `json:"entities,omitempty"`

	// what happened: the station it happened on, and when (epoch milliseconds)
	station string
	at      int64
}

// Answer is what a search found and how it searched.
type Answer struct {
	Passages []Passage `json:"passages"`
	// Mode is how it searched: lexical, or ppr (a walk from the things the question names)
	Mode     string   `json:"mode"`
	Entities []string `json:"entities,omitempty"`
}

// Search finds the passages that answer query. names are things the question is about, if the
// caller knows them; keywords other words to look for.
func (b *Base) Search(ctx context.Context, company, query string, names, keywords []string, k int) (Answer, error) {
	c, err := b.open(company)
	if err != nil {
		return Answer{}, err
	}
	if k <= 0 {
		k = 6
	}
	// the things the question names, in the company's own words: the walk starts from them
	found := b.Recognize(company, query)
	names = uniq(append(slices.Clone(names), found...))
	// more than asked for, to put the passages about the things named first
	pool := max(k*3, 12)
	// a station is also the machine it is: a card about 中频感应加热炉 answers "IH-101 的始锻温度",
	// and CortexDB keeps a passage the walk reaches only if it shares enough words with the question
	words := uniq(append(append(slices.Clone(keywords), found...), b.machinesOf(ctx, c, found)...))
	req := cortexdb.KnowledgeSearchRequest{
		Query: query, EntityNames: names, Keywords: words, TopK: pool, MaxContextChunks: pool, RetrievalMode: "auto",
		// tag the search with the company so CortexDB v2.183.2 project-aware recall & logs stay scoped
		Project: company,
		// the whole pool, not as much as fits CortexDB's context budget: a long line or document
		// passage would leave out the short ones about what happened that go first here
		MaxContextChars: 1 << 20,
	}
	asked := askedKinds(query)
	if len(found) > 0 {
		// co-occurrence is a statistical guess; the relations written here are facts. What
		// happened to a station is walked to when the question asks about it ("RF-101 的点检"), and
		// otherwise barely: a station with thirty checks and hints would hand them most of what
		// the walk brings it, away from its own passage and the documents about it.
		w := map[string]float64{"co_occurs": 0}
		for kind, rel := range eventRelation {
			w[rel] = 0.2
			if asked[kind] {
				w[rel] = 4
			}
		}
		req.RetrievalMode = "ppr"
		req.PPR = &cortexdb.PPRRetrievalOptions{EdgeTypeWeights: w}
	}
	r, err := c.db.SearchKnowledge(ctx, req)
	if err != nil {
		return Answer{}, err
	}
	meta := map[string]map[string]string{}
	titles := map[string]string{}
	for _, h := range r.Results {
		meta[h.KnowledgeID] = h.Metadata
		titles[h.KnowledgeID] = h.Title
	}
	out := Answer{Passages: []Passage{}, Mode: r.Decision.EffectiveMode, Entities: r.Entities}
	seen := map[string]bool{}
	for _, ch := range r.Chunks {
		if seen[ch.DocumentID] {
			continue
		}
		seen[ch.DocumentID] = true
		p := classifyPassage(ch.DocumentID, titles[ch.DocumentID], ch.Content, meta[ch.DocumentID])
		p.Entities = ch.Entities
		out.Passages = append(out.Passages, p)
	}
	out.Passages = aboutFirst(out.Passages, found, asked)
	if len(out.Passages) > k {
		out.Passages = out.Passages[:k]
	}
	read := slices.Clone(names)
	for _, p := range out.Passages {
		read = append(read, p.Entities...)
	}
	b.observe(company, "search_knowledge", query, read)
	return out, nil
}

// machinesOf is the machines the stations among names are.
func (b *Base) machinesOf(ctx context.Context, c *company, names []string) []string {
	if len(names) == 0 {
		return nil
	}
	r, err := c.db.QueryCypher(ctx, cortexdb.CypherQueryRequest{
		Query:  `MATCH (s:` + TStation + `)-[:` + RIsA + `]->(m:` + TMachine + `) WHERE s.name IN $names RETURN DISTINCT m.name`,
		Params: map[string]any{"names": names}, MaxRows: 50,
	})
	if err != nil {
		b.log.Warn("knowledge cypher", "err", err)
		return nil
	}
	var out []string
	for _, row := range r.Rows {
		if s, _ := row[0].(string); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// aboutFirst puts first what happened to a station the question names of the kinds it asks about
// (its checks, for "RF-101 的点检"), the latest first; then the passages about a thing the
// question names (its name in the title: the station's own passage, the line's, the order's), then
// the orders that name one (a line's or a customer's orders) and what else happened to a station
// it names, keeping the search's order otherwise.
func aboutFirst(ps []Passage, named []string, asked map[string]bool) []Passage {
	if len(named) == 0 {
		return ps
	}
	rank := func(p Passage) int {
		if _, ok := eventRelation[p.From]; ok {
			switch {
			case !slices.Contains(named, p.station):
				return 2
			case asked[p.From]:
				return -1
			}
			return 1
		}
		for _, n := range named {
			if strings.HasPrefix(p.Title, n) || strings.HasSuffix(p.Title, " "+n) || p.Title == n {
				return 0
			}
		}
		if p.From == "order" {
			for _, n := range named {
				if strings.Contains(p.Text, n) {
					return 1
				}
			}
		}
		return 2
	}
	out := slices.Clone(ps)
	slices.SortStableFunc(out, func(a, b Passage) int {
		ra, rb := rank(a), rank(b)
		if ra != rb || ra != -1 {
			return ra - rb
		}
		return cmp.Compare(b.at, a.at)
	})
	return out
}

// orderNo is how an order number looks in a question: letters, a dash, letters and digits.
var orderNo = regexp.MustCompile(`[A-Za-z]{1,6}-[A-Za-z0-9][A-Za-z0-9-]*`)

// Recognize is the things in the company's graph a question names: whole names (the longest
// first, each part of the question used once), a product, customer or supplier by the end of its
// name ("法兰" for 风电法兰), station and part numbers however they are written, and order
// numbers.
func (b *Base) Recognize(company, query string) []string {
	var out []string
	rest := query
	vocab := b.vocabulary(company)
	for _, v := range vocab {
		if strings.Contains(rest, v[0]) {
			out = append(out, v[0])
			rest = strings.ReplaceAll(rest, v[0], " ")
		}
	}
	for _, v := range vocab {
		if v[1] != TProduct && v[1] != TCustomer && v[1] != TSupplier || slices.Contains(out, v[0]) {
			continue
		}
		r := []rune(v[0])
		for n := min(4, len(r)-1); n >= 2; n-- {
			if tail := string(r[len(r)-n:]); readable(tail) && strings.Contains(rest, tail) {
				out = append(out, v[0])
				break
			}
		}
	}
	// station and part numbers however they are written: "ih101" is IH-101
	key := norm(rest)
	for _, t := range b.linkTerms(company) {
		if t.id && !slices.Contains(out, t.name) && wholeIn(key, t.key) {
			out = append(out, t.name)
		}
	}
	orders := b.orderState(company).Items
	for _, no := range orderNo.FindAllString(query, -1) {
		if _, ok := orders[no]; ok && !slices.Contains(out, no) {
			out = append(out, no)
		}
	}
	return out
}

// ---- the graph ----

// Link is one relation of a thing in the graph.
type Link struct {
	Type string `json:"type"`
	// Out: the thing is the subject ("IH-101 feeds HP-101" is out from IH-101)
	Out   bool   `json:"out"`
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Title string `json:"title,omitempty"`
}

// Entity is one thing in the graph with everything it is related to.
type Entity struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Links []Link `json:"links"`
	// Mentions are the passages that name it.
	Mentions []string `json:"mentions"`
	// Detail is what happened, for a check, an anomaly, a calibration or a command.
	Detail []Fact `json:"detail,omitempty"`
}

var kinds = []string{TCompany, TPlant, TArea, TLine, TStation, TMachine, TProduct, TSupplier, TCustomer, TOrder, TComponent, TCheck, TAnomaly, TCalibration, TCommand, TViolation}

// Lookup is the thing called name (of kind, if given) and its relations. What happened to a
// station comes after the rest, each kind the latest first, with what it was in a line (Title).
func (b *Base) Lookup(ctx context.Context, company, name string) (*Entity, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	q := func(cy string) [][]any {
		r, err := c.db.QueryCypher(ctx, cortexdb.CypherQueryRequest{Query: cy, Params: map[string]any{"name": name}, MaxRows: 400})
		if err != nil {
			b.log.Warn("knowledge cypher", "err", err)
			return nil
		}
		return r.Rows
	}
	e := &Entity{Name: name, Links: []Link{}, Mentions: []string{}}
	for _, row := range q(`MATCH (n {name: $name}) RETURN labels(n), n.detail`) {
		for _, l := range row[0].([]any) {
			if s, _ := l.(string); slices.Contains(kinds, s) {
				e.Kind = s
			}
		}
		if d, _ := row[1].(string); d != "" {
			json.Unmarshal([]byte(d), &e.Detail)
		}
	}
	if e.Kind == "" {
		return nil, nil
	}
	add := func(rows [][]any, out bool) {
		for _, row := range rows {
			typ, _ := row[0].(string)
			other, _ := row[2].(string)
			var kind string
			for _, l := range asList(row[1]) {
				if slices.Contains(kinds, l) {
					kind = l
				}
			}
			if typ == "mentions" || kind == "" {
				if typ == "mentions" && !out && other != "" && !slices.Contains(e.Mentions, other) {
					e.Mentions = append(e.Mentions, other)
				}
				continue
			}
			l := Link{Type: typ, Out: out, Name: other, Kind: kind}
			if _, ok := eventRelation[kind]; ok {
				l.Title, _ = row[3].(string)
			}
			e.Links = append(e.Links, l)
		}
	}
	add(q(`MATCH (n {name: $name})-[r]->(m) RETURN type(r), labels(m), m.name, m.description`), true)
	add(q(`MATCH (m)-[r]->(n {name: $name}) RETURN type(r), labels(m), m.name, m.description`), false)
	// the names of what happened end in when (01-02 15:04)
	event := func(l Link) bool { _, ok := eventRelation[l.Kind]; return ok }
	slices.SortStableFunc(e.Links, func(a, b Link) int {
		switch ea, eb := event(a), event(b); {
		case !ea && !eb:
			return 0
		case ea != eb:
			if ea {
				return 1
			}
			return -1
		case a.Kind != b.Kind:
			return strings.Compare(a.Kind, b.Kind)
		}
		return strings.Compare(b.Name, a.Name)
	})
	b.observe(company, "lookup_entity", name, []string{name})
	return e, nil
}

func anyList(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}

func asList(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// Find lists the things whose name contains q (all of kind, if given), up to limit.
func (b *Base) Find(ctx context.Context, company, q, kind string, limit int) ([]Link, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	label := ""
	if slices.Contains(kinds, kind) {
		label = ":" + kind
	}
	r, err := c.db.QueryCypher(ctx, cortexdb.CypherQueryRequest{
		Query:  fmt.Sprintf(`MATCH (n%s) WHERE n.name CONTAINS $q RETURN n.name, labels(n) LIMIT %d`, label, limit*3),
		Params: map[string]any{"q": q}, MaxRows: limit * 3,
	})
	if err != nil {
		return nil, err
	}
	out := []Link{}
	for _, row := range r.Rows {
		name, _ := row[0].(string)
		for _, l := range asList(row[1]) {
			if slices.Contains(kinds, l) && len(out) < limit {
				out = append(out, Link{Name: name, Kind: l})
			}
		}
	}
	return out, nil
}

// Mentioning is the passages that name the thing called name: documents' first, then the
// process's, then orders', up to limit; total is how many there are.
func (b *Base) Mentioning(ctx context.Context, company, name string, limit int) (ps []Passage, total int, err error) {
	c, err := b.open(company)
	if err != nil {
		return nil, 0, err
	}
	r, err := c.db.QueryCypher(ctx, cortexdb.CypherQueryRequest{
		Query:  `MATCH (m:chunk)-[:mentions]->(n {name: $name}) RETURN m.document_id, m.title, m.content`,
		Params: map[string]any{"name": name}, MaxRows: 2000,
	})
	if err != nil {
		return nil, 0, err
	}
	ps = []Passage{}
	seen := map[string]bool{}
	for _, row := range r.Rows {
		id, _ := row[0].(string)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		title, _ := row[1].(string)
		ps = append(ps, classifyPassage(id, title, fmt.Sprint(row[2]), nil))
	}
	fromOrder := func(f string) int {
		switch f {
		case "doc":
			return 0
		case "process":
			return 1
		case "order":
			return 2
		case "digest":
			return 3
		case "cdc":
			return 4
		default:
			return 5
		}
	}
	slices.SortStableFunc(ps, func(a, b Passage) int {
		if d := fromOrder(a.From) - fromOrder(b.From); d != 0 {
			return d
		}
		if a.Doc != b.Doc {
			return strings.Compare(a.Doc, b.Doc)
		}
		return a.Part - b.Part
	})
	total = len(ps)
	if limit > 0 && len(ps) > limit {
		ps = ps[:limit]
	}
	return ps, total, nil
}

var cdcTablePrefix = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.-]*):\s`)

// classifyPassage derives Passage.From and a readable Title from a knowledge item's ID, stored
// title, content, and metadata. Known SmartFactory prefixes/kinds keep their exact categories;
// series digests map to "digest" and external CDC rows map to "cdc".
func classifyPassage(id, title, text string, m map[string]string) Passage {
	p := Passage{From: "process", Title: strings.TrimSpace(title), Text: text}
	kind := m["kind"]
	switch {
	case kind == "order" || strings.HasPrefix(id, "order:"):
		p.From = "order"
	case eventRelation[kind] != "":
		p.From, p.station = kind, m["station"]
		fmt.Sscan(m["at"], &p.at)
	case strings.HasPrefix(id, "event:check:") || strings.HasPrefix(id, "event:checks:") || strings.HasPrefix(id, "check:"):
		p.From = TCheck
	case strings.HasPrefix(id, "event:anomaly:") || strings.HasPrefix(id, "anomaly:"):
		p.From = TAnomaly
	case strings.HasPrefix(id, "event:calib:") || strings.HasPrefix(id, "calibration:"):
		p.From = TCalibration
	case strings.HasPrefix(id, "event:command:") || strings.HasPrefix(id, "command:"):
		p.From = TCommand
	case strings.HasPrefix(id, "event:violation:") || strings.HasPrefix(id, "violation:"):
		p.From = TViolation
	case kind == "doc" || strings.HasPrefix(id, "doc:"):
		p.From = "doc"
		p.Doc = m["doc"]
		fmt.Sscan(m["part"], &p.Part)
		if p.Doc == "" {
			if i := strings.LastIndexByte(id, ':'); i > len("doc:") {
				p.Doc = id[len("doc:"):i]
				fmt.Sscan(id[i+1:], &p.Part)
			}
		}
	case strings.HasPrefix(id, "series_digest:") || kind == "digest":
		p.From = "digest"
		if p.Title == "" {
			p.Title = "时序运行汇总"
		}
	case kind == "process" || kind == "bom" || strings.HasPrefix(id, "proc:") || strings.HasPrefix(id, "bom:"):
		p.From = "process"
	default:
		p.From = "cdc"
		if p.Title == "" {
			p.Title = cdcTitle(id, text, m)
		}
	}
	return p
}

func cdcTitle(id, text string, m map[string]string) string {
	tbl := strings.TrimSpace(m["_table"])
	if tbl == "" {
		if sub := cdcTablePrefix.FindStringSubmatch(strings.TrimSpace(text)); len(sub) == 2 {
			tbl = sub[1]
		}
	}
	id = strings.TrimSpace(id)
	switch {
	case tbl != "" && id != "":
		if strings.HasPrefix(id, tbl+":") {
			return tbl + " · " + strings.TrimPrefix(id, tbl+":")
		}
		return tbl + " · " + id
	case id != "":
		return id
	case tbl != "":
		return tbl
	default:
		return "外部数据"
	}
}

// Stats counts the things and relations in a company's graph, and its passages.
type Stats struct {
	Kinds     map[string]int `json:"kinds"`
	Relations map[string]int `json:"relations"`
	Docs      int            `json:"docs"`
	Process   int            `json:"process"`
	// Orders are the production orders kept, one passage each.
	Orders int `json:"orders"`
	// Events are what recently happened to the machines (checks, hints, calibrations, AI
	// commands), one passage each.
	Events int `json:"events"`
	// BOMs are the part numbers with a BOM in effect, one passage each.
	BOMs int `json:"boms"`
}

func (b *Base) Stats(ctx context.Context, company string) (Stats, error) {
	c, err := b.open(company)
	if err != nil {
		return Stats{}, err
	}
	st := Stats{Kinds: map[string]int{}, Relations: map[string]int{}}
	s, err := c.db.GraphSchema(ctx, cortexdb.GraphSchemaRequest{})
	if err != nil {
		return st, err
	}
	for _, t := range s.NodeTypes {
		if slices.Contains(kinds, t.NodeType) {
			st.Kinds[t.NodeType] = t.Count
		}
		if t.NodeType == "chunk" {
			st.Docs = t.Count
		}
	}
	for _, t := range s.EdgeTypes {
		if slices.Contains(relations, t.EdgeType) || t.EdgeType == "mentions" {
			st.Relations[t.EdgeType] = t.Count
		}
	}
	var ps processState
	if raw, err := os.ReadFile(b.statePath(company)); err == nil {
		json.Unmarshal(raw, &ps)
	}
	st.Process = len(ps.IDs)
	st.Orders = len(b.orderState(company).Items)
	st.Events = len(b.eventState(company).Items)
	st.BOMs = len(b.bomState(company).Items)
	st.Docs -= st.Process + st.Orders + st.Events + st.BOMs
	return st, nil
}

// Cypher runs a read-only query over the company's graph.
func (b *Base) Cypher(ctx context.Context, company, query string) (*cortexdb.CypherQueryResponse, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	return c.db.QueryCypher(ctx, cortexdb.CypherQueryRequest{Query: query, MaxRows: 200, TimeoutMS: 5000})
}

// Graph is a company's process graph whole, for drawing: every thing with how many passages
// name it, and every relation between them.
type Graph struct {
	Nodes []GraphNode `json:"nodes"`
	Edges []GraphEdge `json:"edges"`
}

type GraphNode struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Mentions is how many passages (documents and process) name it.
	Mentions int `json:"mentions"`
}

type GraphEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Type string `json:"type"`
}

func (b *Base) Graph(ctx context.Context, company string) (Graph, error) {
	c, err := b.open(company)
	if err != nil {
		return Graph{}, err
	}
	g := Graph{Nodes: []GraphNode{}, Edges: []GraphEdge{}}
	index := map[string]int{}
	for _, k := range kinds {
		r, err := c.db.QueryCypher(ctx, cortexdb.CypherQueryRequest{Query: fmt.Sprintf(`MATCH (n:%s) OPTIONAL MATCH (m)-[:mentions]-(n) RETURN n.name, count(m)`, k), MaxRows: 5000})
		if err != nil {
			return g, err
		}
		for _, row := range r.Rows {
			name, _ := row[0].(string)
			if _, dup := index[name]; dup || name == "" {
				continue
			}
			n := 0
			switch v := row[1].(type) {
			case float64:
				n = int(v)
			case int64:
				n = int(v)
			case int:
				n = v
			}
			index[name] = len(g.Nodes)
			g.Nodes = append(g.Nodes, GraphNode{Name: name, Kind: k, Mentions: n})
		}
	}
	r, err := c.db.QueryCypher(ctx, cortexdb.CypherQueryRequest{
		Query:   `MATCH (a)-[r]->(b) WHERE type(r) IN $types RETURN a.name, type(r), b.name`,
		Params:  map[string]any{"types": anyList(relations)},
		MaxRows: 10000,
	})
	if err != nil {
		return g, err
	}
	for _, row := range r.Rows {
		from, _ := row[0].(string)
		typ, _ := row[1].(string)
		to, _ := row[2].(string)
		if _, ok := index[from]; !ok {
			continue
		}
		if _, ok := index[to]; !ok {
			continue
		}
		g.Edges = append(g.Edges, GraphEdge{From: from, To: to, Type: typ})
	}
	return g, nil
}

// Part of a graph: Around keeps what is within hops relations of center (either way), nearest
// first, or, with center "", every thing; with kinds, only things of those kinds (the walk goes
// through them only; the center is kept whatever it is). At most limit things and edges
// relations among them; more says how many of each were left out.
func (g Graph) Around(center string, hops int, kinds []string, limit, edges int) (sub Graph, moreNodes, moreEdges int) {
	keep := func(n GraphNode) bool { return len(kinds) == 0 || slices.Contains(kinds, n.Kind) || n.Name == center }
	byName := map[string]GraphNode{}
	for _, n := range g.Nodes {
		byName[n.Name] = n
	}
	sub = Graph{Nodes: []GraphNode{}, Edges: []GraphEdge{}}
	in := map[string]bool{}
	var found []GraphNode
	if center == "" {
		for _, n := range g.Nodes {
			if keep(n) {
				found = append(found, n)
			}
		}
	} else if c, ok := byName[center]; ok {
		next := map[string][]string{}
		for _, e := range g.Edges {
			next[e.From] = append(next[e.From], e.To)
			next[e.To] = append(next[e.To], e.From)
		}
		found = []GraphNode{c}
		in[center] = true
		ring := []string{center}
		for range hops {
			var out []string
			for _, name := range ring {
				for _, o := range next[name] {
					if n, ok := byName[o]; ok && !in[o] && keep(n) {
						in[o] = true
						found = append(found, n)
						out = append(out, o)
					}
				}
			}
			ring = out
		}
		clear(in)
	}
	for i, n := range found {
		if i >= limit {
			moreNodes = len(found) - limit
			break
		}
		in[n.Name] = true
		sub.Nodes = append(sub.Nodes, n)
	}
	for _, e := range g.Edges {
		if in[e.From] && in[e.To] {
			if len(sub.Edges) >= edges {
				moreEdges++
				continue
			}
			sub.Edges = append(sub.Edges, e)
		}
	}
	return sub, moreNodes, moreEdges
}

// Forget makes the next SyncProcess write the company's process, and load its ontology, even if
// neither has changed.
func (b *Base) Forget(id string) {
	if engine.ValidID.MatchString(id) {
		os.Remove(b.statePath(id))
	}
	b.ForgetOntology(id)
}
