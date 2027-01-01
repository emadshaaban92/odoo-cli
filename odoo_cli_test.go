package main

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type entry struct {
	name, body string
	mode       os.FileMode
}

func makeZip(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		h.SetMode(e.mode)
		h.ModifiedDate, h.ModifiedTime = 40<<9|2<<5|3, 4<<11|5<<5|3 // 2020-02-03 04:05:06
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(e.name, "/") {
			f.Write([]byte(e.body))
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func repoZip(t *testing.T, top string) []byte {
	return makeZip(t,
		entry{top + "/", "", os.ModeDir | 0o755},
		entry{top + "/README.md", "r", 0o644},
		entry{top + "/addons/foo/__init__.py", "x=1\n", 0o644},
		entry{top + "/addons/foo/run.sh", "#!/bin/sh\n", 0o755},
		entry{top + "/addons/foo/link", "__init__.py", os.ModeSymlink | 0o777},
		entry{top + "/addons/foo/empty/", "", os.ModeDir | 0o755},
		entry{top + "/addons/foo/sub/é.txt", "é", 0o644},
		entry{top + "/addons/foobar/f", "f", 0o644})
}

// gitlab serves repoZip for every archive address, and counts the requests.
func gitlab(t *testing.T, handler func(http.ResponseWriter, *http.Request) bool) (string, *atomic.Int32) {
	t.Helper()
	count := new(atomic.Int32)
	body := repoZip(t, "repo-top")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if handler != nil && handler(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Write(body)
	}))
	t.Cleanup(s.Close)
	return s.URL, count
}

func addon(name, uri, ref, path, extra string) string {
	return "  - name: " + name + "\n    source: Gitlab\n    owner: group/sub\n    repo: r\n    ref: " + ref +
		"\n    pathInRepo: " + path + "\n    gitlabUri: " + uri + "\n" + extra
}

const private = "    private: true\n"

// runFetch runs odoo-cli without arguments in a folder that holds the config.
func runFetch(t *testing.T, addons string) (string, error) {
	t.Helper()
	old := firstDelay
	firstDelay = time.Millisecond
	t.Cleanup(func() { firstDelay = old })
	dir := t.TempDir()
	t.Chdir(dir)
	out := filepath.Join(dir, "extra-addons")
	write(t, filepath.Join(out, "myfoo", "stale"), "old")
	write(t, filepath.Join(out, "other", "f"), "keep")
	write(t, "odoo-cli.yaml", "externalAddonsPath: "+out+"\nexternalAddons:\n"+addons)
	return out, run(context.Background(), nil)
}

