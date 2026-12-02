//go:build !darwin

package browserinstall

import "context"

func Chrome(ctx context.Context) (Installation, error) {
	if err := ctx.Err(); err != nil {
		return Installation{}, err
	}
	return Installation{}, ErrUnsupported
}

func verifyChromeBundle(context.Context, string) (Installation, error) {
	return Installation{}, ErrUnsupported
}
