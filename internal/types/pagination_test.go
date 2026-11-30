package types

import "testing"

func TestNewPaginatedQuery_ClampsInvalidBounds(t *testing.T) {
	// page < 1 → 1
	q := NewPaginatedQuery(0, 20)
	if q.Page != 1 {
		t.Errorf("page 0 -> %d, want 1", q.Page)
	}

	// pageSize < 1 → 20
	q = NewPaginatedQuery(1, 0)
	if q.PageSize != 20 {
		t.Errorf("pageSize 0 -> %d, want 20", q.PageSize)
	}

	// pageSize > 100 → 20
	q = NewPaginatedQuery(1, 101)
	if q.PageSize != 20 {
		t.Errorf("pageSize 101 -> %d, want 20", q.PageSize)
	}
}

func TestNewPaginatedQuery_AppliesDefaults(t *testing.T) {
	q := NewPaginatedQuery(1, 101)
	if q.OrderBy != "created_at" {
		t.Errorf("OrderBy = %q, want created_at", q.OrderBy)
	}
	if q.Order != "DESC" {
		t.Errorf("Order = %q, want DESC", q.Order)
	}
	if q.Filters == nil {
		t.Error("Filters should be a non-nil empty map")
	}
	if len(q.Filters) != 0 {
		t.Errorf("Filters len = %d, want 0", len(q.Filters))
	}
}

func TestNewPaginatedQuery_NormalValues(t *testing.T) {
	q := NewPaginatedQuery(3, 50)
	if q.Page != 3 || q.PageSize != 50 {
		t.Errorf("Page=%d PageSize=%d, want 3/50", q.Page, q.PageSize)
	}
}

func TestPaginatedQuery_GetOffset(t *testing.T) {
	if off := NewPaginatedQuery(1, 20).GetOffset(); off != 0 {
		t.Errorf("offset page1 = %d, want 0", off)
	}
	if off := NewPaginatedQuery(3, 20).GetOffset(); off != 40 {
		t.Errorf("offset page3 = %d, want 40", off)
	}
}

func TestPaginatedQuery_SetAndGetFilter(t *testing.T) {
	q := NewPaginatedQuery(1, 20)
	q.SetFilter("status", "todo")
	if got := q.GetFilter("status"); got != "todo" {
		t.Errorf("filter status = %q, want todo", got)
	}
	// 不存在的 key 返回空串
	if got := q.GetFilter("missing"); got != "" {
		t.Errorf("filter missing = %q, want empty", got)
	}
}

func TestPaginatedQuery_SetFilter_InitializesNullMap(t *testing.T) {
	// 防御分支：Filters 为 nil 时 SetFilter 应自行初始化
	q := &PaginatedQuery{Filters: nil}
	q.SetFilter("k", "v")
	if got := q.GetFilter("k"); got != "v" {
		t.Errorf("filter k = %q, want v", got)
	}
}
