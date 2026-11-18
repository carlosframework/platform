package registry

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const haDutyKindSQL = "(kind='instance' OR (kind='sidecar' AND ha=1 AND provisioned=1 AND hibernate=1 AND socket='' AND addr='' AND tunnel='' AND replica=0 AND backing='' AND runtime='' AND import_gate=''))"

var ErrHAChanged = errors.New("ha_state_changed")

type DutyState struct {
	Revision                      uint64
	Basis                         string
	HolderRef, HolderIID, ViewKey string
	HolderEpoch                   uint64
	NotBefore                     time.Time
}

func (r *Registry) migrateHADuties() error {
	_, err := r.sql.Exec(`
CREATE TABLE IF NOT EXISTS ha_duties (
 host TEXT PRIMARY KEY, lifetime TEXT NOT NULL DEFAULT '', revision INTEGER NOT NULL DEFAULT 1,
 active INTEGER NOT NULL DEFAULT 1, binding INTEGER NOT NULL DEFAULT 1, basis TEXT NOT NULL DEFAULT '',
 holder_ref TEXT NOT NULL DEFAULT '', holder_iid TEXT NOT NULL DEFAULT '', view_key TEXT NOT NULL DEFAULT '',
 holder_epoch INTEGER NOT NULL DEFAULT 0, not_before TEXT NOT NULL DEFAULT ''
);
INSERT OR IGNORE INTO ha_duties(host) SELECT host FROM routes;
CREATE TRIGGER IF NOT EXISTS ha_route_insert AFTER INSERT ON routes BEGIN
 INSERT INTO ha_duties(host) VALUES(NEW.host) ON CONFLICT(host) DO UPDATE SET
 revision=revision+1,binding=binding+1,active=1,lifetime='',basis='',holder_ref='',holder_iid='',view_key='',holder_epoch=0,not_before='';
END;
CREATE TRIGGER IF NOT EXISTS ha_route_delete AFTER DELETE ON routes BEGIN
 UPDATE ha_duties SET revision=revision+1,binding=binding+1,active=0,lifetime='',basis='',holder_ref='',holder_iid='',view_key='',holder_epoch=0,not_before='' WHERE host=OLD.host;
END;
CREATE TRIGGER IF NOT EXISTS ha_route_update AFTER UPDATE ON routes
WHEN OLD.next_due IS NOT NEW.next_due OR OLD.replication IS NOT NEW.replication
 OR OLD.incarnation IS NOT NEW.incarnation OR OLD.serving_seq IS NOT NEW.serving_seq
 OR OLD.kind IS NOT NEW.kind OR OLD.account IS NOT NEW.account OR OLD.app IS NOT NEW.app
 OR OLD.hold_op IS NOT NEW.hold_op OR OLD.status IS NOT NEW.status
 OR OLD.hibernate IS NOT NEW.hibernate OR OLD.ha IS NOT NEW.ha
 OR OLD.db_path IS NOT NEW.db_path OR OLD.backing IS NOT NEW.backing
 OR OLD.pool IS NOT NEW.pool OR OLD.region IS NOT NEW.region OR OLD.replica IS NOT NEW.replica
 OR OLD.tunnel IS NOT NEW.tunnel OR OLD.import_gate IS NOT NEW.import_gate
 OR OLD.provisioned IS NOT NEW.provisioned OR OLD.runtime IS NOT NEW.runtime
BEGIN
 UPDATE ha_duties SET revision=revision+1 WHERE host=NEW.host;
 UPDATE ha_duties SET binding=binding+1,lifetime='',basis='',holder_ref='',holder_iid='',view_key='',holder_epoch=0,not_before=''
 WHERE host=NEW.host AND (OLD.incarnation IS NOT NEW.incarnation OR OLD.serving_seq IS NOT NEW.serving_seq
 OR OLD.kind IS NOT NEW.kind OR OLD.account IS NOT NEW.account OR OLD.app IS NOT NEW.app OR OLD.db_path IS NOT NEW.db_path);
END;
CREATE TRIGGER IF NOT EXISTS ha_timer_insert AFTER INSERT ON timers BEGIN
 UPDATE ha_duties SET revision=revision+1 WHERE host=NEW.host;
END;
CREATE TRIGGER IF NOT EXISTS ha_timer_update AFTER UPDATE ON timers BEGIN
 UPDATE ha_duties SET revision=revision+1 WHERE host=NEW.host;
END;
CREATE TRIGGER IF NOT EXISTS ha_timer_delete AFTER DELETE ON timers BEGIN
 UPDATE ha_duties SET revision=revision+1 WHERE host=OLD.host;
END;
`)
	if err != nil {
		return err
	}
	if err := r.migrateHAAdoptions(); err != nil {
		return err
	}
	return r.migrateHAJournal()
}

