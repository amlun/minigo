package query

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
)

func filterTestDB() *bun.DB {
	// Rendering these queries needs no connection or database server.
	return bun.NewDB(nil, pgdialect.New())
}

func renderFilter(t *testing.T, filter Filter) string {
	t.Helper()
	db := filterTestDB()
	query := filter.Apply(db.NewSelect().TableExpr("users").ColumnExpr("*"))
	sql, err := query.AppendQuery(db.Formatter(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return string(sql)
}

func TestFiltersQuoteIdentifiers(t *testing.T) {
	const column = `name" = 0); DROP TABLE users; --`
	const quoted = `"name"" = 0); DROP TABLE users; --"`
	now := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	min, max := int64(1), int64(10)
	for _, tt := range []struct {
		name   string
		filter Filter
	}{
		{"where", NewWhereFilter(column, "=", "value")},
		{"in", NewInFilter(column, []interface{}{1, 2})},
		{"like", NewLikeFilter(column, "value")},
		{"date range", NewDateRangeFilter(column, &now, &now)},
		{"range", NewRangeFilter(column, &min, &max)},
		{"order asc", NewOrderFilter(column, false)},
		{"order desc", NewOrderFilter(column, true)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sql := renderFilter(t, tt.filter)
			if !strings.Contains(sql, quoted) {
				t.Fatalf("identifier was not quoted and escaped: %s", sql)
			}
		})
	}
}

func TestQueryBuilderPreservesQualifiedColumnsAndValues(t *testing.T) {
	builder := NewQueryBuilder().
		Where("users.id", ">=", 1).
		In("users.role", []interface{}{"admin", "editor"}).
		Like("users.name", "O'Reilly").
		Order("users.created_at", true).
		Paginate(2, 25)
	got := renderFilter(t, builder)
	const want = `SELECT * FROM users WHERE ("users"."id" >= 1) AND ("users"."role" IN ('admin', 'editor')) AND ("users"."name" LIKE '%O''Reilly%') ORDER BY "users"."created_at" DESC LIMIT 25 OFFSET 25`
	if got != want {
		t.Fatalf("SQL =\n%s\nwant\n%s", got, want)
	}
}

func TestWhereFilterRejectsInjectedOperator(t *testing.T) {
	for _, operator := range []string{"= ? OR TRUE --", "= 1; DROP TABLE users; --", "", "BETWEEN ? AND"} {
		db := filterTestDB()
		query := NewWhereFilter("id", operator, 1).Apply(db.NewSelect().TableExpr("users"))
		if _, err := query.AppendQuery(db.Formatter(), nil); err == nil {
			t.Errorf("operator %q should fail instead of weakening the query", operator)
		}
	}
	if got := renderFilter(t, NewWhereFilter("name", "  not   like  ", "a%")); !strings.Contains(got, `"name" NOT LIKE 'a%'`) {
		t.Fatalf("valid operator normalization failed: %s", got)
	}
}

func TestWhereFilterInOperatorsKeepSQLParentheses(t *testing.T) {
	for _, operator := range []string{"IN", "NOT IN"} {
		got := renderFilter(t, NewWhereFilter("id", operator, bun.In([]int{1, 2})))
		if !strings.Contains(got, `"id" `+operator+` (1, 2)`) {
			t.Fatalf("invalid IN syntax: %s", got)
		}
	}
}

func TestEmptyInFilterMatchesNothing(t *testing.T) {
	got := renderFilter(t, NewInFilter("id", nil))
	if !strings.Contains(got, "WHERE (1 = 0)") {
		t.Fatalf("empty IN must not remove filtering: %s", got)
	}
}

func TestPaginationFilterBounds(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	const maxOffset = int(1<<31 - 1)
	for _, tt := range []struct {
		name          string
		page, size    int
		limit, offset int
	}{
		{"defaults", 0, 0, 10, 0},
		{"negative", -maxInt - 1, -1, 10, 0},
		{"normal", 3, 25, 25, 50},
		{"clamped size", 3, maxInt, 100, 200},
		{"largest safe", maxOffset/100 + 1, 100, 100, maxOffset / 100 * 100},
		{"first out of range", maxOffset/100 + 2, 100, 100, maxOffset},
		{"int32 boundary", maxOffset, 1, 1, maxOffset - 1},
		{"overflow", maxInt, 100, 100, maxOffset},
		{"unit size", maxInt, 1, 1, min(maxInt-1, maxOffset)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, filter := range []*PaginationFilter{NewPaginationFilter(tt.page, tt.size), {Page: tt.page, PageSize: tt.size}} {
				if filter.GetLimit() != tt.limit || filter.GetOffset() != tt.offset {
					t.Fatalf("got limit=%d offset=%d; want limit=%d offset=%d", filter.GetLimit(), filter.GetOffset(), tt.limit, tt.offset)
				}
				sql := renderFilter(t, filter)
				if !strings.Contains(sql, fmt.Sprintf(" LIMIT %d", tt.limit)) {
					t.Fatalf("missing normalized limit: %s", sql)
				}
				if tt.offset > 0 && !strings.Contains(sql, fmt.Sprintf(" OFFSET %d", tt.offset)) {
					t.Fatalf("missing nonnegative offset: %s", sql)
				}
			}
		})
	}
}

func TestPaginationOffsetSurvivesBunInt32Boundary(t *testing.T) {
	const maxOffset = int64(1<<31 - 1)
	maxInt := int64(int(^uint(0) >> 1))
	for _, offset := range []int64{maxOffset, maxOffset + 1, 1<<32 + 1} {
		if offset >= maxInt {
			continue // 对 32 位平台不可表示的页码不做转换。
		}
		filter := NewPaginationFilter(int(offset+1), 1)
		sql := renderFilter(t, filter)
		if !strings.Contains(sql, " OFFSET 2147483647") {
			t.Fatalf("offset %d wrapped or vanished in Bun SQL: %s", offset, sql)
		}
	}
}

func TestSafeColumnAllowlist(t *testing.T) {
	if got := SafeColumn(" users.id ", []string{"users.id"}); got != "users.id" {
		t.Fatalf("allowed column = %q", got)
	}
	if got := SafeColumn("id DESC; DROP TABLE users", []string{"id"}); got != "" {
		t.Fatalf("unexpected column accepted: %q", got)
	}
}
