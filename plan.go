package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/lib/pq"
)

// The last deploy's checksums live in the Odoo database itself, so a backup
// holds them and a restored copy knows which addons it was made with.
const createTable = `CREATE TABLE IF NOT EXISTS odoo_cli_addon (
	name text PRIMARY KEY,
	checksum text NOT NULL,
	recorded_at timestamptz NOT NULL DEFAULT now())`

// odooRow is the row that holds Odoo's own version. No addon can have this name.
const odooRow = "(odoo)"

// dbState is what the database says about its addons.
type dbState struct {
	empty    bool              // Odoo was never set up in it
	modules  map[string]string // state of each module, such as installed
	recorded map[string]string // checksum of each addon at the last deploy
}

type step struct{ name, reason string }

type deployPlan struct {
	install, update []step
	unchanged       int
	everything      string // why all addons must be updated, if they must
	warnings        []string
}

// makePlan compares the addons on disk with the database.
func makePlan(disk map[string]string, odooVersion string, db dbState) deployPlan {
	var p deployPlan
	if !db.empty {
		switch old, ok := db.recorded[odooRow]; {
		case !ok:
			p.warnings = append(p.warnings, "nothing is recorded in this database yet, so every installed addon is updated")
		case old != odooVersion:
			p.everything = fmt.Sprintf("Odoo changed from %q to %q", old, odooVersion)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(disk)) {
		state, known := db.modules[name]
		recorded, isRecorded := db.recorded[name]
		switch {
		case !known:
			p.install = append(p.install, step{name, "new"})
		case state == "to upgrade":
			p.update = append(p.update, step{name, "an earlier update didn't finish"})
		case state == "to install":
			p.install = append(p.install, step{name, "an earlier install didn't finish"})
		case state != "installed":
			p.install = append(p.install, step{name, "not installed"})
		case !isRecorded:
			p.update = append(p.update, step{name, "not recorded yet"})
		case recorded != disk[name]:
			p.update = append(p.update, step{name, "changed"})
		default:
			p.unchanged++
		}
	}
	for _, name := range slices.Sorted(maps.Keys(db.recorded)) {
		if _, ok := disk[name]; !ok && name != odooRow && db.modules[name] == "installed" {
			p.warnings = append(p.warnings, name+" is installed, but its folder is gone or ignored")
		}
	}
	return p
}

// command is the part of the odoo command line that carries out the plan.
func (p *deployPlan) command() string {
	names := func(steps []step) string {
		var list []string
		for _, s := range steps {
			list = append(list, s.name)
		}
		return strings.Join(list, ",")
	}
	var parts []string
	if len(p.install) > 0 {
		parts = append(parts, "-i "+names(p.install))
	}
	if p.everything != "" {
		parts = append(parts, "-u base") // updates every installed addon
	} else if len(p.update) > 0 {
		parts = append(parts, "-u "+names(p.update))
	}
	return strings.Join(parts, " ")
}

func (p *deployPlan) print(dependents []string) {
	section := func(title string, steps []step) {
		if len(steps) == 0 {
			return
		}
		fmt.Printf("%s (%d):\n", title, len(steps))
		for _, s := range steps {
			fmt.Printf("  %s (%s)\n", s.name, s.reason)
		}
	}
	for _, w := range p.warnings {
		fmt.Println("Warning:", w)
	}
	section("Install", p.install)
	if p.everything != "" {
		fmt.Printf("Update everything: %s\n", p.everything)
	} else {
		section("Update", p.update)
		if len(dependents) > 0 {
			fmt.Printf("Odoo also updates what depends on them (%d):\n  %s\n", len(dependents), strings.Join(dependents, ", "))
		}
		fmt.Printf("Unchanged: %d\n", p.unchanged)
	}
	if command := p.command(); command != "" {
		fmt.Println("Command: odoo", command)
	} else {
		fmt.Println("Nothing to do")
	}
}

// plan prints what a deploy would install and update. It changes nothing: its
// database session is read-only.
func plan(ctx context.Context, o *odooOptions) error {
	disk, err := o.findAddons()
	if err != nil {
		return err
	}
	odooVersion, err := o.version(ctx)
	if err != nil {
		return err
	}
	db, err := o.open(ctx)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "3D000" { // there is no such database
		p := makePlan(disk, odooVersion, dbState{empty: true})
		p.print(nil)
		return nil
	}
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	state, err := readState(ctx, tx)
	if err != nil {
		return err
	}
	p := makePlan(disk, odooVersion, state)
	var updated []string
	for _, s := range p.update {
		updated = append(updated, s.name)
	}
	var dependents []string
	if len(updated) > 0 {
		if dependents, err = readDependents(ctx, tx, updated); err != nil {
			return err
		}
	}
	p.print(dependents)
	return nil
}

func tableExists(ctx context.Context, tx *sql.Tx, name string) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok)
	return ok, err
}

