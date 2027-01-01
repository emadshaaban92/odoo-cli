package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/lib/pq"
)

// odooOptions say where the addons and the database are. The defaults come
// from the environment variables of the Odoo image and from Odoo's own config.
type odooOptions struct {
	addons, ignored, database, command string
}

func odooFlags(flags *flag.FlagSet) *odooOptions {
	var folders []string
	for _, name := range []string{"EXTRA_ADDONS_PATH", "CUSTOM_ADDONS_PATH"} {
		if folder := os.Getenv(name); folder != "" {
			folders = append(folders, folder)
		}
	}
	database := os.Getenv("ODOO_DATABASE")
	if database == "" {
		database = os.Getenv("PGDATABASE")
	}
	o := &odooOptions{}
	flags.StringVar(&o.addons, "addons", strings.Join(folders, ","), "")
	flags.StringVar(&o.ignored, "ignore", os.Getenv("ADDONS_IGNORED"), "")
	flags.StringVar(&o.database, "d", database, "")
	flags.StringVar(&o.command, "odoo", "odoo", "")
	return o
}

func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
}

// findAddons gives the checksum of every addon in the folders, by name. As in
// Odoo, the first folder wins when two hold the same name.
func (o *odooOptions) findAddons() (map[string]string, error) {
	if o.addons == "" {
		return nil, errors.New("set EXTRA_ADDONS_PATH and CUSTOM_ADDONS_PATH, or use --addons FOLDER,FOLDER")
	}
	ignored := splitList(o.ignored)
	found := map[string]string{}
	for _, folder := range strings.Split(o.addons, ",") {
		entries, err := os.ReadDir(folder)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name, dir := entry.Name(), filepath.Join(folder, entry.Name())
			manifest, err := os.ReadFile(filepath.Join(dir, "__manifest__.py"))
			if errors.Is(err, os.ErrNotExist) || !entry.IsDir() {
				continue // not an addon
			}
			if err != nil {
				return nil, err
			}
			if slices.Contains(ignored, name) || notInstallable.Match(manifest) {
				continue
			}
			if _, ok := found[name]; ok {
				fmt.Fprintf(os.Stderr, "Warning: %s is in two folders. The one in %s isn't used\n", name, folder)
				continue
			}
			if found[name], err = treeChecksum(dir); err != nil {
				return nil, err
			}
		}
	}
	return found, nil
}

// A manifest line such as 'installable': False, not commented out.
var notInstallable = regexp.MustCompile(`(?m)^[^#\n]*['"]installable['"]\s*:\s*False\b`)

// version is Odoo's own version. A nightly build has its date in it.
func (o *odooOptions) version(ctx context.Context) (string, error) {
	command := strings.Fields(o.command)
	if len(command) == 0 {
		return "", errors.New("--odoo is empty")
	}
	out, err := exec.CommandContext(ctx, command[0], append(command[1:], "--version")...).Output()
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", o.command, err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	v := strings.TrimSpace(lines[len(lines)-1])
	if v == "" {
		return "", fmt.Errorf("%s --version printed nothing", o.command)
	}
	return v, nil
}

// open connects to the database in the way Odoo does: db_* options in its
// config file come first, and then the PG* environment variables.
func (o *odooOptions) open(ctx context.Context) (*sql.DB, error) {
	if o.database == "" {
		return nil, errors.New("set ODOO_DATABASE, or use -d DATABASE")
	}
	dsn := "dbname=" + quoteDSN(o.database)
	if os.Getenv("PGSSLMODE") == "" {
		dsn += " sslmode=prefer"
	}
	options, err := odooConfig(os.Getenv("ODOO_RC"))
	if err != nil {
		return nil, err
	}
	for key, option := range map[string]string{"host": "db_host", "port": "db_port",
		"user": "db_user", "password": "db_password", "sslmode": "db_sslmode"} {
		if value := options[option]; value != "" && value != "False" {
			dsn += " " + key + "=" + quoteDSN(value)
		}
	}
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, errors.New("the database settings can't be read") // err may hold the password
	}
	db := sql.OpenDB(connector)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("database %s: %w", o.database, err)
	}
	return db, nil
}

func quoteDSN(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// odooConfig reads the [options] section of Odoo's config file.
func odooConfig(file string) (map[string]string, error) {
	options := map[string]string{}
	if file == "" {
		return options, nil
	}
	f, err := os.Open(file)
	if errors.Is(err, os.ErrNotExist) {
		return options, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	section := ""
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			section = line
		} else if key, value, ok := strings.Cut(line, "="); ok && section == "[options]" {
			options[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return options, lines.Err()
}
