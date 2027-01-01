package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// How many archives are downloaded at the same time.
const parallelDownloads = 4

// stage downloads the addons and unpacks each into its own folder in work. It
// returns those folders in the order of addons. An archive that several addons
// share is downloaded once.
func stage(ctx context.Context, addons []Addon, work string) ([]string, error) {
	type archive struct {
		address, token, file string
		err                  error
	}
	token, hasToken := os.LookupEnv("GITLAB_TOKEN")
	type key struct {
		address string
		token   bool
	}
	archives := map[key]*archive{}
	var order []*archive
	of := make([]*archive, len(addons))
	for i := range addons {
		a := &addons[i]
		address, err := a.url()
		if err != nil {
			return nil, err
		}
		if a.needsToken() && !hasToken {
			return nil, fmt.Errorf("%s is private, so GITLAB_TOKEN must be set", a.Name)
		}
		k := key{address, a.needsToken()}
		if archives[k] == nil {
			archives[k] = &archive{address: address, file: filepath.Join(work, fmt.Sprintf("%d.zip", len(order)))}
			if k.token {
				archives[k].token = token
			}
			order = append(order, archives[k])
		}
		of[i] = archives[k]
	}

	var wg sync.WaitGroup
	slots := make(chan struct{}, parallelDownloads)
	for _, ar := range order {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			ar.err = download(ctx, ar.address, ar.token, ar.file)
		})
	}
	wg.Wait()

	folders := make([]string, len(addons))
	var errs []error
	reported := map[*archive]bool{}
	for i := range addons {
		if err := of[i].err; err != nil {
			if !reported[of[i]] {
				errs = append(errs, fmt.Errorf("%s: %w", addons[i].Name, err))
				reported[of[i]] = true
			}
			continue
		}
		folders[i] = filepath.Join(work, fmt.Sprintf("addon-%d", i))
		if err := extract(of[i].file, &addons[i], folders[i]); err != nil {
			errs = append(errs, fmt.Errorf("%s (%s): %w", addons[i].Name, addons[i].origin(), err))
		}
	}
	return folders, errors.Join(errs...)
}

// fetch puts every addon of the config in its externalAddonsPath. Nothing
// there changes until all of them are downloaded and checked.
func fetch(ctx context.Context, c *Config) error {
	if err := os.MkdirAll(c.Path, 0o775); err != nil {
		return err
	}
	addons := lastOfEachName(c.Addons)
	// Inside the same folder, so that an addon can be moved into place.
	work, err := os.MkdirTemp(c.Path, ".odoo-cli-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	folders, err := stage(ctx, addons, work)
	if err != nil {
		return err
	}
	var errs []error
	for i, a := range addons {
		if a.Checksum == "" {
			continue
		}
		sum, err := treeChecksum(folders[i])
		if err != nil {
			return err
		}
		if sum != a.Checksum {
			errs = append(errs, fmt.Errorf("%s (%s): the checksum is %s, but the config says %s. "+
				"If you changed its ref, run: odoo-cli checksum --write", a.Name, a.origin(), sum, a.Checksum))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for i, a := range addons {
		target := filepath.Join(c.Path, a.Name)
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		if err := os.Rename(folders[i], target); err != nil {
			return err
		}
		checked := ""
		if a.Checksum != "" {
			checked = ", checksum ok"
		}
		fmt.Printf("%s (%s%s)\n", a.Name, a.origin(), checked)
	}
	if err := os.RemoveAll(work); err != nil {
		return err
	}
	if err := setModes(c.Path); err != nil {
		return err
	}
	fmt.Printf("%d addon(s) in %s\n", len(addons), c.Path)
	return nil
}

// lastOfEachName drops an addon when a later one has the same name, which
// would replace it.
func lastOfEachName(addons []Addon) []Addon {
	last := map[string]int{}
	for i, a := range addons {
		last[a.Name] = i
	}
	var kept []Addon
	for i, a := range addons {
		if last[a.Name] == i {
			kept = append(kept, a)
			continue
		}
		fmt.Fprintf(os.Stderr, "Warning: %s is listed more than once. %s is ignored, and %s is used\n",
			a.Name, a.origin(), addons[last[a.Name]].origin())
	}
	return kept
}
