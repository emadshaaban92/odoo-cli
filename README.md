# odoo-cli

A small tool for Odoo projects that keep their addons in several repositories.

- It puts external addons from GitHub, GitLab or a zip file in place, from a
  list in `odoo-cli.yaml`.
- It works out which addons a deploy must install or update, so that the rest
  can be left alone.

It is one static binary. It doesn't need Python, git or unzip.

```
odoo-cli                     put every addon in externalAddonsPath
odoo-cli checksum [--write]  print each addon's checksum, or save them in odoo-cli.yaml
odoo-cli plan                print what a deploy would install and update
odoo-cli record              save the addons' checksums after a deploy, for plan
odoo-cli help                every option
```

## External addons

```yaml
externalAddonsPath: /home/odoo/extra-addons
externalAddons:
  - name: auth_oidc
    source: Github
    owner: OCA
    repo: server-auth
    ref: 0771ec76cd9f593acb3f1260fe4ed374c4c00522
    pathInRepo: auth_oidc
    checksum: sha256:...            # optional
  - name: my_addon
    source: Gitlab
    owner: my-group/addons
    repo: sales
    ref: v1.0
    pathInRepo: addons/my_addon
    gitlabUri: https://gitlab.example.com   # https://gitlab.com if left out
    private: true                           # sends GITLAB_TOKEN
  - name: another_addon
    source: ZipURI
    zipUri: https://example.com/addons.zip
    pathInZip: folder/another_addon
```

- `GITLAB_TOKEN` is sent in a header, and only to the server in `gitlabUri`.
- With a `checksum`, an addon whose files differ stops the run. After changing
  a `ref`, run `odoo-cli checksum --write`.
- Nothing changes unless every addon was downloaded and checked. A failed
  download is tried up to six times.
- Each addon's folder is replaced. Other folders stay, but everything in
  `externalAddonsPath` gets mode 775 (folders) or 664 (files).
- When a name is listed twice, the last one is used.
- A symbolic link in a repository becomes a small text file with its target.

## Plan

`plan` compares the addons on disk with the ones the database was last deployed
with. It only prints, and its database session is read-only:

```
Update (1):
  my_addon (changed)
Odoo also updates what depends on them (1):
  another_addon
Unchanged: 10
Command: odoo -u my_addon
```

It compares checksums of the files, so nobody has to raise a version number.
`record` saves them in the Odoo database, in the table `odoo_cli_addon`. Run it
after each deploy that worked. Backups hold the table too, so a restored copy
knows which addons it was made with.

- Any change to an addon's files counts, except Python's compiled files.
- Without a record, every installed addon is updated.
- After a change of Odoo's own version, everything is updated (`-u base`).
- Every addon on disk that isn't installed gets installed, unless it is in
  `ADDONS_IGNORED` or its manifest says `'installable': False`.

**Before you replace `odoo -i <all addons>` with a plan:** for an installed
addon, `-i` also resets its `noupdate="1"` records to what the code says, and
`-u` leaves them alone. So with a plan, changes that users made to such records
stay. A change to such a record in the code then needs a migration script.

## Build and test

```
go vet . && go test .
ODOO_CLI_TEST_DB=1 PGHOST=localhost PGUSER=postgres go test .   # with a Postgres server
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=1.0.0" .
```
