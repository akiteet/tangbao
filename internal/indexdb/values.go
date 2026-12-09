package indexdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Collection identifies a namespace for keyed JSON values.
type Collection string

const (
	Settings  Collection = "settings"
	Providers Collection = "providers"
	Projects  Collection = "projects"
	grants    Collection = "grants"

	MaxValueBytes = 64 * 1024
)

// UpsertValue writes a JSON value under a single settings, provider or project key.
func (d *DB) UpsertValue(ctx context.Context, collection Collection, key string, value json.RawMessage) error {
	if err := checkCollection(collection); err != nil {
		return err
	}
	return d.upsertValue(ctx, collection, key, value)
}

// GetValue returns sql.ErrNoRows when there is no matching key.
func (d *DB) GetValue(ctx context.Context, collection Collection, key string) (json.RawMessage, error) {
	if err := checkCollection(collection); err != nil {
		return nil, err
	}
	return d.getValue(ctx, collection, key)
}

// ListValues returns the JSON values in a settings, provider or project collection, keyed by name.
func (d *DB) ListValues(ctx context.Context, collection Collection) (map[string]json.RawMessage, error) {
	if err := checkCollection(collection); err != nil {
		return nil, err
	}
	return d.listValues(ctx, collection)
}

func (d *DB) DeleteValue(ctx context.Context, collection Collection, key string) error {
	if err := checkCollection(collection); err != nil {
		return err
	}
	return d.deleteValue(ctx, collection, key)
}

func checkCollection(collection Collection) error {
	switch collection {
	case Settings, Providers, Projects:
		return nil
	default:
		return fmt.Errorf("unknown value collection %q", collection)
	}
}

func (d *DB) upsertValue(ctx context.Context, collection Collection, key string, value json.RawMessage) error {
	if key == "" {
		return errors.New("index value key is empty")
	}
	if len(value) > MaxValueBytes || !json.Valid(value) {
		return fmt.Errorf("index value must be valid JSON of at most %d bytes", MaxValueBytes)
	}
	_, err := d.db.ExecContext(ctx, `INSERT INTO keyed_values (collection, key, value) VALUES (?, ?, ?)
ON CONFLICT (collection, key) DO UPDATE SET value = excluded.value`, string(collection), key, string(value))
	return err
}

func (d *DB) getValue(ctx context.Context, collection Collection, key string) (json.RawMessage, error) {
	var value string
	if err := d.db.QueryRowContext(ctx, `SELECT value FROM keyed_values WHERE collection = ? AND key = ?`, string(collection), key).Scan(&value); err != nil {
		return nil, err
	}
	return json.RawMessage(value), nil
}

func (d *DB) deleteValue(ctx context.Context, collection Collection, key string) error {
	_, err := d.db.ExecContext(ctx, `DELETE FROM keyed_values WHERE collection = ? AND key = ?`, string(collection), key)
	return err
}

func (d *DB) listValues(ctx context.Context, collection Collection) (map[string]json.RawMessage, error) {
	rows, err := d.db.QueryContext(ctx, "SELECT key, value FROM keyed_values WHERE collection = ?", collection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make(map[string]json.RawMessage)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		values[key] = json.RawMessage(value)
	}
	return values, rows.Err()
}

type PermissionMode string

const (
	Ask               PermissionMode = "ask"
	AcceptEdits       PermissionMode = "acceptEdits"
	BypassPermissions PermissionMode = "bypassPermissions"
)

type RuleDecision string

const (
	RuleAsk   RuleDecision = "ask"
	RuleAllow RuleDecision = "allow"
	RuleDeny  RuleDecision = "deny"
)

type Grant struct {
	Mode  PermissionMode `json:"mode"`
	Rules []GrantRule    `json:"rules,omitempty"`
}

// GrantRule can narrow a decision for a tool by file path or command prefix.
type GrantRule struct {
	Tool          string       `json:"tool"`
	PathPattern   string       `json:"path_pattern,omitempty"`
	CommandPrefix string       `json:"command_prefix,omitempty"`
	RequestKey    string       `json:"request_key,omitempty"`
	Decision      RuleDecision `json:"decision"`
}

func (d *DB) UpsertGrant(ctx context.Context, key string, grant Grant) error {
	switch grant.Mode {
	case Ask, AcceptEdits, BypassPermissions:
	default:
		return fmt.Errorf("unknown permission mode %q", grant.Mode)
	}
	for i, rule := range grant.Rules {
		if rule.Tool == "" {
			return fmt.Errorf("grant rule %d has no tool", i)
		}
		switch rule.Decision {
		case RuleAsk, RuleAllow, RuleDeny:
		default:
			return fmt.Errorf("grant rule %d has unknown decision %q", i, rule.Decision)
		}
	}
	value, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	return d.upsertValue(ctx, grants, key, value)
}

// GetGrant returns sql.ErrNoRows when there is no matching key.
func (d *DB) GetGrant(ctx context.Context, key string) (Grant, error) {
	value, err := d.getValue(ctx, grants, key)
	if err != nil {
		return Grant{}, err
	}
	var grant Grant
	err = json.Unmarshal(value, &grant)
	return grant, err
}

// ListGrants returns the stored grants keyed by name.
func (d *DB) ListGrants(ctx context.Context) (map[string]Grant, error) {
	values, err := d.listValues(ctx, grants)
	if err != nil {
		return nil, err
	}
	result := make(map[string]Grant, len(values))
	for key, value := range values {
		var grant Grant
		if err := json.Unmarshal(value, &grant); err != nil {
			return nil, fmt.Errorf("decode grant %q: %w", key, err)
		}
		result[key] = grant
	}
	return result, nil
}

func (d *DB) DeleteGrant(ctx context.Context, key string) error {
	return d.deleteValue(ctx, grants, key)
}

// ReplaceValues commits the named configuration collections atomically.
func (d *DB) ReplaceValues(ctx context.Context, collections map[Collection]map[string]json.RawMessage) error {
	for collection, values := range collections {
		if err := checkCollection(collection); err != nil { return err }
		for key, value := range values {
			if key == "" || len(value) > MaxValueBytes || !json.Valid(value) {
				return fmt.Errorf("invalid JSON value for %s/%s (limit %d bytes)", collection, key, MaxValueBytes)
			}
		}
	}
	return d.write(ctx, func(tx *sql.Tx) error {
		for collection, values := range collections {
			rows, err := tx.QueryContext(ctx, "SELECT key FROM keyed_values WHERE collection = ?", collection)
			if err != nil { return err }
			var removed []string
			for rows.Next() {
				var key string
				if err := rows.Scan(&key); err != nil { rows.Close(); return err }
				if _, ok := values[key]; !ok { removed = append(removed, key) }
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil { return err }
			for _, key := range removed {
				if _, err := tx.ExecContext(ctx, "DELETE FROM keyed_values WHERE collection = ? AND key = ?", collection, key); err != nil { return err }
			}
			for key, value := range values {
				if _, err := tx.ExecContext(ctx, "INSERT INTO keyed_values (collection, key, value) VALUES (?, ?, ?) ON CONFLICT (collection, key) DO UPDATE SET value = excluded.value WHERE value <> excluded.value", collection, key, string(value)); err != nil { return err }
			}
		}
		return nil
	})
}
