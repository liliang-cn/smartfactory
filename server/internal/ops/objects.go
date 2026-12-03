package ops

import (
	"context"
	"errors"
	"slices"

	"smartfactory/internal/auth"
	"smartfactory/internal/objects"
)

// What a company keeps records of, as its administrators define it: members read the records,
// operators write them, administrators define the types.

func (o *Ops) objects(who auth.Who, company string, need auth.Role) error {
	if o.Objects == nil {
		return fail(503, "这台服务器不保存记录（没有数据目录）")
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

func objectsError(err error) error {
	var p *objects.Problems
	var u *objects.InUse
	switch {
	case errors.As(err, &p):
		return &Error{Code: 422, Msg: p.Error(), Problems: p.List}
	case errors.As(err, &u):
		return &Error{Code: 409, Msg: u.What}
	case errors.Is(err, objects.ErrNotFound):
		return &Error{Code: 404, Msg: "没有这一项"}
	}
	return err
}

func (o *Ops) ObjectTypes(who auth.Who, company string) ([]objects.Type, error) {
	if err := o.objects(who, company, auth.Member); err != nil {
		return nil, err
	}
	v, err := o.Objects.Types(company)
	return v, objectsError(err)
}

func (o *Ops) ObjectType(who auth.Who, company, id string) (*objects.Type, error) {
	if err := o.objects(who, company, auth.Member); err != nil {
		return nil, err
	}
	v, err := o.Objects.Type(company, id)
	return v, objectsError(err)
}

func (o *Ops) SaveObjectType(who auth.Who, via, company string, t objects.Type) (*objects.Type, error) {
	if err := o.objects(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Objects.SaveType(company, t)
	o.Audit.Record(who, via, company, "objects.type", t.ID, t.Name, err)
	return v, objectsError(err)
}

func (o *Ops) DeleteObjectType(who auth.Who, via, company, id string, force bool) error {
	if err := o.objects(who, company, auth.Admin); err != nil {
		return err
	}
	err := o.Objects.DeleteType(company, id, force)
	o.Audit.Record(who, via, company, "objects.type.delete", id, "", err)
	return objectsError(err)
}

func (o *Ops) ObjectRecords(who auth.Who, company, typ string, q objects.Query) (*objects.Page, error) {
	if err := o.objects(who, company, auth.Member); err != nil {
		return nil, err
	}
	v, err := o.Objects.Records(company, typ, q)
	return v, objectsError(err)
}

func (o *Ops) ObjectRecord(who auth.Who, company, typ, id string) (*objects.Record, error) {
	if err := o.objects(who, company, auth.Member); err != nil {
		return nil, err
	}
	v, err := o.Objects.Record(company, typ, id)
	return v, objectsError(err)
}

func (o *Ops) CreateObject(who auth.Who, via, company, typ string, r objects.Record) (*objects.Record, error) {
	if err := o.objects(who, company, auth.Operator); err != nil {
		return nil, err
	}
	v, err := o.Objects.Create(company, typ, who.Name, r)
	id := r.ID
	if v != nil {
		id = v.ID
	}
	o.Audit.Record(who, via, company, "objects.create", typ+"/"+id, titleOf(v), err)
	return v, objectsError(err)
}

func (o *Ops) UpdateObject(who auth.Who, via, company, typ, id string, data map[string]any) (*objects.Record, error) {
	if err := o.objects(who, company, auth.Operator); err != nil {
		return nil, err
	}
	v, err := o.Objects.Update(company, typ, id, who.Name, data)
	o.Audit.Record(who, via, company, "objects.update", typ+"/"+id, titleOf(v), err)
	return v, objectsError(err)
}

func (o *Ops) DeleteObject(who auth.Who, via, company, typ, id string) error {
	if err := o.objects(who, company, auth.Operator); err != nil {
		return err
	}
	err := o.Objects.Delete(company, typ, id)
	o.Audit.Record(who, via, company, "objects.delete", typ+"/"+id, "", err)
	return objectsError(err)
}

func (o *Ops) ExportObjects(who auth.Who, company string) (*objects.Bundle, error) {
	if err := o.objects(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Objects.Export(company)
	return v, objectsError(err)
}

func (o *Ops) ImportObjects(who auth.Who, via, company string, b objects.Bundle) error {
	if err := o.objects(who, company, auth.Admin); err != nil {
		return err
	}
	err := o.Objects.Import(company, who.Name, b)
	o.Audit.Record(who, via, company, "objects.import", "", "", err)
	if err != nil {
		return &Error{Code: 422, Msg: err.Error()}
	}
	return nil
}

func titleOf(r *objects.Record) string {
	if r == nil {
		return ""
	}
	return r.Title
}

type companyIn struct {
	Company string `json:"company" jsonschema:"company id"`
}

type typeIn struct {
	Company string `json:"company" jsonschema:"company id"`
	Type    string `json:"type" jsonschema:"type id"`
}

type typeSaveIn struct {
	Company string       `json:"company" jsonschema:"company id"`
	Type    objects.Type `json:"type" jsonschema:"the whole type: id, name, fields (key, label, kind: text|longtext|number|integer|bool|date|datetime|select|ref, options for select, to for ref, unit, required), title"`
}

type typeDeleteIn struct {
	Company string `json:"company" jsonschema:"company id"`
	Type    string `json:"type" jsonschema:"type id"`
	Force   bool   `json:"force,omitempty" jsonschema:"also delete its records"`
}

type recordsIn struct {
	Company string `json:"company" jsonschema:"company id"`
	Type    string `json:"type" jsonschema:"type id"`
	Q       string `json:"q,omitempty" jsonschema:"text any field contains"`
	Field   string `json:"field,omitempty" jsonschema:"a field key, with value: records whose field equals it"`
	Value   string `json:"value,omitempty"`
	Limit   int    `json:"limit,omitempty" jsonschema:"at most this many (default 100, max 500)"`
	Offset  int    `json:"offset,omitempty"`
}

type recordIn struct {
	Company string `json:"company" jsonschema:"company id"`
	Type    string `json:"type" jsonschema:"type id"`
	ID      string `json:"id" jsonschema:"record id"`
}

type recordCreateIn struct {
	Company string         `json:"company" jsonschema:"company id"`
	Type    string         `json:"type" jsonschema:"type id"`
	ID      string         `json:"id,omitempty" jsonschema:"record id (made up when left out)"`
	Data    map[string]any `json:"data" jsonschema:"values by field key"`
}

type recordUpdateIn struct {
	Company string         `json:"company" jsonschema:"company id"`
	Type    string         `json:"type" jsonschema:"type id"`
	ID      string         `json:"id" jsonschema:"record id"`
	Data    map[string]any `json:"data" jsonschema:"the values to change by field key; null clears one; the others stay"`
}

func (o *Ops) objectOps() []Op {
	const g = "objects"
	return []Op{
		defOp(g, "object_types", "一家公司自己定义的记录类型（模具、研发项目、供应商……），每个类型的字段和记录数。", false,
			func(_ context.Context, who auth.Who, _ string, in companyIn) (any, error) {
				return o.ObjectTypes(who, in.Company)
			}),
		defOp(g, "object_type", "一个记录类型的定义：字段、字段类型、选项。", false,
			func(_ context.Context, who auth.Who, _ string, in typeIn) (any, error) {
				return o.ObjectType(who, in.Company, in.Type)
			}),
		defOp(g, "object_type_save", "新建或修改一个记录类型（整个类型一起给：编号、名称、字段）。", true,
			func(_ context.Context, who auth.Who, via string, in typeSaveIn) (any, error) {
				return o.SaveObjectType(who, via, in.Company, in.Type)
			}),
		defOp(g, "object_type_delete", "删掉一个记录类型；有记录的要 force 才连记录一起删。", true,
			func(_ context.Context, who auth.Who, via string, in typeDeleteIn) (any, error) {
				return map[string]bool{"deleted": true}, o.DeleteObjectType(who, via, in.Company, in.Type, in.Force)
			}),
		defOp(g, "object_records", "一个类型的记录，最近改过的在前；q 按任意字段的文字找，field+value 按某个字段的值找。", false,
			func(_ context.Context, who auth.Who, _ string, in recordsIn) (any, error) {
				return o.ObjectRecords(who, in.Company, in.Type, objects.Query{Q: in.Q, Field: in.Field, Value: in.Value, Limit: in.Limit, Offset: in.Offset})
			}),
		defOp(g, "object_record", "一条记录。", false,
			func(_ context.Context, who auth.Who, _ string, in recordIn) (any, error) {
				return o.ObjectRecord(who, in.Company, in.Type, in.ID)
			}),
		defOp(g, "object_create", "新建一条记录，值按字段编号给。", true,
			func(_ context.Context, who auth.Who, via string, in recordCreateIn) (any, error) {
				return o.CreateObject(who, via, in.Company, in.Type, objects.Record{ID: in.ID, Data: in.Data})
			}),
		defOp(g, "object_update", "改一条记录：给的字段换成新值，null 清空，没给的不变。", true,
			func(_ context.Context, who auth.Who, via string, in recordUpdateIn) (any, error) {
				return o.UpdateObject(who, via, in.Company, in.Type, in.ID, in.Data)
			}),
		defOp(g, "object_delete", "删掉一条记录（别的记录还指向它就删不了）。", true,
			func(_ context.Context, who auth.Who, via string, in recordIn) (any, error) {
				return map[string]bool{"deleted": true}, o.DeleteObject(who, via, in.Company, in.Type, in.ID)
			}),
	}
}
