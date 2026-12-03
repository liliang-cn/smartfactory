package stores

import (
	"embed"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Bundle is a company's stores as a file: its categories, its items with their stock, every BOM
// revision with the changes between them, and what is on order. It is what a demo company starts
// with (seed/<company>.json) and what an administrator exports and imports.
type Bundle struct {
	Categories []Category       `json:"categories"`
	Items      []BundleItem     `json:"items"`
	BOMs       []BOM            `json:"boms,omitempty"`
	ECOs       []ECO            `json:"ecos,omitempty"`
	Purchases  []BundlePurchase `json:"purchases,omitempty"`
}

// BundleItem is an item and its stock.
type BundleItem struct {
	Item
	Stock float64 `json:"stock"`
}

// BundlePurchase is a purchase line, its expected arrival as hours after the import (so a seed's
// deliveries are always still to come).
type BundlePurchase struct {
	Purchase
	ExpectedIn float64 `json:"expectedIn"`
}

// Export is a company's stores as a bundle.
func (s *Service) Export(company string) (*Bundle, error) {
	b := &Bundle{}
	var err error
	if b.Categories, err = s.Cats(company); err != nil {
		return nil, err
	}
	items, err := s.Items(company, "")
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		stock := it.Stock
		it.Stock, it.Low = 0, false
		b.Items = append(b.Items, BundleItem{Item: it, Stock: stock})
	}
	if b.BOMs, err = s.boms(company); err != nil {
		return nil, err
	}
	if b.ECOs, err = s.ECOs(company, "", 10000); err != nil {
		return nil, err
	}
	ps, err := s.purchases(company)
	if err != nil {
		return nil, err
	}
	now := s.Now()
	for _, p := range ps {
		if p.Status != "open" {
			continue
		}
		b.Purchases = append(b.Purchases, BundlePurchase{Purchase: p, ExpectedIn: p.Expected.Sub(now).Hours()})
	}
	return b, nil
}

// Import writes a bundle into a company: its categories and items (an item's stock booked as a
// count), its BOMs and changes as they are, its purchase lines. What has the same key, id or code
// is replaced.
func (s *Service) Import(company, who string, b Bundle) error {
	for _, c := range b.Categories {
		if _, err := s.SaveCat(company, c); err != nil {
			return fmt.Errorf("分类「%s」：%w", c.Label, err)
		}
	}
	existing, err := s.Items(company, "")
	if err != nil {
		return err
	}
	for _, bi := range b.Items {
		it := bi.Item
		it.ID = ""
		for _, o := range existing {
			if o.Code == it.Code {
				it.ID = o.ID
			}
		}
		if it.ID == "" {
			// keep the bundle's id when it is free, so BOMs and purchases that name it still do
			if bi.ID != "" {
				if _, err := s.Item(company, bi.ID); err == ErrNotFound {
					it.ID = bi.ID
					it.Updated = s.Now()
					if err := s.putJSON("items", company, it.ID, it); err != nil {
						return err
					}
				}
			}
		}
		saved, err := s.SaveItem(company, it)
		if err != nil {
			return fmt.Errorf("物料「%s」：%w", it.Name, err)
		}
		if bi.Stock != saved.Stock {
			if _, _, err := s.Record(company, who, MoveInput{Item: saved.ID, Kind: Count, Qty: bi.Stock, Ref: "导入"}); err != nil {
				return fmt.Errorf("物料「%s」的库存：%w", it.Name, err)
			}
		}
	}
	for _, bom := range b.BOMs {
		if err := s.putBOM(company, bom); err != nil {
			return err
		}
	}
	for _, e := range b.ECOs {
		raw, err := jsonOf(e)
		if err != nil {
			return err
		}
		if _, err := s.db.Exec(`INSERT INTO ecos (company, id, part, at, json) VALUES (?,?,?,?,?) ON CONFLICT (company, id) DO UPDATE SET json = excluded.json`,
			company, e.ID, strings.ToUpper(e.Part), ms(e.At), raw); err != nil {
			return err
		}
	}
	now := s.Now()
	for _, bp := range b.Purchases {
		p := bp.Purchase
		p.Expected = now.Add(time.Duration(bp.ExpectedIn * float64(time.Hour)))
		if p.Created.IsZero() || p.Created.After(now) {
			p.Created = now
		}
		if err := s.putPurchase(company, p); err != nil {
			return err
		}
	}
	if s.BOMChanged != nil && len(b.BOMs) > 0 {
		s.BOMChanged(company)
	}
	return nil
}

//go:embed seed/*.json
var seeds embed.FS

// Seed gives a built-in demo company the stores its seed file holds, the first time only.
func (s *Service) Seed(company string) error {
	raw, err := seeds.ReadFile("seed/" + strings.ReplaceAll(company, "/", "") + ".json")
	if err != nil {
		return nil
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM seeded WHERE company IN (?, ?)`, company, company+"/bom").Scan(&n)
	if n > 0 {
		return nil
	}
	var b Bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return fmt.Errorf("seed/%s.json: %w", company, err)
	}
	// once: a seed that fails half way is not tried again on top of what it wrote
	if _, err := s.db.Exec(`INSERT INTO seeded (company) VALUES (?)`, company); err != nil {
		return err
	}
	return s.Import(company, "", b)
}
