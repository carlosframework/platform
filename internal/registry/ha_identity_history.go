package registry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

func (r *Registry) migrateHAIdentityHistory() error {
	var count int
	if err := r.sql.QueryRow(`SELECT count(*) FROM pragma_table_info('ha_box_identities') WHERE name='digest'`).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return nil
	}
	tx, err := r.beginClaimTransaction(context.Background(), true)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(context.Background(), `SELECT count(*) FROM pragma_table_info('ha_box_identities') WHERE name='digest'`).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return tx.Commit()
	}
	_, err = tx.ExecContext(context.Background(), `
 CREATE TABLE ha_box_identity_history(ref TEXT NOT NULL,digest TEXT NOT NULL,iid TEXT NOT NULL UNIQUE,body BLOB NOT NULL,observation BLOB NOT NULL,PRIMARY KEY(ref,digest));
 INSERT INTO ha_box_identity_history(ref,digest,iid,body,observation) SELECT ref,json_extract(body,'$.Digest'),iid,body,COALESCE(json_extract(body,'$.Observation'),'{}') FROM ha_box_identities;
 DROP TABLE ha_box_identities;
 ALTER TABLE ha_box_identity_history RENAME TO ha_box_identities;
 `)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Registry) saveHAIdentity(ctx context.Context, b HABoxIdentity) error {
	if b.Ref == "" || b.IID == "" || b.Account == "" || b.Region == "" || len(b.Raw) > 64*1024 || len(b.Raw) == 0 || b.Digest != fmt.Sprintf("%x", sha256.Sum256(b.Raw)) {
		return ErrHAJournal
	}
	body, err := json.Marshal(b)
	if err != nil {
		return err
	}
	observation, err := json.Marshal(b.Observation)
	if err != nil {
		return err
	}
	tx, err := r.beginClaimTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var oldBody []byte
	err = tx.QueryRowContext(ctx, `SELECT body FROM ha_box_identities WHERE ref=? AND digest=?`, b.Ref, b.Digest).Scan(&oldBody)
	if err == nil {
		var old HABoxIdentity
		if err = json.Unmarshal(oldBody, &old); err != nil {
			return err
		}
		if old.Ref != b.Ref || old.IID != b.IID || old.Account != b.Account || old.Region != b.Region || old.Digest != b.Digest || !bytes.Equal(old.Raw, b.Raw) {
			return ErrHAJournal
		}
		// Only the current incarnation's observation can advance. Binding bytes never change.
		_, err = tx.ExecContext(ctx, `UPDATE ha_box_identities SET observation=? WHERE ref=? AND digest=? AND rowid=(SELECT max(rowid) FROM ha_box_identities WHERE ref=?)`, observation, b.Ref, b.Digest, b.Ref)
	} else if errors.Is(err, sql.ErrNoRows) {
		var account, region string
		err = tx.QueryRowContext(ctx, `SELECT json_extract(body,'$.Account'),json_extract(body,'$.Region') FROM ha_box_identities WHERE ref=? ORDER BY rowid DESC LIMIT 1`, b.Ref).Scan(&account, &region)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && (account != b.Account || region != b.Region) {
			return ErrHAJournal
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO ha_box_identities(ref,digest,iid,body,observation) VALUES(?,?,?,?,?)`, b.Ref, b.Digest, b.IID, body, observation)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Registry) loadHAIdentity(ctx context.Context, ref, iid string) (b HABoxIdentity, found bool, err error) {
	if ref == "" && iid == "" {
		return b, false, nil
	}
	var body, observation []byte
	err = r.sql.QueryRowContext(ctx, `SELECT body,observation FROM ha_box_identities WHERE (?='' OR ref=?) AND (?='' OR iid=?) ORDER BY rowid DESC LIMIT 1`, ref, ref, iid, iid).Scan(&body, &observation)
	if errors.Is(err, sql.ErrNoRows) {
		return b, false, nil
	}
	if err != nil {
		return b, false, err
	}
	if err = json.Unmarshal(body, &b); err != nil {
		return b, false, err
	}
	err = json.Unmarshal(observation, &b.Observation)
	return b, err == nil, err
}
