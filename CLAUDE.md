# Hydrascale

Hydrascale lets one Linux host join several Tailscale tailnets at the same time. The
daemon creates a network namespace per tailnet and runs a separate `tailscaled` inside
each. A reconciler loop drives the live host toward a declared YAML state. A DNS
forwarder resolves names across every tailnet.

The project is building **version 1.0**. Version 1.0 removes the desktop client, adds a
console that the daemon serves on the loopback address, and gives the operator control
over reachability — both the local rules the host enforces and the upstream policy each
control server holds.

Design lives in `docs/specs/`. Read `docs/specs/spec.md` and the relevant
`docs/specs/features/*.md` before you build a feature.

## Stack

- Go 1.26.12, standard library first. Eight direct dependencies. The build reaches the Go
  module proxy, and `go.sum` pins the hash of each dependency.
- Bubble Tea and Lip Gloss for the terminal interface.
- The console is a static single-page application with no build step. `go:embed` places
  `internal/ui/static` in the binary.
- The daemon is Linux-only. It does not build on macOS, because it uses `Pdeathsig`.

## Layout

| Path | Holds |
|---|---|
| `cmd/hydrascale` | The command line interface: `init`, `apply`, `serve`, `install`, `tui`. |
| `internal/reconciler` | The control loop. |
| `internal/namespaces` | Namespaces, veth pairs, and the firewall rules that setup writes. |
| `internal/access` | The local rule model and the chain that enforces it. |
| `internal/dns` | The unified resolver. |
| `internal/hostaccess` | Route and hosts-file propagation to the host. |
| `internal/api` | The HTTP server on the control socket and on loopback. |
| `internal/ui` | The console: `static/` plus its Go handlers and tests. |
| `internal/policy` | The Tailscale and Headscale policy clients. |
| `internal/session` | The reader of the sessions that the host holds now. |
| `internal/tui` | The terminal interface. |
| `internal/execx` | The command runner interface that tests replace. |

## Commands

```sh
go build ./...                 # build
go test ./...                  # unit and integration tests
go test -race ./...            # what continuous integration runs
go vet ./...                   # vet
gofmt -l .                     # must print nothing
govulncheck ./...              # dependency check
node --version                 # the test suite needs node
python3 --version              # the test suite needs python3
scripts/docs-build.sh          # build the documentation site into build/site
```

`scripts/docs-build.sh` needs `mkdocs`. Install it with
`pip install -r docs/site/requirements.txt`. The script runs `mkdocs build --strict`, so a
link to a missing page fails the build. The tests of `scripts/docs_build_test.go` follow
the gate rule below: a developer machine that holds no `mkdocs` skips them, and a gate
that holds no `mkdocs` fails.

The test suite needs `node` and `python3` as well as the Go tools.
`TestTheConsoleJavaScriptTestsPass` in `internal/ui/shell_test.go` runs the console
JavaScript tests of `internal/ui/jstest` with `node --test`. The console has no build step
and `internal/ui/package.json` names no dependency, so `node` alone is enough. The test
reads the count from the run and fails when the count falls below the constant
`minimumConsoleJavaScriptTests`, so no document records the count.

`TestTheSpecificationRendererTestsPass` in `docs/specs/render_spec_test.go` runs
`docs/specs/render-spec-test.py` with `python3`. That file tests the renderer that writes
`docs/specs/spec.html`, which is the published form of the specification. The test reads
the count from the run and fails when the count falls below the constant
`minimumRendererTests`.

A developer machine that holds no `node` skips the console tests, and a machine that
holds no `python3` skips the renderer tests. A gate that holds no `node`, or no `python3`,
fails, because a silent loss of these tests reads exactly like success. The environment variable `CI`
marks a gate, and GitHub Actions sets it. The test host gate exports `HYDRASCALE_GATE`,
which marks a gate the same way.

Run the daemon on the test host rather than on a developer machine. Use the
`verify-on-phobos` skill; it builds, deploys, and rolls back.

## Conventions

### Commands to the host

Never call `exec.Command` directly in `internal/`. Call the `execx.Runner` that the
package holds. A test replaces the runner and asserts the exact argument list. A direct
call is untestable and it is rejected in review.

### Firewall

