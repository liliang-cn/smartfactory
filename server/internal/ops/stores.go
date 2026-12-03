package ops

import (
	"errors"
	"slices"

	"smartfactory/internal/auth"
	"smartfactory/internal/stores"
)

// A company's stores: members read them, operators (storekeepers, buyers) record what happens.

func (o *Ops) stores(who auth.Who, company string, need auth.Role) error {
	if o.Stores == nil {
		return fail(503, "这台服务器不保存库房记录（没有数据目录）")
	}
	if !slices.Contains(o.Engine.CompanyIDs(), company) {
		return fail(404, "没有公司 %s", company)
	}
	if !who.Can(company, need) {
		if who.Key == "" {
			return fail(401, "用令牌登录")
		}
		return fail(403, "要公司 %s %s以上的令牌", company, need.Label())
	}
	return nil
}

func storesError(err error) error {
	var p *stores.Problems
	switch {
	case errors.As(err, &p):
		return &Error{Code: 422, Msg: p.Error(), Problems: p.List}
	case errors.Is(err, stores.ErrNotFound):
		return &Error{Code: 404, Msg: "没有这一项"}
	}
	return err
}

// StoresOverview is a company's categories and items, its heats, and whether the caller may record.
type StoresOverview struct {
	Categories []stores.Category `json:"categories"`
	Items      []stores.Item     `json:"items"`
	Moves      []stores.Move     `json:"moves"`
	Operator   bool              `json:"operator"`
}

func (o *Ops) StoresOverview(who auth.Who, company string) (*StoresOverview, error) {
	if err := o.stores(who, company, auth.Member); err != nil {
		return nil, err
	}
	out := &StoresOverview{Operator: who.Can(company, auth.Operator)}
	var err error
	if out.Categories, err = o.Stores.Cats(company); err != nil {
		return nil, err
	}
	if out.Items, err = o.Stores.Items(company, ""); err != nil {
		return nil, err
	}
	if out.Moves, err = o.Stores.Moves(company, "", "", 30); err != nil {
		return nil, err
	}
	return out, nil
}

func (o *Ops) SaveStoreCategory(who auth.Who, via, company string, c stores.Category) (*stores.Category, error) {
	if err := o.stores(who, company, auth.Operator); err != nil {
		return nil, err
	}
	v, err := o.Stores.SaveCat(company, c)
	o.Audit.Record(who, via, company, "stores.category", c.Key, c.Label, err)
	return v, storesError(err)
}

func (o *Ops) SaveStoreItem(who auth.Who, via, company string, it stores.Item) (*stores.Item, error) {
	if err := o.stores(who, company, auth.Operator); err != nil {
		return nil, err
	}
	v, err := o.Stores.SaveItem(company, it)
	o.Audit.Record(who, via, company, "stores.item", it.Code, it.Name, err)
	return v, storesError(err)
}

func (o *Ops) RecordMove(who auth.Who, via, company string, in stores.MoveInput) (*stores.Move, error) {
	if err := o.stores(who, company, auth.Operator); err != nil {
		return nil, err
	}
	m, it, err := o.Stores.Record(company, who.Name, in)
	name := in.Item
	if it != nil {
		name = it.Label()
	}
	o.Audit.Record(who, via, company, "stores."+in.Kind, in.Item, name, err)
	return m, storesError(err)
}

func (o *Ops) StoreMoves(who auth.Who, company, item, lot string, limit int) ([]stores.Move, error) {
	if err := o.stores(who, company, auth.Member); err != nil {
		return nil, err
	}
	v, err := o.Stores.Moves(company, item, lot, limit)
	return v, storesError(err)
}

// Purchases are the purchase lines of a company's stores: what is on order and when it is expected.
func (o *Ops) Purchases(who auth.Who, company, status string) ([]stores.Purchase, error) {
	if err := o.stores(who, company, auth.Member); err != nil {
		return nil, err
	}
	v, err := o.Stores.Purchases(company, status)
	return v, storesError(err)
}

func (o *Ops) SavePurchase(who auth.Who, via, company string, p stores.Purchase) (*stores.Purchase, error) {
	if err := o.stores(who, company, auth.Operator); err != nil {
		return nil, err
	}
	v, err := o.Stores.SavePurchase(company, who.Name, p)
	o.Audit.Record(who, via, company, "stores.purchase", p.Ref, p.Item, err)
	return v, storesError(err)
}

func (o *Ops) CancelPurchase(who auth.Who, via, company, id string) (*stores.Purchase, error) {
	if err := o.stores(who, company, auth.Operator); err != nil {
		return nil, err
	}
	v, err := o.Stores.CancelPurchase(company, id)
	o.Audit.Record(who, via, company, "stores.purchase.cancel", id, "", err)
	return v, storesError(err)
}

// ReceivedPurchase is a purchase line after goods came in against it.
type ReceivedPurchase struct {
	Move     *stores.Move     `json:"move"`
	Purchase *stores.Purchase `json:"purchase"`
}

func (o *Ops) ReceivePurchase(who auth.Who, via, company, id string, in stores.MoveInput) (*ReceivedPurchase, error) {
	if err := o.stores(who, company, auth.Operator); err != nil {
		return nil, err
	}
	m, p, err := o.Stores.ReceivePurchase(company, who.Name, id, in)
	o.Audit.Record(who, via, company, "stores.purchase.receive", id, "", err)
	if err != nil {
		return nil, storesError(err)
	}
	return &ReceivedPurchase{Move: m, Purchase: p}, nil
}

func (o *Ops) ExportStores(who auth.Who, company string) (*stores.Bundle, error) {
	if err := o.stores(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Stores.Export(company)
	return v, storesError(err)
}

func (o *Ops) ImportStores(who auth.Who, via, company string, b stores.Bundle) (map[string]bool, error) {
	if err := o.stores(who, company, auth.Admin); err != nil {
		return nil, err
	}
	err := o.Stores.Import(company, who.Name, b)
	o.Audit.Record(who, via, company, "stores.import", "", "", err)
	if err != nil {
		return nil, &Error{Code: 422, Msg: err.Error()}
	}
	return map[string]bool{"ok": true}, nil
}
