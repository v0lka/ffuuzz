package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/endpoint"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

const catalogueQueryPattern = `(?s)WITH page AS .*SELECT DISTINCT.*COLLATE "C".*WHERE \(NOT \$1::boolean OR.*>.*ORDER BY scheme, host, port, path\s+LIMIT \$6.*SELECT CASE WHEN octet_length\(p.scheme\) <= \$7.*octet_length\(p.host\) <= \$8.*octet_length\(p.path\) <= \$9.*ORDER BY p.scheme, p.host, p.port, p.path`

func catalogueRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"scheme", "host", "port", "path", "oversized"})
}

func TestRecordingCataloguePagesBoundSQLAndCloseRows(t *testing.T) {
	db, mock := newTestDB(t)
	db.SetMaxOpenConns(1)
	s := NewRecordingStore(db, zerolog.Nop())
	mock.ExpectQuery(catalogueQueryPattern).
		WithArgs(false, "", "", 0, "", 3, 8, 255, 8192).
		WillReturnRows(catalogueRows().AddRow("http", "page.test", 80, "/a", false).
			AddRow("http", "page.test", 80, "/b", false).AddRow("http", "page.test", 80, "/c", false)).RowsWillBeClosed()
	page, err := s.ReadCataloguePage(context.Background(), nil, 2)
	if err != nil || !page.More || len(page.Paths) != 2 || page.Paths[1].Path != "/b" {
		t.Fatal("incorrect page or lookahead", page, err)
	}
	mock.ExpectQuery(catalogueQueryPattern).
		WithArgs(true, "http", "page.test", 80, "/b", 3, 8, 255, 8192).
		WillReturnRows(catalogueRows().AddRow("http", "page.test", 80, "/c", false)).RowsWillBeClosed()
	page, err = s.ReadCataloguePage(context.Background(), &page.Paths[1], 2)
	if err != nil || page.More || len(page.Paths) != 1 || page.Paths[0].Path != "/c" {
		t.Fatal("exclusive keyset skipped a path", page, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if db.Stats().InUse != 0 {
		t.Fatal("page retained its connection")
	}
}

func TestRecordingCatalogueOversizedSentinelIsExplicit(t *testing.T) {
	db, mock := newTestDB(t)
	s := NewRecordingStore(db, zerolog.Nop())
	mock.ExpectQuery(catalogueQueryPattern).WithArgs(false, "", "", 0, "", 2, 8, 255, 8192).
		WillReturnRows(catalogueRows().AddRow("http", "page.test", 80, "", true)).RowsWillBeClosed()
	page, err := s.ReadCataloguePage(context.Background(), nil, 1)
	if err != nil || len(page.Paths) != 1 || !page.Paths[0].Oversized || page.Paths[0].Path != "" {
		t.Fatal("oversized path was materialized or silently omitted", page, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRecordingCatalogueReadFailuresCloseRows(t *testing.T) {
	for _, stage := range []string{"query", "scan", "rows", "close"} {
		t.Run(stage, func(t *testing.T) {
			db, mock := newTestDB(t)
			s := NewRecordingStore(db, zerolog.Nop())
			failure := errors.New("read failed")
			expected := mock.ExpectQuery(catalogueQueryPattern)
			rows := catalogueRows().AddRow("http", "page.test", 80, "/a", false)
			switch stage {
			case "query":
				expected.WillReturnError(failure)
			case "scan":
				expected.WillReturnRows(catalogueRows().AddRow("http", "page.test", "invalid", "/a", false)).RowsWillBeClosed()
			case "rows":
				expected.WillReturnRows(rows.RowError(0, failure)).RowsWillBeClosed()
			case "close":
				expected.WillReturnRows(rows.AddRow("http", "page.test", 80, "/b", false).CloseError(failure)).RowsWillBeClosed()
			}
			if _, err := s.ReadCataloguePage(context.Background(), nil, 1); err == nil {
				t.Fatal("read failure disappeared")
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
			if db.Stats().InUse != 0 {
				t.Fatal("failed page retained its connection")
			}
		})
	}
}

func TestRecordingCatalogueValidatesBeforeSQLAndCancelsQuery(t *testing.T) {
	db, mock := newTestDB(t)
	s := NewRecordingStore(db, zerolog.Nop())
	for _, limit := range []int{0, endpoint.CataloguePageSize + 1} {
		if _, err := s.ReadCataloguePage(context.Background(), nil, limit); err == nil {
			t.Fatal("unbounded page accepted", limit)
		}
	}
	for _, cursor := range []endpoint.CataloguePath{{Oversized: true}, {Path: strings.Repeat("x", endpoint.CataloguePathBytes+1)}} {
		if _, err := s.ReadCataloguePage(context.Background(), &cursor, 1); err == nil {
			t.Fatal("unbounded cursor accepted")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.ReadCataloguePage(ctx, nil, 1); !errors.Is(err, context.Canceled) {
		t.Fatal("query ignored canceled parent", err)
	}
	mock.ExpectQuery(catalogueQueryPattern).WillDelayFor(time.Second).WillReturnRows(catalogueRows())
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := s.ReadCataloguePage(ctx, nil, 1); err == nil || ctx.Err() == nil {
		t.Fatal("query ignored deadline", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