The daemon has two firewall backends (#490, `docs/specs/features/19-nftables-backend.md`).
The key `firewall_backend` selects one. The values are `iptables` and `nftables`, and the
default is `iptables`. The loader rejects any other value. The daemon reads the key once at
start, and a change takes effect at a restart. `GET /api/status` reports the value in
`access.backend`.

With `nftables`, the daemon runs a preflight check before it writes a rule. The check runs
`nft --version` and `nft -c -f -`, and a failure stops the start with a message. The daemon
never falls back to `iptables`.

With `nftables`, `hydrascale serve` and `hydrascale init` refuse to start in two cases. The
first case: another table holds a base chain on the hook `forward` with the policy `drop`,
for example `ip filter FORWARD` that Docker keeps. The second case: host access is on for a
tailnet, a base chain on the hook `input` of another table jumps to `ts-input`, and
`ts-input` holds a drop rule. Each message names the chain and the remedies. For the first case, the remedies are: set the
Docker key `firewall-backend` to `nftables` (or change the policy of the other program),
or set `firewall_backend: iptables`. For the second case, the remedies are: run
`tailscale set --netfilter-mode=nodivert` on the host `tailscaled`, give the host the node
attribute `disable-linux-cgnat-drop-rule`, or set `firewall_backend: iptables`. The message does not name `iptables -P FORWARD ACCEPT`. After
a switch of Docker to `nftables`, Docker keeps the policy `drop` of `FORWARD`, so the
operator runs `iptables -P FORWARD ACCEPT` to clear the first refusal.

**The `iptables` backend.** The daemon owns the chains `HYDRASCALE-FWD` and
`HYDRASCALE-OUT`, and one jump rule into each of `FORWARD` and `INPUT`. It writes no other
rule. It inserts the jump at position 1, which the operator decided on 2026-08-05. The
position is not stable, because `ts-forward`, `DOCKER-USER` and `DOCKER-FORWARD` each take
position 1 after the daemon starts. The reconciler therefore reads the position on each
tick, records the event `access.jump_displaced` when the position changes, and writes the
jump rule again when the parent chain holds none. It moves no rule of the operator.

**The `nftables` backend.** The daemon owns the table `inet hydrascale` on the host and in
each namespace, and it changes no other table. It writes the table with `nft -f` in one
transaction and reads it back with `nft -j list table`. The filter chains have the priority
`-10`, so they run before the filter chains of Docker and of `iptables-nft`. An `accept` in
one table does not stop a `drop` in another table, so the local rules drop the traffic that
they do not allow. The table holds no jump rule, so the daemon records no
`access.jump_displaced`. It records `access.foreign_drop` when a table of another program
holds a base chain with the policy `drop` on the hook `forward` or `input`. Each namespace
`tailscaled` starts with `TS_DEBUG_FIREWALL_MODE=nftables`. A table name does not identify the
mode of `tailscaled`, because Tailscale and `iptables-nft` write the same table names. A rule
with an `xt` expression comes from `iptables-nft`. The specification is
`docs/specs/features/19-nftables-backend.md`.

### Errors

Return an error. A best-effort operation that fails silently is a defect. When a cleanup
step fails, continue the remaining steps, collect the errors, and return them together.

### Validation

Every mutating route validates its whole request body before it changes anything. A
failure returns HTTP 400 and the body `{"error": "<message>"}`. Reject a bad value; never
correct it silently.

### Secrets

An auth key, an OAuth client secret, and a Headscale API key never reach the log, never
reach a control API response, and never enter the configuration file. They live in
`/etc/hydrascale/secrets.yaml` at mode `0600`, or in an environment variable.

A placeholder key in a test holds one part after the type, for example
`tskey-auth-kNotARealKey000000`. GitHub secret scanning reports a placeholder with two
parts, for example `tskey-auth-<part>-<part>`, as a real key.

### The console

The console is dark only, because the brand is dark only. Use the accent colour for one
thing per view: the affirmative action, or the current selection, or an allowed path.
Show a state as a coloured dot and a lowercase word. Render every machine value in the
mono typeface and every sentence in the sans typeface. Draw no denied path — absence is
the denial. Use no emoji. Make no request to another host.

### Commits and branches

Branch from `dev` and open a pull request into `dev`. Never commit to `main`; `main`
equals the last release. Write a commit subject in the imperative, 72 characters or
fewer.

### Writing

Every document, issue, comment, and code comment uses Simplified Technical English.
`.claude/rules/ste.md` holds the standard. `README.md` is the one exception: it
uses the voice of the operator, and `features/15-readme-slim.md` holds its rules. The controlled vocabulary is the `## Terms`
table in `docs/specs/spec.md`. Read it before you write a domain word.

### This repository is public

Commit no secret, no private development note, and no planning artifact that is not part
of `docs/specs/`. `scripts/check-hygiene.sh` enforces this and continuous integration
runs it.
