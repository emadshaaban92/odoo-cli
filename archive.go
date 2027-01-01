package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// extract writes the addon's folder from the archive to dest.
//
// It keeps each file's time and leaves out empty
// folders, and a symbolic link becomes a small file that holds its target.
func extract(archive string, a *Addon, dest string) error {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()

	prefix := ""
	if a.Source != "ZipURI" {
		if prefix, err = topFolder(r.File); err != nil {
			return err
		}
	}
	if dir := a.dir(); dir != "." {
		prefix += dir + "/"
	}

	found := false
	for _, f := range r.File {
		rel, ok := strings.CutPrefix(f.Name, prefix)
		if !ok || rel == "" || strings.HasSuffix(rel, "/") {
			continue
		}
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("the archive holds an unsafe path: %q", f.Name)
		}
		if err := extractFile(f, filepath.Join(dest, rel)); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
		found = true
	}
	if !found {
		return fmt.Errorf("there is no folder %q in the archive", a.dir())
	}
	return nil
}

// topFolder is the one folder, with its slash, that GitHub and GitLab put
// everything in. Its name isn't always repo-ref: GitHub drops the v of a tag
// such as v1.0, and both change the slashes of a branch name.
func topFolder(files []*zip.File) (string, error) {
	top := ""
	for _, f := range files {
		name, _, ok := strings.Cut(f.Name, "/")
		if !ok || (top != "" && name+"/" != top) {
			return "", fmt.Errorf("the archive doesn't have one top folder")
		}
		top = name + "/"
	}
	return top, nil
}

func extractFile(f *zip.File, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o775); err != nil {
		return err
	}
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o664)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	modified := dosTime(f.ModifiedDate, f.ModifiedTime)
	return os.Chtimes(dest, modified, modified)
}

// dosTime reads the zip's plain date as UTC, like odoo-cli always did.
// f.Modified can differ, because it prefers the optional extended time.
func dosTime(d, t uint16) time.Time {
	return time.Date(int(d>>9)+1980, time.Month(d>>5&0xf), int(d&0x1f),
		int(t>>11), int(t>>5&0x3f), int(t&0x1f)*2, 0, time.UTC)
}

// setModes gives every folder 775 and every file 664.
func setModes(root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			return os.Chmod(p, 0o775)
		case d.Type().IsRegular():
			return os.Chmod(p, 0o664)
		}
		return nil
	})
}

const checksumPrefix = "sha256:"

// treeChecksum covers the path and content of every file in a folder, and
// nothing else. The zip file itself isn't used, because GitHub and GitLab may
// compress the same commit differently later. The same value by hand:
//
//	find . -type f -printf '%P\0' | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum
//
// Python's compiled files are left out, because Odoo makes them while it runs.
func treeChecksum(root string) (string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == "__pycache__" {
			return filepath.SkipDir
		}
		if err == nil && d.Type().IsRegular() && filepath.Ext(p) != ".pyc" {
			var rel string
			rel, err = filepath.Rel(root, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		return "", err
	}
	slices.Sort(files)
	total := sha256.New()
	for _, rel := range files {
		sum, err := fileChecksum(path.Join(root, rel))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(total, "%s  %s\n", sum, rel)
	}
	return checksumPrefix + hex.EncodeToString(total.Sum(nil)), nil
}

func fileChecksum(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
