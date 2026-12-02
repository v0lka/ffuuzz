package traffic

import (
	"context"
	"errors"
	"testing"
)

func TestHTTPGuardErrorPreservesCauseAndIdentity(t *testing.T) {
	if WrapHTTPGuardError(nil) != nil {
		t.Fatal("nil guard error became a failure")
	}
	cause := errors.New("permission revoked")
	err := WrapHTTPGuardError(cause)
	var guarded *HTTPGuardError
	if !errors.As(err, &guarded) || !errors.Is(err, cause) || WrapHTTPGuardError(err) != err {
		t.Fatal("guard classification or original cause lost", err)
	}
}

func TestBoundHTTPGuardContextPreservesTrustedCancellationCause(t *testing.T) {
	root, stop := context.WithCancel(context.Background())
	defer stop()
	ctx, release := BindHTTPGuardContext(WithHTTPGuard(context.Background(), &HTTPGuard{Context: root}))
	defer release()
	stop()
	<-ctx.Done()
	var guarded *HTTPGuardError
	if !errors.As(context.Cause(ctx), &guarded) || !errors.Is(context.Cause(ctx), context.Canceled) {
		t.Fatal("trusted Stop cause lost", context.Cause(ctx))
	}
}
