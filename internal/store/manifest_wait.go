package store

import (
	"database/sql"
	"errors"
	"time"
)

// ManifestWait survives a restart. Notified is the last reason announced.
type ManifestWait struct {
	Since            time.Time
	Reason, Notified string
}

func (s *Store) ManifestWait(product string) (ManifestWait, error) {
	var w ManifestWait
	var since string
	err := s.db.QueryRow("SELECT since,reason,notified FROM manifest_wait WHERE product=?", product).Scan(&since, &w.Reason, &w.Notified)
	if errors.Is(err, sql.ErrNoRows) {
		return w, nil
	}
	if err == nil {
		w.Since, err = time.Parse(time.RFC3339Nano, since)
	}
	return w, err
}

func (s *Store) SaveManifestWait(product string, w ManifestWait) error {
	if w.Reason == "" {
		_, err := s.db.Exec("DELETE FROM manifest_wait WHERE product=?", product)
		return err
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO manifest_wait(product,since,reason,notified) VALUES (?,?,?,?)`, product, w.Since.UTC().Format(time.RFC3339Nano), w.Reason, w.Notified)
	return err
}
