package db

import "database/sql"

// Read local pool counters only; collection never borrows a connection or probes a replica.
func (d *Database) PoolStats() map[string]sql.DBStats {
	stats := map[string]sql.DBStats{"data": d.DB.Stats()}
	if d.control != nil && d.control != d.DB {
		stats["control"] = d.control.Stats()
	}
	if d.router != nil && d.router.replica != nil {
		stats["replica"] = d.router.replica.Stats()
	}
	return stats
}
