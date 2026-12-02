package operations

const (
	DefaultPageSize = 50
	MaxPageSize     = 50
	MaxPageOffset   = 1_000_000
)

// ValidatePage is shared by every transport and paginated application operation.
func ValidatePage(limit, offset int) error {
	if limit < 1 || limit > MaxPageSize || offset < 0 || offset > MaxPageOffset {
		return Fail("INVALID_PAGE", "limit must be 1–50 and offset 0–1000000", KindInvalid)
	}
	return nil
}

// Preview and history queries permit an omitted limit and retain their existing
// diagnostic; strict transport pages still use ValidatePage directly.
func normalizePage(limit, offset int) (int, error) {
	if limit == 0 {
		limit = DefaultPageSize
	}
	if ValidatePage(limit, offset) != nil {
		return limit, Fail("INVALID_PAGINATION", "limit must be 1–50 and offset 0–1000000", KindInvalid)
	}
	return limit, nil
}
