package db

import (
	"context"
	"database/sql"
	"fmt"
)

// ApplyConfig writes imported servers, clients and routes in one
// transaction. Records are upserted by ID: existing records keep their
// creation time and pairing keys, and get a new update time. With replace,
// records whose IDs are not in the given slices are deleted, routes before
// clients and servers. Timestamps in the given records are ignored.
func (db *DB) ApplyConfig(ctx context.Context, servers []*Server, clients []*Client, routes []*Route, replace bool) error {
	tx, err := db.conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin config import: %w", err)
	}
	defer tx.Rollback()

	ts := now()
	for _, v := range servers {
		if v == nil {
			return fmt.Errorf("import server: nil record")
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO servers (id, name, protocol, enabled, config, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				protocol = excluded.protocol,
				enabled = excluded.enabled,
				config = excluded.config,
				updated_at = excluded.updated_at`,
			v.ID, v.Name, v.Protocol, v.Enabled, v.Config, ts, ts)
		if err != nil {
			return fmt.Errorf("import server %q: %w", v.ID, err)
		}
	}

	for _, v := range clients {
		if v == nil {
			return fmt.Errorf("import client: nil record")
		}
		var sleep any
		if v.SleepAt != nil {
			sleep = v.SleepAt.UTC()
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO clients (id, name, protocol, address, enabled, config, volume, sleep_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				protocol = excluded.protocol,
				address = excluded.address,
				enabled = excluded.enabled,
				config = excluded.config,
				volume = excluded.volume,
				sleep_at = excluded.sleep_at,
				updated_at = excluded.updated_at`,
			v.ID, v.Name, v.Protocol, v.Address, v.Enabled, v.Config, v.Volume, sleep, ts, ts)
		if err != nil {
			return fmt.Errorf("import client %q: %w", v.ID, err)
		}
	}

	for _, v := range routes {
		if v == nil {
			return fmt.Errorf("import route: nil record")
		}
		dests, err := encodeNames(v.DestNames)
		if err != nil {
			return fmt.Errorf("import route %q: %w", v.ID, err)
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO routes (id, name, source_name, dest_names, mix_mode, volume, enabled, priority, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				source_name = excluded.source_name,
				dest_names = excluded.dest_names,
				mix_mode = excluded.mix_mode,
				volume = excluded.volume,
				enabled = excluded.enabled,
				priority = excluded.priority,
				updated_at = excluded.updated_at`,
			v.ID, v.Name, v.SourceName, dests, v.MixMode, v.Volume, v.Enabled, v.Priority, ts, ts)
		if err != nil {
			return fmt.Errorf("import route %q: %w", v.ID, err)
		}
	}

	if replace {
		routesKeep := make(map[string]bool, len(routes))
		for _, v := range routes {
			routesKeep[v.ID] = true
		}
		if err := deleteMissing(ctx, tx, "routes", routesKeep); err != nil {
			return err
		}
		clientsKeep := make(map[string]bool, len(clients))
		for _, v := range clients {
			clientsKeep[v.ID] = true
		}
		if err := deleteMissing(ctx, tx, "clients", clientsKeep); err != nil {
			return err
		}
		serversKeep := make(map[string]bool, len(servers))
		for _, v := range servers {
			serversKeep[v.ID] = true
		}
		if err := deleteMissing(ctx, tx, "servers", serversKeep); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit config import: %w", err)
	}
	return nil
}

func deleteMissing(ctx context.Context, tx *sql.Tx, table string, keep map[string]bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM `+table)
	if err != nil {
		return fmt.Errorf("list %s for import: %w", table, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("list %s for import: %w", table, err)
	}
	for _, id := range ids {
		if keep[id] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE id = ?`, id); err != nil {
			return fmt.Errorf("delete %s %q: %w", table, id, err)
		}
	}
	return nil
}
