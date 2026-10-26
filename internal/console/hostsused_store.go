package console

import "sort"

// LifetimeHosts is every hostname any lifetime row names, in any state and
// from any console version (nearest-region never-reuse spec §3 source 4):
// host_allocations, record_retirements and record_migrations.
func (s *Store) LifetimeHosts() ([]string, error) {
	rows, err := s.db.Query(`SELECT host FROM host_allocations UNION SELECT host FROM record_retirements UNION SELECT host FROM record_migrations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		if h != "" {
			out = append(out, h)
		}
	}
	sort.Strings(out)
	return out, rows.Err()
}
