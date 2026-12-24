package ops

import (
	"context"
	"errors"
	"slices"

	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"

	"smartfactory/internal/auth"
	"smartfactory/internal/mcptools"
	"smartfactory/internal/pipelines"
)

func (o *Ops) pipe(who auth.Who, company string, need auth.Role) error {
	if o.Pipelines == nil {
		return fail(503, "这台服务器没有启用数据管道（没有数据目录）")
	}
	if !slices.Contains(o.Engine.CompanyIDs(), company) {
		return fail(404, "没有公司 %s", company)
	}
	if !who.Can(company, need) {
		if who.Key == "" {
			return fail(401, "要先登录")
		}
		return fail(403, "要公司 %s %s以上的令牌", company, need.Label())
	}
	return nil
}

func pipeErr(err error) error {
	switch {
	case errors.Is(err, pipelines.ErrNotFound):
		return fail(404, "%s", err.Error())
	case errors.Is(err, pipelines.ErrUnsigned), errors.Is(err, pipelines.ErrNoPlan):
		return fail(409, "%s", err.Error())
	case errors.Is(err, pipelines.ErrInvalid):
		return fail(400, "%s", err.Error())
	}
	return err
}

func (o *Ops) PipelinesOverview(ctx context.Context, who auth.Who, company string) (*pipelines.Overview, error) {
	if err := o.pipe(who, company, auth.Member); err != nil {
		return nil, err
	}
	ov := o.Pipelines.Overview(ctx, company)
	return &ov, nil
}

