package diagnosticops

import (
	"context"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
)

func detectorCatalog(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, cluster string, category DetectorCategory) ([]DetectorSummary, bool, error) {
	t, e := target(rt, cluster)
	if e != nil {
		return nil, false, e
	}
	values, partial, e := collection(ctx, cred, resourceURL(t, "/detectors?api-version=2024-08-01"))
	if e != nil {
		return nil, false, e
	}
	out := []DetectorSummary{}
	for _, d := range values {
		m := obj(obj(d["properties"])["metadata"])
		id := str(m["id"])
		if id == "" {
			id = str(d["name"])
		}
		if !safeName.MatchString(id) {
			return nil, false, core.Error("upstream_unavailable", "invalid detector metadata")
		}
		cat := str(m["category"])
		if cat == "Create, Upgrade, Delete and Scale" {
			cat = string(DetectorLifecycle)
		}
		if category != "" && !strings.EqualFold(cat, string(category)) {
			continue
		}
		out = append(out, DetectorSummary{ID: id, Name: str(m["name"]), Category: cat, Description: str(m["description"])})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out, partial, nil
}
func detectors(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i DetectorListInput) (DetectorListOutput, error) {
	out := DetectorListOutput{Items: []DetectorSummary{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	if _, e := i.Size(); e != nil {
		return out, e
	}
	partial := false
	var e error
	if i.Cursor == "" {
		out.Items, partial, e = detectorCatalog(ctx, rt, cred, i.Cluster, i.Category)
		if e != nil {
			return out, e
		}
	}
	p, e := core.Paginate(ctx, rt, i.Pagination, i, out.Items, partial)
	out.Items = p.Items
	out.NextCursor = p.NextCursor
	out.Partial = p.Partial
	return out, e
}
func detectorPeriod(i core.TimeRange) (time.Time, time.Time, error) {
	st, en, e := i.Resolve()
	if e != nil {
		return st, en, e
	}
	if st.Before(time.Now().Add(-30 * 24 * time.Hour)) {
		return st, en, core.Invalid("detector time range must be within the last 30 days")
	}
	return st, en, nil
}
func evaluateDetector(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, cluster string, d DetectorSummary, st, en time.Time, limit int) (DetectorResult, bool, error) {
	out := DetectorResult{ID: d.ID, Name: d.Name, Status: "completed", Columns: []string{}, Rows: [][]any{}}
	t, e := target(rt, cluster)
	if e != nil {
		return out, false, e
	}
	raw := resourceURL(t, "/detectors/"+url.PathEscape(d.ID)+"?api-version=2024-08-01&startTime="+url.QueryEscape(st.Format(time.RFC3339))+"&endTime="+url.QueryEscape(en.Format(time.RFC3339)))
	v, e := request(ctx, cred, "GET", raw)
	if e != nil {
		return out, false, e
	}
	props := obj(v["properties"])
	status := obj(props["status"])
	out.Message = str(status["message"])
	// Different dataset tables may have different columns. Retain the table name
	// as a column and emit only primitive cells; nested provider objects stay private.
	datasets := arr(props["dataset"])
	partial := false
	for _, dataset := range datasets {
		table := obj(dataset["table"])
		cols := arr(table["columns"])
		names := []string{"table"}
		for _, c := range cols {
			names = append(names, str(c["columnName"]))
		}
		// Use one deterministic union so rows from multiple tables remain readable.
		positions := make([]int, len(names))
		for j, name := range names {
			pos := -1
			for k, old := range out.Columns {
				if old == name {
					pos = k
					break
				}
			}
			if pos < 0 {
				pos = len(out.Columns)
				out.Columns = append(out.Columns, name)
				for k := range out.Rows {
					out.Rows[k] = append(out.Rows[k], nil)
				}
			}
			positions[j] = pos
		}
		rows, _ := table["rows"].([]any)
		for _, raw := range rows {
			if len(out.Rows) >= limit {
				partial = true
				break
			}
			cells, ok := raw.([]any)
			if !ok || len(cells) != len(cols) {
				return out, false, core.Error("upstream_unavailable", "invalid detector row")
			}
			row := make([]any, len(out.Columns))
			row[positions[0]] = str(table["tableName"])
			for j, cell := range cells {
				switch cell.(type) {
				case nil, string, bool, float64:
					row[positions[j+1]] = cell
				default:
					row[positions[j+1]] = "[structured value omitted]"
				}
			}
			out.Rows = append(out.Rows, row)
		}
	}
	return out, partial, nil
}
func detectorReport(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i DetectorReportInput) (DetectorReportOutput, error) {
	out := DetectorReportOutput{Items: []DetectorResult{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	if !safeName.MatchString(i.Detector) {
		return out, core.Invalid("invalid detector")
	}
	st, en, e := detectorPeriod(i.TimeRange)
	if e != nil {
		return out, e
	}
	limit, e := i.Limit()
	if e != nil {
		return out, e
	}
	catalog, partial, e := detectorCatalog(ctx, rt, cred, i.Cluster, "")
	if e != nil {
		return out, e
	}
	for _, d := range catalog {
		if d.ID == i.Detector {
			r, p, e := evaluateDetector(ctx, rt, cred, i.Cluster, d, st, en, limit)
			if e != nil {
				return out, e
			}
			out.Items = append(out.Items, r)
			out.Partial = p
			return out, nil
		}
	}
	if partial {
		return out, core.Error("capability_unavailable", "detector catalog is incomplete")
	}
	return out, core.Error("not_found", "detector is not available for this cluster")
}
func detectorCategoryReport(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i DetectorCategoryReportInput) (DetectorReportOutput, error) {
	out := DetectorReportOutput{Items: []DetectorResult{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	st, en, e := detectorPeriod(i.TimeRange)
	if e != nil {
		return out, e
	}
	remaining, e := i.Limit()
	if e != nil {
		return out, e
	}
	max := i.MaxDetectors
	if max == 0 {
		max = 5
	}
	catalog, partial, e := detectorCatalog(ctx, rt, cred, i.Cluster, i.Category)
	if e != nil {
		return out, e
	}
	out.Partial = partial
	// Sequential evaluation is deliberately below the two-evaluation concurrency
	// ceiling and makes the shared record budget deterministic.
	for index, d := range catalog {
		if index >= max || remaining == 0 || ctx.Err() != nil {
			out.Items = append(out.Items, DetectorResult{ID: d.ID, Name: d.Name, Status: "skipped", Message: "category evaluation budget exhausted"})
			out.Partial = true
			continue
		}
		r, p, e := evaluateDetector(ctx, rt, cred, i.Cluster, d, st, en, remaining)
		if e != nil {
			out.Items = append(out.Items, DetectorResult{ID: d.ID, Name: d.Name, Status: "failed", Message: core.SafeError(e).Error()})
			out.Partial = true
			continue
		}
		remaining -= len(r.Rows)
		out.Items = append(out.Items, r)
		out.Partial = out.Partial || p
	}
	return out, nil
}
