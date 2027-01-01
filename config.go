package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Config is odoo-cli.yaml. Keys it doesn't know are ignored,
// so that a file can be used with older and newer versions.
type Config struct {
	Path   string  `yaml:"externalAddonsPath"`
	Addons []Addon `yaml:"externalAddons"`
}

// Addon is one entry of externalAddons.
type Addon struct {
	Name   string `yaml:"name"`
	Source string `yaml:"source"` // Github, Gitlab or ZipURI

	// Github and Gitlab
	Owner      string `yaml:"owner"`
	Repo       string `yaml:"repo"`
	Ref        string `yaml:"ref"`
	PathInRepo string `yaml:"pathInRepo"`

	// Gitlab
	GitlabURI string `yaml:"gitlabUri"` // https://gitlab.com when empty
	Private   bool   `yaml:"private"`   // send GITLAB_TOKEN

	// ZipURI
	ZipURI    string `yaml:"zipUri"`
	PathInZip string `yaml:"pathInZip"`

	// Checksum of the addon's files (see treeChecksum). Optional.
	Checksum string `yaml:"checksum"`
}

func loadConfig(file string) (*Config, []byte, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, err
	}
	var c Config
	if err := yaml.Unmarshal(raw, &c); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", file, err)
	}
	if c.Path == "" {
		return nil, nil, fmt.Errorf("%s: externalAddonsPath is missing", file)
	}
	if c.Addons == nil { // an empty list, [], is fine
		return nil, nil, fmt.Errorf("%s: externalAddons is missing", file)
	}
	var errs []error
	for i := range c.Addons {
		if err := c.Addons[i].validate(); err != nil {
			errs = append(errs, fmt.Errorf("%s: addon %d (%s): %w", file, i+1, c.Addons[i].Name, err))
		}
	}
	return &c, raw, errors.Join(errs...)
}

func (a *Addon) validate() error {
	required := map[string]string{"name": a.Name}
	switch a.Source {
	case "Github", "Gitlab":
		required["owner"], required["repo"] = a.Owner, a.Repo
		required["ref"], required["pathInRepo"] = a.Ref, a.PathInRepo
	case "ZipURI":
		required["zipUri"], required["pathInZip"] = a.ZipURI, a.PathInZip
	default:
		return fmt.Errorf("source is %q, it must be Github, Gitlab or ZipURI", a.Source)
	}
	for _, key := range []string{"name", "owner", "repo", "ref", "pathInRepo", "zipUri", "pathInZip"} {
		if value, ok := required[key]; ok && value == "" {
			return fmt.Errorf("%s is missing", key)
		}
	}
	if a.Name != filepath.Base(a.Name) || !filepath.IsLocal(a.Name) || a.Name == "." {
		return fmt.Errorf("name %q can't be used as a folder name", a.Name)
	}
	if !filepath.IsLocal(a.dir()) {
		return fmt.Errorf("path %q points outside the archive", a.dir())
	}
	if a.Checksum != "" && !strings.HasPrefix(a.Checksum, checksumPrefix) {
		return fmt.Errorf("checksum must start with %q", checksumPrefix)
	}
	_, err := a.url()
	return err
}

// dir is the addon's folder inside the archive.
func (a *Addon) dir() string {
	if a.Source == "ZipURI" {
		return path.Clean(a.PathInZip)
	}
	return path.Clean(a.PathInRepo)
}

// url is where the archive is. It never holds the token.
func (a *Addon) url() (string, error) {
	base, file := "", ""
	switch a.Source {
	case "ZipURI":
		base = a.ZipURI
	case "Github":
		base = "https://github.com"
		file = fmt.Sprintf("/%s/%s/archive/%s.zip", a.Owner, a.Repo, a.Ref)
	case "Gitlab":
		base = strings.TrimRight(a.GitlabURI, "/")
		if base == "" {
			base = "https://gitlab.com"
		}
		file = fmt.Sprintf("/%s/%s/-/archive/%s/%s-%s.zip", a.Owner, a.Repo, a.Ref, a.Repo, a.Ref)
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("the address must start with https:// or http://")
	}
	u.Path += file
	return u.String(), nil
}

// needsToken says if GITLAB_TOKEN is sent for this addon.
func (a *Addon) needsToken() bool { return a.Source == "Gitlab" && a.Private }

// origin is a short description for messages.
func (a *Addon) origin() string {
	if a.Source == "ZipURI" {
		return withoutQuery(a.ZipURI)
	}
	ref := a.Ref
	if len(ref) == 40 {
		ref = ref[:10]
	}
	return a.Owner + "/" + a.Repo + "@" + ref
}

func withoutQuery(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return "(unreadable address)"
	}
	u.RawQuery, u.User, u.Fragment = "", nil, ""
	return u.String()
}
