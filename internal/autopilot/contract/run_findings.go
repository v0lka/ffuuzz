package contract

import "context"

// RunFindingReader selects observed findings by their exact retained run
// association. Campaign latest and the finding's original run are insufficient.
type RunFindingReader interface {
	RunFindingRefs(context.Context, string, string, int, int) ([]string, error)
}

type RunFindingVerifier interface {
	VerifyRunFindingRefs(context.Context, string, string, []string) error
}
