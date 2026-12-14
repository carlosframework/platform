package registry

import "context"

// SetImageKeys converges a route's image_keys column from its record (edge
// image resize spec §5) as one narrow UPDATE: keys is the record's key list
// in provision.EncodeImageKeys' canonical text, "" for none. It moves in both
// directions, down to "" too, so a deleted or rotated-out key leaves the row
// at the next converge. The value is validated at the provision door
// (provision.ValidImageKeys). Errors on an unmatched host, like SetAssets.
func (r *Registry) SetImageKeys(host, keys string) error {
	ctx := context.Background()
	if r.remote != nil {
		_, err := r.remote.call(ctx, remoteRequest{Method: "SetImageKeys", Host: host, ImageKeys: keys}, nil)
		return err
	}
	res, err := r.sql.ExecContext(ctx, `UPDATE routes SET image_keys = ? WHERE host = ? AND kind <> 'forward'`, keys, host)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return noRoute(r.sql, host)
	}
	return nil
}
