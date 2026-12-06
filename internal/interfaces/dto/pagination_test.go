package dto

import "testing"

func TestPaginationRequestBounds(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	const maxOffset = int(1<<31 - 1)
	for _, tt := range []struct {
		name                string
		page, size          int
		wantPage, wantLimit int
		wantOffset          int
	}{
		{"defaults", 0, 0, 1, 10, 0},
		{"negative", -maxInt - 1, -1, 1, 10, 0},
		{"normal", 3, 25, 3, 25, 50},
		{"clamped size", 3, maxInt, 3, 100, 200},
		{"largest safe", maxOffset/100 + 1, 100, maxOffset/100 + 1, 100, maxOffset / 100 * 100},
		{"first out of range", maxOffset/100 + 2, 100, maxOffset/100 + 2, 100, maxOffset},
		{"int32 boundary", maxOffset, 1, maxOffset, 1, maxOffset - 1},
		{"overflow", maxInt, 100, maxInt, 100, maxOffset},
		{"unit size", maxInt, 1, maxInt, 1, min(maxInt-1, maxOffset)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			request := PaginationRequest{Page: tt.page, PageSize: tt.size}
			if request.GetPage() != tt.wantPage || request.GetLimit() != tt.wantLimit || request.GetOffset() != tt.wantOffset {
				t.Fatalf("got page=%d limit=%d offset=%d; want page=%d limit=%d offset=%d", request.GetPage(), request.GetLimit(), request.GetOffset(), tt.wantPage, tt.wantLimit, tt.wantOffset)
			}
		})
	}
}
