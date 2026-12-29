package core

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type OperationSummary struct {
	OperationID string    `json:"operation_id"`
	Tool        string    `json:"tool"`
	Action      string    `json:"action"`
	Target      string    `json:"target"`
	Status      string    `json:"status"`
	UpdatedAt   time.Time `json:"updated_at"`
	ErrorCode   string    `json:"error_code,omitempty"`
}

type clusterOperationsInput struct {
	Cluster string `json:"cluster"`
	Status  string `json:"status,omitempty"`
	Pagination
}

type fleetOperationsInput struct {
	Fleet  string `json:"fleet"`
	Status string `json:"status,omitempty"`
	Pagination
}

func (s *OperationStore) findRequest(requestID string) (OperationRecord, bool, error) {
	var result OperationRecord
	found := false
	err := s.transaction(func(records map[string]OperationRecord) error {
		s.prune(records)
		for _, record := range records {
			if record.RequestID == strings.ToLower(requestID) {
				result, found = record, true
				break
			}
		}
		return nil
	})
	return result, found, err
}

// ListOperations discovers recoverable records without contacting a provider.
// Every record must still match the current target, domain and authority binding.
func (r *Runtime) ListOperations(ctx context.Context, domain, target, status string, p Pagination) (Result[Page[OperationSummary]], error) {
	prefix := map[string]string{"aks": "aks", "kubernetes": "k8s", "fleet": "aks_fleet", "gadget": "gadget"}[domain]
	if prefix == "" {
		return Result[Page[OperationSummary]]{}, Invalid("invalid operation domain")
	}
	if err := r.Authorize(prefix+"_operations_list", target); err != nil {
		return Result[Page[OperationSummary]]{}, err
	}
	if _, err := p.Size(); err != nil {
		return Result[Page[OperationSummary]]{}, err
	}
	if status != "" && !operationStatus[status] {
		return Result[Page[OperationSummary]]{}, Invalid("invalid operation status filter")
	}
	if domain == "gadget" {
		t, _ := r.Target(target)
		if t.Gadget == nil {
			return Result[Page[OperationSummary]]{}, Error("scope_denied", "Gadget is not enabled for this target")
		}
	}
	if domain == "aks" {
		if _, err := r.AzureTarget(target); err != nil {
			return Result[Page[OperationSummary]]{}, err
		}
	}
	items := []OperationSummary{}
	if p.Cursor == "" {
		store, release, err := r.acquireOperations()
		if err != nil {
			return Result[Page[OperationSummary]]{}, err
		}
		defer release()
		err = store.transaction(func(records map[string]OperationRecord) error {
			store.prune(records)
			for _, record := range records {
				spec, ok := Operations[record.Operation]
				if !ok || spec.Toolset != domain || record.Target != target || (status != "" && status != record.Result.Status) || !r.recordMatches(record) {
					continue
				}
				items = append(items, OperationSummary{OperationID: record.ID, Tool: spec.Tool, Action: spec.Action, Target: record.Target, Status: record.Result.Status, UpdatedAt: record.UpdatedAt, ErrorCode: record.Result.ErrorCode})
			}
			return nil
		})
		if err != nil {
			return Result[Page[OperationSummary]]{}, err
		}
		slices.SortFunc(items, func(a, b OperationSummary) int {
			if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
				return c
			}
			return strings.Compare(a.OperationID, b.OperationID)
		})
	}
	binding := struct{ Domain, Target, Status string }{domain, target, status}
	page, err := Paginate(ctx, r, p, binding, items)
	return Success(page), err
}

// RegisterRecoveryTools extends existing grouped tools, adding no public names.
func RegisterRecoveryTools(server *mcp.Server, rt *Runtime) error {
	for _, entry := range []struct{ domain, prefix, toolset string }{{"aks", "aks", "aks"}, {"kubernetes", "k8s", "kubernetes"}, {"gadget", "gadget", "gadget"}} {
		if err := Register(server, rt, entry.prefix+"_operations_list", entry.toolset, "Discover persisted operations for a configured target.", func(ctx context.Context, in clusterOperationsInput) (Result[Page[OperationSummary]], error) {
			return rt.ListOperations(ctx, entry.domain, in.Cluster, in.Status, in.Pagination)
		}); err != nil {
			return err
		}
	}
	return Register(server, rt, "aks_fleet_operations_list", "fleet", "Discover persisted Fleet operations.", func(ctx context.Context, in fleetOperationsInput) (Result[Page[OperationSummary]], error) {
		return rt.ListOperations(ctx, "fleet", in.Fleet, in.Status, in.Pagination)
	})
}