func write(t *testing.T, file, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// tree lists a folder as "mode path=content", one per line.
func tree(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		b.WriteString(info.Mode().String() + " " + rel)
		if info.Mode().IsRegular() {
			body, _ := os.ReadFile(p)
			b.WriteString("=" + strings.TrimSpace(string(body)))
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

const untouched = `drwxr-xr-x .
drwxr-xr-x myfoo
-rw------- myfoo/stale=old
drwxr-xr-x other
-rw------- other/f=keep
`

func TestFetch(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", "secret")
	uri, _ := gitlab(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/group/sub/r/-/archive/abc/r-abc.zip" || r.URL.RawQuery != "" {
			t.Errorf("asked for %s", r.URL)
		}
		if got := r.Header.Get(tokenHeader); got != "secret" {
			t.Errorf("token header is %q", got)
		}
		return false
	})
	out, err := runFetch(t, addon("myfoo", uri, "abc", "addons/foo", private))
	if err != nil {
		t.Fatal(err)
	}
	want := `drwxrwxr-x .
drwxrwxr-x myfoo
-rw-rw-r-- myfoo/__init__.py=x=1
-rw-rw-r-- myfoo/link=__init__.py
-rw-rw-r-- myfoo/run.sh=#!/bin/sh
drwxrwxr-x myfoo/sub
-rw-rw-r-- myfoo/sub/é.txt=é
drwxrwxr-x other
-rw-rw-r-- other/f=keep
`
	if got := tree(t, out); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
	info, _ := os.Stat(filepath.Join(out, "myfoo", "run.sh"))
	if got := info.ModTime().UTC().Format(time.DateTime); got != "2020-02-03 04:05:06" {
		t.Errorf("file time is %s", got)
	}
}

func TestLastOfSameNameWins(t *testing.T) {
	uri, _ := gitlab(t, nil)
	out, err := runFetch(t, addon("myfoo", uri, "abc", "addons/foo", "")+addon("myfoo", uri, "def", "addons/foobar", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := tree(t, filepath.Join(out, "myfoo")); got != "drwxrwxr-x .\n-rw-rw-r-- f=f\n" {
		t.Errorf("got\n%s", got)
	}
}

func TestSharedArchiveIsDownloadedOnce(t *testing.T) {
	uri, count := gitlab(t, nil)
	if _, err := runFetch(t, addon("a", uri, "abc", "addons/foo", "")+addon("b", uri, "abc", "addons/foobar", "")); err != nil {
		t.Fatal(err)
	}
	if count.Load() != 1 {
		t.Errorf("%d downloads", count.Load())
	}
}

func TestTriesAgain(t *testing.T) {
	var failures atomic.Int32
	uri, count := gitlab(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch failures.Add(1) {
		case 1:
			w.WriteHeader(http.StatusBadGateway)
		case 2: // cut off in the middle
			w.Header().Set("Content-Length", "1000")
			w.Write([]byte("PK"))
		case 3:
			w.Header().Set("Content-Type", "application/zip")
			w.Write([]byte("damaged"))
		default:
			return false
		}
		return true
	})
	if _, err := runFetch(t, addon("a", uri, "abc", "addons/foo", "")); err != nil {
		t.Fatal(err)
	}
	if count.Load() != 4 {
		t.Errorf("%d requests", count.Load())
	}
}

func TestFailureChangesNothingAndHidesToken(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", "secret")
	uri, count := gitlab(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.Contains(r.URL.Path, "signin"):
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>"))
		case strings.Contains(r.URL.Path, "gone"):
			w.WriteHeader(http.StatusNotFound)
		default:
			return false
		}
		return true
	})
	for name, test := range map[string]struct{ ref, path, extra, want string }{
		"sign-in page": {"signin", "addons/foo", "", "text/html"},
		"not found":    {"gone", "addons/foo", "", "404"},
		"no folder":    {"abc", "addons/nope", "", `no folder "addons/nope"`},
		"a file":       {"abc", "README.md", "", "no folder"},
		"checksum":     {"abc", "addons/foo", "    checksum: sha256:00\n", "checksum --write"},
	} {
		t.Run(name, func(t *testing.T) {
			count.Store(0)
			out, err := runFetch(t, addon("myfoo", uri, "abc", "addons/foo", private)+
				addon("last", uri, test.ref, test.path, private+test.extra))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error is %v", err)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Error("the token is in the error")
			}
			if got := tree(t, out); got != untouched {
				t.Errorf("got\n%s", got)
			}
			if count.Load() > 2 {
				t.Errorf("%d requests, but trying again can't help", count.Load())
			}
		})
	}
}

func TestTokenStaysOnItsServer(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", "secret")
	other, _ := gitlab(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get(tokenHeader) != "" {
			t.Error("the token went to another server")
		}
		return false
	})
	uri, _ := gitlab(t, func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, other+"/storage.zip", http.StatusFound)
		return true
	})
	if _, err := runFetch(t, addon("a", uri, "abc", "addons/foo", private)); err != nil {
		t.Fatal(err)
	}
	// An addon that isn't private never sends it.
	if _, err := runFetch(t, addon("a", other, "abc", "addons/foo", "")); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateNeedsToken(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", "") // so that it is restored afterwards
	os.Unsetenv("GITLAB_TOKEN")
	_, err := runFetch(t, addon("a", "https://gitlab.invalid", "abc", "addons/foo", private))
	if err == nil || !strings.Contains(err.Error(), "GITLAB_TOKEN must be set") {
		t.Fatalf("error is %v", err)
	}
}

func TestZipURI(t *testing.T) {
	uri, _ := gitlab(t, nil)
	out, err := runFetch(t, "  - {name: zz, source: ZipURI, zipUri: '"+uri+"/f.zip', pathInZip: repo-top/addons/foobar}\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := tree(t, filepath.Join(out, "zz")); got != "drwxrwxr-x .\n-rw-rw-r-- f=f\n" {
		t.Errorf("got\n%s", got)
	}
}

