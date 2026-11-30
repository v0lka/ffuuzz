package db

import "testing"

func TestPoolStatsReflectOnlyConfiguredPools(t *testing.T) {
	primary, primaryMock := newTestDB(t)
	primary.SetMaxOpenConns(8)
	d := &Database{DB: primary}
	if stats := d.PoolStats(); len(stats) != 1 || stats["data"].MaxOpenConnections != 8 {
		t.Fatal(stats)
	}
	control, controlMock := newTestDB(t)
	control.SetMaxOpenConns(2)
	d.control = control
	replica, replicaMock := newTestDB(t)
	replica.SetMaxOpenConns(4)
	d.router = &readRouter{primary: primary, replica: replica}
	stats := d.PoolStats()
	if len(stats) != 3 || stats["control"].MaxOpenConnections != 2 || stats["replica"].MaxOpenConnections != 4 {
		t.Fatal(stats)
	}
	// A statistics scrape performs no SQL, including replica readiness checks.
	for _, mock := range []interface{ ExpectationsWereMet() error }{primaryMock, controlMock, replicaMock} {
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	}
}
