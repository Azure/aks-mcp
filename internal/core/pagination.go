package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"time"
)

type cursorEntry struct {
	binding string
	items   json.RawMessage
	expires time.Time
	partial bool
}

func pageBinding(ctx context.Context, binding any) (string, error) {
	b, e := json.Marshal(binding)
	if e != nil {
		return "", e
	}
	// Cursor and page size are pagination controls, not target/filter identity.
	var v map[string]any
	if json.Unmarshal(b, &v) == nil {
		delete(v, "cursor")
		delete(v, "page_size")
		b, e = json.Marshal(v)
		if e != nil {
			return "", e
		}
	}
	op := ""
	if s, ok := ctx.Value(callKey{}).(*callState); ok {
		op = s.operation
	}
	sum := sha256.Sum256(append([]byte(op+"\x00"), b...))
	return hex.EncodeToString(sum[:]), nil
}

// Paginate stores continuation data privately. Tokens cannot become request URLs.
func Paginate[T any](ctx context.Context, rt *Runtime, p Pagination, binding any, items []T, incomplete ...bool) (Page[T], error) {
	partial := len(incomplete) > 0 && incomplete[0]
	size, e := p.Size()
	if e != nil {
		return Page[T]{}, e
	}
	key, e := pageBinding(ctx, binding)
	if e != nil {
		return Page[T]{}, e
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	now := time.Now()
	for k, v := range rt.cursors {
		if now.After(v.expires) {
			delete(rt.cursors, k)
		}
	}
	if p.Cursor != "" {
		v, ok := rt.cursors[p.Cursor]
		if !ok {
			return Page[T]{}, Error("cursor_expired", "cursor expired or is not known to this process")
		}
		if v.binding != key {
			return Page[T]{}, Error("cursor_invalid", "cursor does not match operation, target and filters")
		}
		partial = v.partial
		if e = json.Unmarshal(v.items, &items); e != nil {
			return Page[T]{}, Error("cursor_invalid", "invalid continuation data")
		}
	}
	if items == nil {
		items = []T{}
	}
	// Size a page against both structured JSON and the text fallback before
	// creating its continuation, so output bounding cannot silently skip items.
	if size > len(items) {
		size = len(items)
	}
	for size > 1 {
		probe := Success(Page[T]{Items: items[:size], Partial: partial})
		b, err := json.Marshal(probe)
		if err != nil {
			return Page[T]{}, err
		}
		wire, err := json.Marshal(mcp.CallToolResult{StructuredContent: json.RawMessage(b), Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}})
		if err != nil {
			return Page[T]{}, err
		}
		if len(wire)+8192 < 1<<20 {
			break
		}
		size = (size + 1) / 2
	}
	result := Page[T]{Items: items[:size], Partial: partial}
	if len(items) <= size {
		if p.Cursor != "" {
			delete(rt.cursors, p.Cursor)
		}
		return result, nil
	}
	tail, e := json.Marshal(items[size:])
	if e != nil {
		return Page[T]{}, e
	}
	if len(tail) > 1<<20 {
		return Page[T]{}, Error("budget_exceeded", "continuation data exceeds the memory budget")
	}
	if len(rt.cursors) >= 64 && p.Cursor == "" {
		return Page[T]{}, Error("budget_exceeded", "too many active pagination cursors")
	}
	token := make([]byte, 24)
	if _, e = rand.Read(token); e != nil {
		return Page[T]{}, e
	}
	result.NextCursor = hex.EncodeToString(token)
	if p.Cursor != "" {
		delete(rt.cursors, p.Cursor)
	}
	rt.cursors[result.NextCursor] = cursorEntry{binding: key, items: tail, expires: now.Add(5 * time.Minute), partial: partial}
	return result, nil
}
