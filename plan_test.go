package main

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMakePlan(t *testing.T) {
	disk := map[string]string{"same": "1", "changed": "2", "new": "1", "removed": "1", "halfway": "1", "unrecorded": "1"}
	modules := map[string]string{"base": "installed", "same": "installed", "changed": "installed",
		"removed": "uninstalled", "halfway": "to upgrade", "unrecorded": "installed", "gone": "installed"}
	recorded := map[string]string{odooRow: "18", "same": "1", "changed": "1", "removed": "1", "halfway": "1", "gone": "1"}

	p := makePlan(disk, "18", dbState{modules: modules, recorded: recorded})
	if got, want := p.command(), "-i new,removed -u changed,halfway,unrecorded"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if p.unchanged != 1 || len(p.warnings) != 1 || !strings.Contains(p.warnings[0], "gone") {
		t.Errorf("unchanged %d, warnings %q", p.unchanged, p.warnings)
	}

	p = makePlan(disk, "18.1", dbState{modules: modules, recorded: recorded})
	if got, want := p.command(), "-i new,removed -u base"; got != want {
		t.Errorf("new Odoo: got %q, want %q", got, want)
	}
	p = makePlan(map[string]string{"a": "1", "b": "1"}, "18", dbState{empty: true})
	if got, want := p.command(), "-i a,b"; got != want {
		t.Errorf("empty database: got %q, want %q", got, want)
	}
	p = makePlan(map[string]string{"same": "1"}, "18", dbState{modules: modules, recorded: recorded})
	if got := p.command(); got != "" {
		t.Errorf("no change: got %q", got)
	}
}

func TestFindAddons(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) { write(t, filepath.Join(dir, name), body) }
	file("extra/a/__manifest__.py", "{'name': 'a'}")
	file("extra/off/__manifest__.py", "{'name': 'off', \"installable\" : False}")
	file("extra/on/__manifest__.py", "{'name': 'on',\n # 'installable': False\n 'installable': True}")
	file("extra/notes/readme.txt", "not an addon")
	file("extra/skip/__manifest__.py", "{}")
	file("extra/skip_this_not/__manifest__.py", "{}")
	file("custom/a/__manifest__.py", "{'name': 'another a'}")
	o := &odooOptions{addons: dir + "/extra," + dir + "/custom", ignored: "skip"}
	before, err := o.findAddons()
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(before)); !slices.Equal(got, []string{"a", "on", "skip_this_not"}) {
		t.Errorf("found %q", got)
	}
	// Files that Odoo makes while it runs don't count as a change.
	file("extra/a/__pycache__/x.cpython-312.pyc", "1")
	file("extra/a/old.pyc", "1")
	after, err := o.findAddons()
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(before, after) {
		t.Error("compiled files changed the checksum")
	}
}

func TestOdooConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "odoo.conf")
	write(t, file, "[options]\ndb_host = server\n; db_port = 1\ndb_password = a=b\n[other]\ndb_user = no\n")
	got, err := odooConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, map[string]string{"db_host": "server", "db_password": "a=b"}) {
		t.Errorf("got %q", got)
	}
}

// TestPlanAndRecord needs a Postgres server in the PG* variables, and makes its
// own database there: ODOO_CLI_TEST_DB=1 go test .
func TestPlanAndRecord(t *testing.T) {
	if os.Getenv("ODOO_CLI_TEST_DB") == "" {
		t.Skip("ODOO_CLI_TEST_DB isn't set")
	}
	const name = "odoo_cli_test"
	ctx := context.Background()
	open := func(database string) *sql.DB {
		db, err := (&odooOptions{database: database}).open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	exec := func(db *sql.DB, statement string) {
		t.Helper()
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	admin := open("postgres")
	exec(admin, "DROP DATABASE IF EXISTS "+name)

	addons := t.TempDir()
	manifest := func(addon, body string) { write(t, filepath.Join(addons, addon, "__manifest__.py"), body) }
	manifest("low", "{}")
	manifest("high", "{}")
	command := func(command string) string {
		t.Helper()
		return output(t, func() error {
			return run(ctx, []string{command, "-d", name, "--addons", addons, "--odoo", "echo Odoo"})
		})
	}
	expect := func(got, want string) {
		t.Helper()
		if !strings.Contains(got, want) {
			t.Errorf("got\n%swithout %q", got, want)
		}
	}

	expect(command("plan"), "Command: odoo -i high,low\n") // no database yet
	exec(admin, "CREATE DATABASE "+name)
	db := open(name)
	expect(command("plan"), "Command: odoo -i high,low\n") // an empty one
	exec(db, `CREATE TABLE ir_module_module (id serial PRIMARY KEY, name varchar, state varchar);
		CREATE TABLE ir_module_module_dependency (module_id int, name varchar);
		INSERT INTO ir_module_module (name, state) VALUES ('low', 'installed'), ('high', 'installed');
		INSERT INTO ir_module_module_dependency VALUES (2, 'low')`)
	expect(command("plan"), "Command: odoo -u high,low\n")
	var table sql.NullString
	if err := db.QueryRow(`SELECT to_regclass('odoo_cli_addon')`).Scan(&table); err != nil || table.Valid {
		t.Errorf("plan made a table: %v %v", table, err)
	}
	expect(command("record"), "2 addon(s) recorded")
	expect(command("plan"), "Nothing to do")
	manifest("low", "{'version': '2'}")
	expect(command("plan"), "depends on them (1):\n  high\n")
	expect(command("plan"), "Command: odoo -u low\n")
	expect(command("record"), "2 addon(s) recorded")
	expect(command("plan"), "Nothing to do")

	exec(db, `UPDATE ir_module_module SET state = 'to upgrade' WHERE name = 'low'`)
	err := run(ctx, []string{"record", "-d", name, "--addons", addons, "--odoo", "echo Odoo"})
	if err == nil || !strings.Contains(err.Error(), "didn't finish") {
		t.Errorf("recorded an unfinished deploy: %v", err)
	}
	db.Close()
	exec(admin, "DROP DATABASE "+name)
}

// output runs f and returns what it prints.
func output(t *testing.T, f func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	err = f()
	os.Stdout = old
	w.Close()
	var b bytes.Buffer
	io.Copy(&b, r)
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}
