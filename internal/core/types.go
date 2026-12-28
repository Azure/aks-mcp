package core

import (
	"fmt"
	"time"
)

type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type Result[T any] struct {
	Data      T         `json:"data"`
	Partial   bool      `json:"partial"`
	Warnings  []Warning `json:"warnings"`
	FetchedAt time.Time `json:"fetched_at"`
}

func Success[T any](data T) Result[T] {
	return Result[T]{Data: data, Warnings: []Warning{}, FetchedAt: time.Now().UTC()}
}

type Page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
	Partial    bool   `json:"partial,omitempty"`
}
type Pagination struct {
	PageSize int    `json:"page_size,omitempty" jsonschema:"Number of items, default 100, maximum 1000"`
	Cursor   string `json:"cursor,omitempty"`
}

func (p Pagination) Size() (int, error) {
	if p.PageSize == 0 {
		return 100, nil
	}
	if p.PageSize < 1 || p.PageSize > 1000 {
		return 0, Error("invalid_argument", "page_size must be 1..1000")
	}
	return p.PageSize, nil
}

type TimeRange struct {
	StartTime string `json:"start_time,omitempty"`
	EndTime   string `json:"end_time,omitempty"`
}

func (t TimeRange) Resolve() (time.Time, time.Time, error) {
	now := time.Now().UTC()
	end := now
	var e error
	if t.EndTime != "" {
		end, e = time.Parse(time.RFC3339, t.EndTime)
		if e != nil {
			return time.Time{}, time.Time{}, Error("invalid_argument", "invalid end_time")
		}
	}
	start := end.Add(-time.Hour)
	if t.StartTime != "" {
		start, e = time.Parse(time.RFC3339, t.StartTime)
		if e != nil {
			return start, end, Error("invalid_argument", "invalid start_time")
		}
	}
	if !start.Before(end) || end.After(now) || end.Sub(start) > 24*time.Hour {
		return start, end, Error("invalid_argument", "time range must be positive, no more than 24 hours, and not in the future")
	}
	return start, end, nil
}

type RecordLimit struct {
	MaxRecords int `json:"max_records,omitempty"`
}

func (r RecordLimit) Limit() (int, error) {
	if r.MaxRecords == 0 {
		return 100, nil
	}
	if r.MaxRecords < 1 || r.MaxRecords > 1000 {
		return 0, Error("invalid_argument", "max_records must be 1..1000")
	}
	return r.MaxRecords, nil
}

type LabelMatch struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}
type ToolError struct {
	Code    string
	Message string
	Details *ProviderErrorDetails
}

func (e *ToolError) Error() string {
	if e == nil {
		return ""
	}
	if details := ErrorDetails(e); details != nil {
		return e.Code + ": " + e.Message + " (" + details.Summary() + ")"
	}
	return e.Code + ": " + e.Message
}
func Error(code, message string) error { return &ToolError{Code: code, Message: message} }
func Invalid(format string, args ...any) error {
	return Error("invalid_argument", fmt.Sprintf(format, args...))
}
