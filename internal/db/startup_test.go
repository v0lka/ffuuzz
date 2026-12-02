package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// Driver messages may contain a complete URI, SQL text or server-controlled detail.
func TestStartupErrorsKeepSecretsOutOfPublicMessages(t *testing.T) {
	const secret = "DB_PASSWORD_CANARY"
	for _, cause := range []error{
		fmt.Errorf("parse postgres://user:%s@%%zz/database", secret),
		&pq.Error{Code: "28P01", Message: secret, Detail: secret},
		&pq.Error{Code: secret, Message: secret},
	} {
		err := safeStartupError("connect to database", cause)
		if strings.Contains(err.Error(), secret) || errors.Unwrap(err) != nil {
			t.Fatal("startup error retained a private driver error")
		}
	}
	for _, sentinel := range []error{ErrRuntimeOwned, ErrLegacyAnalysisTooLarge, context.Canceled, context.DeadlineExceeded} {
		if err := safeStartupError("reserve database", fmt.Errorf("private context: %w", sentinel)); !errors.Is(err, sentinel) {
			t.Fatal("safe sentinel lost", err)
		}
	}
}

func TestOpenRejectsMalformedDSNWithoutEchoingCredentials(t *testing.T) {
	const secret = "DB_PASSWORD_CANARY"
	for _, open := range []func(string, zerolog.Logger) (*Database, error){
		func(dsn string, log zerolog.Logger) (*Database, error) { return Open(dsn, log) },
		func(dsn string, log zerolog.Logger) (*Database, error) { return OpenRuntime(dsn, log) },
		func(dsn string, log zerolog.Logger) (*Database, error) { return OpenExisting(dsn, log) },
	} {
		d, err := open("postgres://audit:"+secret+"@%zz/database", zerolog.Nop())
		if d != nil || err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal("invalid DSN was accepted or exposed")
		}
	}
}
