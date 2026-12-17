package library

import "context"

// OrbitFiles lists the stored files (by hash) the orbit's documents use. Call
// it before the orbit is deleted, then hand the list to ReleaseFiles.
func (s *Service) OrbitFiles(ctx context.Context, orbitID string) ([]string, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT DISTINCT sha256 FROM documents WHERE orbit_id = ?`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// ReleaseFiles deletes each stored file that no document uses any more (files
// are shared by hash across orbits, so one another orbit still holds stays).
func (s *Service) ReleaseFiles(ctx context.Context, hashes []string) {
	for _, h := range hashes {
		s.removeFileIfUnused(ctx, h)
	}
}
