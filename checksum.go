package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// checksum downloads every addon and prints its checksum, or writes them all
// to the config file.
func checksum(ctx context.Context, file string, write bool) error {
	c, raw, err := loadConfig(file)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "odoo-cli-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	folders, err := stage(ctx, c.Addons, work)
	if err != nil {
		return err
	}
	sums := make([]string, len(folders))
	for i, folder := range folders {
		if sums[i], err = treeChecksum(folder); err != nil {
			return err
		}
	}
	if !write {
		for i, a := range c.Addons {
			fmt.Printf("%s  %s (%s)\n", sums[i], a.Name, a.origin())
		}
		return nil
	}
	updated, err := setChecksums(raw, sums)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	if err := os.WriteFile(file, updated, info.Mode().Perm()); err != nil {
		return err
	}
	fmt.Printf("%d checksums written to %s\n", len(sums), file)
	return nil
}

// setChecksums adds or replaces the checksum line of each addon. It edits only
// those lines, so comments and blank lines stay.
func setChecksums(raw []byte, sums []string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	addons := value(doc.Content[0], "externalAddons")
	if addons == nil || len(addons.Content) != len(sums) {
		return nil, fmt.Errorf("externalAddons can't be edited")
	}
	lines := strings.SplitAfter(string(raw), "\n")
	// From the last addon up, so that line numbers stay right.
	for i, addon := range slices.Backward(addons.Content) {
		if addon.Kind != yaml.MappingNode || addon.Style&yaml.FlowStyle != 0 {
			return nil, fmt.Errorf("addon %d isn't written one key per line, so add %s by hand", i+1, sums[i])
		}
		if old := value(addon, "checksum"); old != nil {
			line := lines[old.Line-1]
			lines[old.Line-1] = line[:strings.Index(line, "checksum:")] + "checksum: " + sums[i] + "\n"
			continue
		}
		after, indent := 0, strings.Repeat(" ", addon.Content[0].Column-1)
		for k := 0; k < len(addon.Content); k += 2 {
			if key := addon.Content[k].Value; key == "ref" || key == "zipUri" {
				after = addon.Content[k+1].Line
			}
		}
		if line := lines[after-1]; !strings.HasSuffix(line, "\n") {
			lines[after-1] = line + "\n"
		}
		lines = slices.Insert(lines, after, indent+"checksum: "+sums[i]+"\n")
	}
	updated := []byte(strings.Join(lines, ""))

	// Read it back before anything is saved.
	var c Config
	if err := yaml.Unmarshal(updated, &c); err != nil || len(c.Addons) != len(sums) {
		return nil, fmt.Errorf("the checksums can't be added to this file's layout")
	}
	for i := range sums {
		if c.Addons[i].Checksum != sums[i] {
			return nil, fmt.Errorf("the checksums can't be added to this file's layout")
		}
	}
	return updated, nil
}

func value(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}