func (r *Registry) HADuty(host, lifetime string) (DutyState, bool, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "HADuty", Host: host, Lifetime: lifetime}, nil)
		return out.Duty, out.Changed, err
	}
	var d DutyState
	var life, deadline string
	var active bool
	err := r.sql.QueryRow(`SELECT lifetime,revision,active,basis,holder_ref,holder_iid,view_key,holder_epoch,not_before FROM ha_duties WHERE host=?`, host).Scan(&life, &d.Revision, &active, &d.Basis, &d.HolderRef, &d.HolderIID, &d.ViewKey, &d.HolderEpoch, &deadline)
	if errors.Is(err, sql.ErrNoRows) {
		return DutyState{}, false, nil
	}
	if err != nil {
		return d, false, err
	}
	if !active || life != lifetime {
		return DutyState{Revision: d.Revision}, false, nil
	}
	if deadline != "" {
		d.NotBefore, err = time.Parse(time.RFC3339Nano, deadline)
	}
	return d, true, err
}

// BindHADuty is called only with the current authoritative record's lifetime.
func (r *Registry) BindHADuty(ctx context.Context, host string, pair Pair, lifetime string, revision uint64) (bool, error) {
	if r.remote != nil {
		out, err := r.remote.call(ctx, remoteRequest{Method: "BindHADuty", Host: host, Pair: pair, Lifetime: lifetime, Revision: revision}, nil)
		return out.Changed, err
	}
	if lifetime == "" {
		return false, ErrHAChanged
	}
	res, err := r.sql.ExecContext(ctx, `UPDATE ha_duties SET lifetime=?,revision=revision+1,binding=binding+1,basis='',holder_ref='',holder_iid='',view_key='',holder_epoch=0,not_before=''
 WHERE host=? AND active=1 AND revision=? AND lifetime<>? AND EXISTS(SELECT 1 FROM routes WHERE host=? AND incarnation=? AND serving_seq=? AND `+haDutyKindSQL+` AND hold_op='')`, lifetime, host, revision, lifetime, host, pair.Incarnation, pair.ServingSeq)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (r *Registry) LoadDuty(ctx context.Context, host, life string) (DutyState, error) {
	if r.remote != nil {
		out, err := r.remote.call(ctx, remoteRequest{Method: "LoadDuty", Host: host, Lifetime: life}, nil)
		return out.Duty, err
	}
	d, ok, err := r.HADuty(host, life)
	if err != nil || ok {
		return d, err
	}
	// Only an unbound route can be initialized without a record comparison.
	res, err := r.sql.ExecContext(ctx, `UPDATE ha_duties SET lifetime=?,revision=revision+1 WHERE host=? AND active=1 AND lifetime='' AND revision=? AND ?<>''`, life, host, d.Revision, life)
	if err != nil {
		return d, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return d, err
	}
	if n != 1 {
		return d, ErrHAChanged
	}
	d, ok, err = r.HADuty(host, life)
	if err == nil && !ok {
		err = ErrHAChanged
	}
	return d, err
}
func (r *Registry) CompareDuty(ctx context.Context, host, life string, revision uint64, next DutyState) (bool, error) {
	if r.remote != nil {
		out, err := r.remote.call(ctx, remoteRequest{Method: "CompareDuty", Host: host, Lifetime: life, Revision: revision, Duty: next}, nil)
		return out.Changed, err
	}
	if next.Basis != "" && next.Basis != "local-holder" && next.Basis != "local-release" && next.Basis != "adopted" {
		return false, ErrHAChanged
	}
	deadline := ""
	if !next.NotBefore.IsZero() {
		deadline = next.NotBefore.UTC().Format(time.RFC3339Nano)
	}
	res, err := r.sql.ExecContext(ctx, `UPDATE ha_duties SET revision=revision+1,basis=?,holder_ref=?,holder_iid=?,view_key=?,holder_epoch=?,not_before=? WHERE host=? AND lifetime=? AND revision=? AND active=1 AND (?<>'adopted' OR basis='adopted')`, next.Basis, next.HolderRef, next.HolderIID, next.ViewKey, next.HolderEpoch, deadline, host, life, revision, next.Basis)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (r *Registry) AdvanceHADuty(ctx context.Context, host string) error {
	if r.remote != nil {
		_, err := r.remote.call(ctx, remoteRequest{Method: "AdvanceHADuty", Host: host}, nil)
		return err
	}
	_, err := r.sql.ExecContext(ctx, `UPDATE ha_duties SET revision=revision+1 WHERE host=? AND active=1`, host)
	return err
}