func (o *Ops) SaveCDC(ctx context.Context, who auth.Who, via, company string, in pipelines.CDCInput) (*pipelines.CDCView, error) {
	if err := o.pipe(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Pipelines.SaveCDC(ctx, company, in)
	o.Audit.Record(who, via, company, "pipeline.cdc.save", v.ID, v.Name, err)
	if err != nil {
		return nil, fail(400, "%s", err.Error())
	}
	return &v, nil
}

func (o *Ops) DeleteCDC(who auth.Who, via, company, id string) error {
	if err := o.pipe(who, company, auth.Admin); err != nil {
		return err
	}
	err := o.Pipelines.DeleteCDC(company, id)
	o.Audit.Record(who, via, company, "pipeline.cdc.delete", id, "", err)
	return pipeErr(err)
}

func (o *Ops) IntrospectCDC(ctx context.Context, who auth.Who, via, company, id string) (*pipelines.CDCView, error) {
	if err := o.pipe(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Pipelines.IntrospectCDC(ctx, company, id)
	o.Audit.Record(who, via, company, "pipeline.cdc.introspect", id, "", err)
	if err != nil {
		return nil, pipeErr(err)
	}
	return &v, nil
}

func (o *Ops) AmendCDCPlan(ctx context.Context, who auth.Who, via, company, id string, patches []pipelines.ColumnPatch) (*pipelines.CDCView, error) {
	if err := o.pipe(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Pipelines.AmendCDCPlan(ctx, company, id, patches)
	o.Audit.Record(who, via, company, "pipeline.cdc.amend", id, "", err)
	if err != nil {
		return nil, pipeErr(err)
	}
	return &v, nil
}

func (o *Ops) SignCDCPlan(ctx context.Context, who auth.Who, via, company, id string) (*pipelines.CDCView, error) {
	if err := o.pipe(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Pipelines.SignCDCPlan(ctx, company, id, who.Name)
	o.Audit.Record(who, via, company, "pipeline.cdc.sign", id, "", err)
	if err != nil {
		return nil, pipeErr(err)
	}
	return &v, nil
}

func (o *Ops) StartCDC(ctx context.Context, who auth.Who, via, company, id string) (*pipelines.CDCView, error) {
	if err := o.pipe(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Pipelines.StartCDC(ctx, company, id)
	o.Audit.Record(who, via, company, "pipeline.cdc.start", id, v.Mode, err)
	if err != nil {
		return nil, pipeErr(err)
	}
	return &v, nil
}

func (o *Ops) StopCDC(ctx context.Context, who auth.Who, via, company, id string) (*pipelines.CDCView, error) {
	if err := o.pipe(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Pipelines.StopCDC(ctx, company, id)
	o.Audit.Record(who, via, company, "pipeline.cdc.stop", id, "", err)
	if err != nil {
		return nil, pipeErr(err)
	}
	return &v, nil
}

func (o *Ops) SyncCDCNow(ctx context.Context, who auth.Who, via, company, id string) (*pipelines.CDCView, error) {
	if err := o.pipe(who, company, auth.Operator); err != nil {
		return nil, err
	}
	v, err := o.Pipelines.SyncCDCNow(ctx, company, id)
	o.Audit.Record(who, via, company, "pipeline.cdc.sync", id, "", err)
	if err != nil {
		return nil, pipeErr(err)
	}
	return &v, nil
}

func (o *Ops) SetSeriesPolicy(who auth.Who, via, company string, pol pipelines.SeriesPolicy) (*pipelines.SeriesPolicy, error) {
	if err := o.pipe(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Pipelines.SetSeriesPolicy(company, pol)
	o.Audit.Record(who, via, company, "pipeline.series.config", company, "", err)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func (o *Ops) RunSeriesDigest(ctx context.Context, who auth.Who, via, company string) (*pipelines.SeriesRun, error) {
	if err := o.pipe(who, company, auth.Operator); err != nil {
		return nil, err
	}
	v, err := o.Pipelines.RunSeriesDigestAs(ctx, who, via, company)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func (o *Ops) PipelinesTables(ctx context.Context, who auth.Who, company string) ([]cortexdb.ImportedTable, error) {
	if err := o.pipe(who, company, auth.Member); err != nil {
		return nil, err
	}
	tables, err := o.Pipelines.ListCDCTables(ctx, company)
	if err != nil {
		return nil, pipeErr(err)
	}
	return tables, nil
}

func (o *Ops) PipelinesQuerySQL(ctx context.Context, who auth.Who, company, query string, limit int) (*cortexdb.ImportedTableQueryResponse, error) {
	if err := o.pipe(who, company, auth.Member); err != nil {
		return nil, err
	}
	res, err := o.Pipelines.QueryCDCTable(ctx, company, query, limit)
	if err != nil {
		return nil, pipeErr(err)
	}
	return res, nil
}

func (o *Ops) SaveWebhook(who auth.Who, via, company string, in pipelines.WebhookInput) (*pipelines.WebhookView, error) {
	if err := o.pipe(who, company, auth.Admin); err != nil {
		return nil, err
	}
	v, err := o.Pipelines.SaveWebhook(company, in)
	o.Audit.Record(who, via, company, "pipeline.webhook.config", company, v.Format, err)
	if err != nil {
		return nil, pipeErr(err)
	}
	return &v, nil
}

func (o *Ops) TestWebhook(ctx context.Context, who auth.Who, via, company string) error {
	if err := o.pipe(who, company, auth.Admin); err != nil {
		return err
	}
	err := o.Pipelines.TestWebhook(ctx, company)
	o.Audit.Record(who, via, company, "pipeline.webhook.test", company, "", err)
	return pipeErr(err)
}

// PipelineTools adapts pipeline operations for the MCP server.
func (o *Ops) PipelineTools() mcptools.PipelineTools {
	return mcptools.PipelineTools{
		Overview: func(ctx context.Context, who auth.Who, company string) (any, error) {
			return o.PipelinesOverview(ctx, who, company)
		},
		SyncCDC: func(ctx context.Context, who auth.Who, company, id string) (any, error) {
			return o.SyncCDCNow(ctx, who, "mcp", company, id)
		},
		RunSeriesDigest: func(ctx context.Context, who auth.Who, company string) (any, error) {
			return o.RunSeriesDigest(ctx, who, "mcp", company)
		},
		CDCTables: func(ctx context.Context, who auth.Who, company string) (any, error) {
			return o.PipelinesTables(ctx, who, company)
		},
		CDCQuerySQL: func(ctx context.Context, who auth.Who, company, query string, limit int) (any, error) {
			return o.PipelinesQuerySQL(ctx, who, company, query, limit)
		},
	}
}