func TestUnsafeArchive(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.zip")
	body := makeZip(t, entry{"top/foo/../../../evil", "x", 0o644})
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "dest")
	a := &Addon{Source: "Github", PathInRepo: "foo"}
	if err := extract(file, a, dest); err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("error is %v", err)
	}
}

func TestBadConfig(t *testing.T) {
	for config, want := range map[string]string{
		"externalAddons: []":    "externalAddonsPath is missing",
		"externalAddonsPath: x": "externalAddons is missing",
		"externalAddonsPath: x\nexternalAddons: [{name: a, source: Foo}]":                                                 "must be Github",
		"externalAddonsPath: x\nexternalAddons: [{name: a, source: Github, owner: o, repo: r, pathInRepo: p}]":            "ref is missing",
		"externalAddonsPath: x\nexternalAddons: [{name: ../a, source: Github, owner: o, repo: r, ref: f, pathInRepo: p}]": "folder name",
		"externalAddonsPath: x\nexternalAddons: [{name: a, source: Github, owner: o, repo: r, ref: f, pathInRepo: ../p}]": "outside",
	} {
		file := filepath.Join(t.TempDir(), "c.yaml")
		write(t, file, config)
		if _, _, err := loadConfig(file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\ngives %v, not %q", config, err, want)
		}
	}
}

func TestAddresses(t *testing.T) {
	for want, a := range map[string]Addon{
		"https://github.com/OCA/web/archive/abc.zip":             {Source: "Github", Owner: "OCA", Repo: "web", Ref: "abc"},
		"https://gitlab.com/a/b/c/-/archive/abc/c-abc.zip":       {Source: "Gitlab", Owner: "a/b", Repo: "c", Ref: "abc"},
		"https://git.test/sub/a/c/-/archive/feat/x/c-feat/x.zip": {Source: "Gitlab", Owner: "a", Repo: "c", Ref: "feat/x", GitlabURI: "https://git.test/sub/"},
		"https://files.test/x.zip?key=1":                         {Source: "ZipURI", ZipURI: "https://files.test/x.zip?key=1"},
	} {
		if got, err := a.url(); got != want || err != nil {
			t.Errorf("got %s %v, want %s", got, err, want)
		}
	}
}

func TestChecksumWrite(t *testing.T) {
	uri, _ := gitlab(t, nil)
	out, err := runFetch(t, "# first\n"+addon("a", uri, "abc", "addons/foo", "")+"\n  # second\n"+
		addon("b", uri, "abc", "addons/foobar", "    checksum: sha256:"+strings.Repeat("0", 64)+"\n"))
	if err == nil {
		t.Fatal("a wrong checksum was accepted")
	}
	before, _ := os.ReadFile("odoo-cli.yaml")
	if err := run(context.Background(), []string{"checksum", "--write"}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile("odoo-cli.yaml")
	c, _, err := loadConfig("odoo-cli.yaml")
	if err != nil {
		t.Fatal(err)
	}
	sumA := "    checksum: " + c.Addons[0].Checksum + "\n"
	want := strings.Replace(string(before), "    ref: abc\n", "    ref: abc\n"+sumA, 1)
	want = strings.Replace(want, "sha256:"+strings.Repeat("0", 64), c.Addons[1].Checksum, 1)
	if string(after) != want {
		t.Errorf("got\n%s\nwant\n%s", after, want)
	}
	if err := run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	// The command in the comment of treeChecksum gives the same value.
	cmd := exec.Command("sh", "-c", `find . -type f -printf '%P\0' | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum`)
	cmd.Dir = filepath.Join(out, "a")
	shell, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := checksumPrefix + strings.Fields(string(shell))[0]; got != c.Addons[0].Checksum {
		t.Errorf("sha256sum gives %s, odoo-cli %s", got, c.Addons[0].Checksum)
	}
}

func TestUnknownCommand(t *testing.T) {
	if err := run(context.Background(), []string{"fetsh"}); err == nil {
		t.Error("accepted")
	}
}