func readState(ctx context.Context, tx *sql.Tx) (dbState, error) {
	var s dbState
	ok, err := tableExists(ctx, tx, "ir_module_module")
	if err != nil {
		return s, err
	}
	if !ok {
		s.empty = true
		return s, nil
	}
	if s.modules, err = readPairs(ctx, tx, `SELECT name, coalesce(state, '') FROM ir_module_module`); err != nil {
		return s, err
	}
	if ok, err = tableExists(ctx, tx, "odoo_cli_addon"); ok {
		s.recorded, err = readPairs(ctx, tx, `SELECT name, checksum FROM odoo_cli_addon`)
	}
	return s, err
}

func readPairs(ctx context.Context, tx *sql.Tx, query string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pairs := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		pairs[key] = value
	}
	return pairs, rows.Err()
}

// readDependents lists the installed addons that depend on the given ones,
// directly or not. Odoo updates them too.
func readDependents(ctx context.Context, tx *sql.Tx, names []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
		WITH RECURSIVE touched(name) AS (
			SELECT unnest($1::text[])
			UNION
			SELECT m.name::text FROM touched t
			JOIN ir_module_module_dependency d ON d.name = t.name
			JOIN ir_module_module m ON m.id = d.module_id
			WHERE m.state IN ('installed', 'to upgrade'))
		SELECT name FROM touched WHERE NOT name = ANY($1::text[]) ORDER BY name`, pq.Array(names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dependents []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		dependents = append(dependents, name)
	}
	return dependents, rows.Err()
}

// record saves the checksums of the installed addons. Run it right after a
// deploy that installed and updated the addons on disk, and only if it worked:
// plan trusts that the database matches them.
func record(ctx context.Context, o *odooOptions) error {
	disk, err := o.findAddons()
	if err != nil {
		return err
	}
	odooVersion, err := o.version(ctx)
	if err != nil {
		return err
	}
	db, err := o.open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	state, err := readState(ctx, tx)
	if err != nil {
		return err
	}
	if state.empty {
		return fmt.Errorf("database %s has no Odoo in it", o.database)
	}
	for _, name := range slices.Sorted(maps.Keys(state.modules)) {
		if s := state.modules[name]; strings.HasPrefix(s, "to ") {
			return fmt.Errorf("%s is still %q, so the last deploy didn't finish. Nothing was recorded", name, s)
		}
	}
	if _, err := tx.ExecContext(ctx, createTable); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM odoo_cli_addon`); err != nil {
		return err
	}
	const insert = `INSERT INTO odoo_cli_addon (name, checksum) VALUES ($1, $2)`
	if _, err := tx.ExecContext(ctx, insert, odooRow, odooVersion); err != nil {
		return err
	}
	count := 0
	for name, sum := range disk {
		if state.modules[name] != "installed" {
			continue
		}
		if _, err := tx.ExecContext(ctx, insert, name, sum); err != nil {
			return err
		}
		count++
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	fmt.Printf("%d addon(s) recorded in database %s\n", count, o.database)
	return nil
}
