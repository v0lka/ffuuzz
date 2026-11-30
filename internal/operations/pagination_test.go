package operations

import "testing"

func TestSharedPaginationBoundaries(t *testing.T) {
	for _, page := range []struct {
		limit, offset int
		valid         bool
	}{
		{1, 0, true}, {50, 1000000, true}, {25, 999999, true},
		{0, 0, false}, {-1, 0, false}, {51, 0, false}, {50, -1, false}, {50, 1000001, false},
	} {
		if err := ValidatePage(page.limit, page.offset); (err == nil) != page.valid {
			t.Fatalf("page %+v: %v", page, err)
		}
		_, _, err := NormalizeFilter(FindingFilter{Limit: page.limit, Offset: page.offset})
		if page.limit != 0 && (err == nil) != page.valid {
			t.Fatalf("finding filter bypassed page bounds: %+v: %v", page, err)
		}
	}
	filter, _, err := NormalizeFilter(FindingFilter{})
	if err != nil || filter.Limit != DefaultPageSize || filter.Offset != 0 {
		t.Fatal("default finding page changed", filter, err)
	}
}
