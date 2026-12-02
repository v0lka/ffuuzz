package db

import (
	"context"
	"errors"

	"github.com/lib/pq"
)

// Claim the bound socket before Chrome can learn it. Unknown exits keep the
// port quarantined across restart; no PID inspection or process adoption occurs.
func (s *BrowserCaptureStore) ReserveProxyPort(ctx context.Context, id string, port int) (_ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if port < 1 || port > 65535 {
		return false, errors.New("invalid browser proxy port")
	}
	result, err := s.control.ExecContext(ctx, `UPDATE browser_capture_sessions s SET proxy_port=$2
 WHERE s.id=$1 AND s.status='starting' AND s.proxy_port IN (0,$2)
 AND NOT EXISTS(SELECT 1 FROM browser_capture_sessions old
  WHERE old.proxy_port=-1
   AND old.progress->'process_exited' IS DISTINCT FROM 'true'::jsonb)`, id, port)
	if err != nil {
		var conflict *pq.Error
		if errors.As(err, &conflict) && conflict.Code == "23505" && conflict.Constraint == "browser_capture_proxy_unconfirmed" {
			return false, nil
		}
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
