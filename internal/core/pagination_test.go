package core

import (
	"context"
	"strings"
	"testing"
)

func TestLargePaginationFitsBeforeCursorAndRetainsAllItems(t *testing.T) {
	rt, _ := NewRuntime(testSettings())
	ctx := WithBudget(context.Background(), "k8s_resources_list")
	items := make([]string, 8)
	for i := range items {
		items[i] = strings.Repeat(string(rune('a'+i)), 160<<10)
	}
	var got []string
	p := Pagination{PageSize: 8}
	for {
		page, err := Paginate(ctx, rt, p, map[string]any{"cluster": "prod"}, items)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, page.Items...)
		if page.NextCursor == "" {
			break
		}
		p = Pagination{PageSize: 8, Cursor: page.NextCursor}
		items = nil
	}
	if len(got) != 8 {
		t.Fatalf("lost items during byte-bound pagination: got %d", len(got))
	}
	for i := range got {
		if len(got[i]) != 160<<10 {
			t.Fatalf("item %d truncated", i)
		}
	}
}

func TestPaginationPartialSurvivesCursorAndConsumedCursorCannotReplay(t *testing.T) {
	rt, _ := NewRuntime(testSettings())
	ctx := WithBudget(context.Background(), "k8s_resources_list")
	p, err := Paginate[int](ctx, rt, Pagination{PageSize: 1}, map[string]any{"cluster": "prod"}, []int{1, 2, 3}, true)
	if err != nil || !p.Partial || p.NextCursor == "" {
		t.Fatalf("initial page: %+v %v", p, err)
	}
	next, err := Paginate[int](ctx, rt, Pagination{PageSize: 1, Cursor: p.NextCursor}, map[string]any{"cluster": "prod"}, nil)
	if err != nil || !next.Partial {
		t.Fatalf("partial flag lost: %+v %v", next, err)
	}
	_, err = Paginate[int](ctx, rt, Pagination{PageSize: 1, Cursor: p.NextCursor}, map[string]any{"cluster": "prod"}, nil)
	if err == nil {
		t.Fatal("consumed cursor was replayable")
	}
}

func TestBoundOutputPreservesWarnings(t *testing.T) {
	r := Success([]string{strings.Repeat("x", 2<<20)})
	r.Warnings = []Warning{{Code: "provider_partial", Message: "provider returned incomplete data"}}
	if err := boundOutput(&r); err != nil {
		t.Fatal(err)
	}
	if len(r.Warnings) < 2 || r.Warnings[0].Code != "provider_partial" {
		t.Fatalf("existing warning lost: %+v", r.Warnings)
	}
}
