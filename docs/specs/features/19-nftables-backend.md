---
id: nftables-backend
feature: The native nftables backend — the daemon writes its firewall rules with nft
epic: "Epic 18: The native nftables backend"
status: built
issues: [515, 516, 517, 518, 519, 520, 521]
mockups: []
---

## Purpose

This is a delta feature. It adds a second firewall backend under the rules that
`features/05-reachability-model.md`, `features/17-published-ports.md`, and
`features/00-foundation.md` describe. It changes no rule of the `iptables` backend.

The daemon writes every firewall rule through `iptables` and `ip6tables`. On a current
distribution these commands are the compatibility layer `iptables-nft`. The layer translates
each rule into nftables objects, and the operator must keep its userspace tools installed.
Issue #490 asked for a native backend. The operator accepted the design in the comment of
2026-12-13 on that issue, and chose `nft -f` over the Go library `github.com/google/nftables`.

The backend adds one second path for the same rules. The operator selects it in the
configuration file. The default stays `iptables`, so no host changes behaviour when the
operator upgrades.

The design makes four commitments:

- The daemon owns one complete table, `inet hydrascale`, on the host and in each namespace.
  It changes no other table.
- The daemon writes the table with `nft -f` in one transaction, and it reads the table back
  with `nft -j list table`. This keeps the test method of the `iptables-restore` writer,
  and it adds no Go dependency.
- The base chains run before the filter priority of Docker and of `iptables-nft`. An
  `accept` in one table does not stop a `drop` in another table, so the local rules of the
  daemon drop the traffic that they do not allow.
- Each `tailscaled` in a namespace starts with `TS_DEBUG_FIREWALL_MODE=nftables`, so a
  namespace holds no iptables rule of Tailscale.

## Decisions

The operator decided these points in the comment of 2026-12-13 on issue #490:

- The daemon offers native nftables as a second backend that the operator selects in the
  configuration file. `iptables-nft` stays the default for now.
- The daemon writes with `nft -f` and reads with `nft -j list table`. It does not use
  `github.com/google/nftables`.
- The daemon owns the table `inet hydrascale`, and the table holds every rule of the
  backend.

The operator answered "Accept all" on 2026-12-13, to the nine open questions of the first
draft. Each answer is a decision:

- The key is named `firewall_backend`.
- The filter chains have the priority `-10`.
- The minimum versions `nft` 0.9.8 and Linux 5.10 are provisional. Sub-issue A measures the
  real floor on the test host and replaces the numbers.
- A change of the key takes effect at a restart only. The daemon has no switch on a reload.
- A failed preflight check of the `nftables` backend stops the daemon with a clear error.
  The daemon never falls back to `iptables`.
- The event `access.tailscaled_mode` only records the condition. It does not stop the start
  of a namespace.
- The names of the three new events all start with `access.`: `access.foreign_drop`,
  `access.tailscaled_mode`, and `access.backend_switched`.
- The daemon reports a foreign table only for a base chain with the policy `drop`. It does
  not report a `drop` rule under the policy `accept`.
- The console shows the backend as one line in the access view, in addition to the status
  field `access.backend`.

The operator decided this point on 2026-12-13, after the test host check of #516 measured
that the policy `drop` of `ip filter FORWARD` drops tailnet traffic even when
`inet hydrascale` accepts it. The operator answered "Refuse + guide":

- With the backend `nftables`, the daemon refuses to start while another table holds a base
  chain on the hook `forward` with the policy `drop`. The message names the table and the
  chain, and it names the two remedies.
- A drop on the hook `input` does not stop the start. The event `access.foreign_drop`
  reports it.
- After the start, a new foreign drop on the hook `forward` does not stop the daemon. The
  event `access.foreign_drop` reports it, and its message names the remedies.
- The daemon writes no rule outside its own table.

The test host check of #517 measured a second case of the same cause. A host that runs its
own `tailscaled` in the netfilter mode `on` has a base chain `ip filter INPUT` that jumps to
the chain `ts-input`. The rule `ip saddr 100.64.0.0/10 iifname != "tailscale0" drop` of that
chain drops the reply that a namespace sends to the host, even when `inet hydrascale`
accepts it. The operator answered "Refuse + guide", the same as for the Docker case:

- With the backend `nftables` and host access on for at least one tailnet, the daemon
  refuses to start while a base chain on the hook `input` in another table jumps to the
  chain `ts-input`. The message names the chain and two remedies: run
  `tailscale set --netfilter-mode=nodivert` on the host `tailscaled`, or set
  `firewall_backend: iptables` in Hydrascale.
- With host access off for every tailnet, the daemon starts, because a reply never reaches
  the host.
- After the start, a new hook of `ts-input` does not stop the daemon. The event
  `access.foreign_drop` reports it with the remedies. The decision adds no new event.

## User stories

- As an operator of a host with no `iptables` userspace tools, I want the daemon to write
  its rules with `nft`, so that I install no compatibility package.
- As an operator, I want to select the backend in one key, so that I move a host to
  nftables when I choose and not when I upgrade.
- As an operator who runs Docker, I want the tailnet traffic to work with each Docker
  firewall backend, so that a change in Docker does not cut a tailnet.
- As an operator, I want an event when a table of another program can drop tailnet
  traffic, so that I find the cause without reading the whole ruleset.
- As an operator, I want to change the backend and to see the old rules leave, so that two
  firewalls never hold the same rule for long.

## Functional requirements

### The key

- **FR-nft-1** — The configuration key `firewall_backend` selects the firewall backend of
  the daemon.
- **FR-nft-2** — The key accepts the values `iptables` and `nftables`. The key defaults to
  `iptables`, and an absent key means `iptables`.
- **FR-nft-3** — The daemon rejects any other value when it loads the file. The message
  names the key and the value, and it lists the two valid values. The loader stops at the first
  failure of the file and reports that failure.
- **FR-nft-4** — With `firewall_backend: iptables`, the daemon writes the rules that
  `features/05-reachability-model.md` and `features/17-published-ports.md` state, and it
  writes no nftables object.
- **FR-nft-5** — `GET /api/status` carries the value in the field `access.backend`.
- **FR-nft-6** — A change of the key takes effect when the daemon starts. The daemon reads
  the key once, and it reads no change of the key while it runs. The daemon has no switch on a reload.
  A reload that finds a changed key keeps the running backend and records the event
  `access.backend_reload_ignored`, which states that a restart applies the change.

### The preflight check

- **FR-nft-7** — With `firewall_backend: nftables`, the daemon needs the program `nft` in
  `PATH`, and it needs no `iptables` program. With `iptables`, the daemon needs no `nft`.
  `hydrascale init` checks the program that the selected backend needs.
- **FR-nft-8** — The daemon runs a preflight check before it writes a rule. The check runs
  `nft --version` and then `nft -c -f -` on the text of the host table. The option `-c`
  checks the file against the kernel and changes nothing.
- **FR-nft-9** — The preflight check fails when `nft` is absent, when its version is older
  than the minimum version, or when the check returns an error. The minimum is `nft` 0.9.4
  and Linux 5.15. Sub-issue A measured these numbers on 2026-12-13: `nft` 0.9.3 passes
  `nft -c -f -` but its Alpine 3.11 build has no JSON support, `nft` 0.9.4 passes both,
  and Linux 5.15 is the oldest kernel that the project tested. Versions below the minimum
  are untested.
- **FR-nft-10** — When the preflight check fails, the daemon refuses to start. The message
  names the missing program, the version that it found, or the output of `nft`. The daemon
  never falls back to `iptables`.

### The table

- **FR-nft-11** — The daemon owns one table `inet hydrascale` on the host and one table
  `inet hydrascale` in each namespace. The family `inet` holds IPv4 and IPv6 in one table.
- **FR-nft-12** — The daemon never adds a rule to, flushes, or deletes a table that it does
  not own. It never runs `nft flush ruleset` or `nft delete table` on another name.
- **FR-nft-13** — The host table holds four base chains. The first column of the table in
  `Interfaces` states each type, hook, and priority.
- **FR-nft-14** — A base chain of the host table that sits on the hook `forward` or
  `input` has the policy `accept`. A packet that is not tailnet traffic therefore passes the
  chain with no verdict, as it passes `HYDRASCALE-FWD` and `HYDRASCALE-OUT` today.
- **FR-nft-15** — The filter chains have the priority `-10`. Docker and `iptables-nft` write
  their filter chains with priority `0`, so the chains of the daemon run first.
- **FR-nft-16** — The namespace table holds two base chains, `prerouting` of type `nat` at
  `dstnat` and `postrouting` of type `nat` at `srcnat`. It holds no filter chain.

### The write and the read

- **FR-nft-17** — The daemon writes a table with `nft -f -` and sends the text on standard
  input. The text opens with `add table inet hydrascale` and `flush table inet hydrascale`,
  and then it defines each chain and each rule. The kernel applies the whole text as one
  transaction.
- **FR-nft-18** — A write that fails leaves the previous table in place, because the
  transaction does not apply in part. The daemon records `access.write_failed` with the
  output of `nft`.
- **FR-nft-19** — The daemon reads a table with `nft -j list table inet hydrascale`, and it
  parses the JSON. It never parses the text output.
- **FR-nft-20** — Each chain of a table starts with one marker rule. The marker rule is a
  `counter` statement with the comment `hydrascale:<fingerprint>`, because `nft` rejects a
  rule that holds a comment and no statement. The fingerprint is a hash of the compiled
  rule set. The daemon writes a table only when the fingerprint of a chain differs from the
  compiled one, or when a chain is absent. FR-access-17 holds for this backend.
- **FR-nft-21** — The daemon removes a table only as a whole, with
  `delete table inet hydrascale`. It never deletes a single rule of the table.
- **FR-nft-22** — Each command of the namespace table runs as
  `ip netns exec <namespace> nft ...` through `execx.Runner`. A test replaces the runner and
  asserts the exact argument list and the exact text on standard input.

### The local rules

- **FR-nft-23** — The compiler of the local rules produces the same reachability for this
  backend as for `iptables`. A rule set allows the same paths and denies the same paths
  with each backend.
- **FR-nft-24** — After the marker rule and the rules of FR-nft-33 and FR-nft-69, the chain
  `forward` holds `ct state established,related accept`. The chain `input` holds the same
  rule after its marker rule.
- **FR-nft-25** — Each rule `from: <tailnet>, to: <tailnet>` and each rule
  `from: <tailnet>, to: internet` compiles into one rule of `forward` for each port entry, with the
  verdict `accept`. The rule matches the veth device with `iifname` and `oifname`. A rule
  with an empty port list compiles into one rule with no port match.
- **FR-nft-26** — Each rule `from: <tailnet>, to: host` compiles into one rule of `input`
  with the verdict `accept`, and the rule matches the veth device with `iifname`. A rule
  with ports follows FR-nft-25a.
- **FR-nft-25a** — A port entry `tcp/22` compiles into the match `tcp dport 22`. An entry
  `udp/53` compiles into `udp dport 53`. A range `tcp/20-30` compiles into `tcp dport
  20-30`. The compiler writes one rule for each entry, as the `iptables` backend does.
- **FR-nft-27** — The destination `internet` excludes the ranges `10.0.0.0/8`,
  `172.16.0.0/12`, `192.168.0.0/16`, `169.254.0.0/16`, and `127.0.0.0/8`, and it excludes
  `fc00::/7`, `fe80::/10`, `::1/128`, and each host prefix of FR-access-31. The rule holds
  one anonymous set, `ip daddr != { ... }` for IPv4 and `ip6 daddr != { ... }` for IPv6.
- **FR-nft-28** — In `enforce`, the chain `forward` ends with `iifname "vh*" drop` and
  `oifname "vh*" drop`. The chain `input` ends with `iifname "vh*" drop`. A packet that no
  rule allows therefore never reaches a table of another program as an accepted packet.
  FR-nft-14 keeps the traffic that uses no veth device out of these drops.
- **FR-nft-29** — In `observe`, each of these drops becomes two rules. The first is
  `limit rate 60/minute log prefix "hydrascale-would-deny: "`, and the second is `accept`.
  The log prefix and the rate equal the values of the `iptables` backend.
- **FR-nft-30** — The chain `input` accepts the DNS forwarder address for each namespace
  device on `udp` and `tcp`, without a local rule, as FR-access-14 states for `iptables`.
  The rule matches `ip daddr`, so the accept is IPv4 only. The `iptables` backend writes no
  DNS rule in the IPv6 chain, because a namespace reaches the forwarder over IPv4.
- **FR-nft-31** — The chain `input` accepts neighbour solicitation and neighbour
  advertisement from each namespace device. The two ICMPv6 types are `nd-neighbor-solicit`
  and `nd-neighbor-advert`.
- **FR-nft-32** — The chain `forward` accepts a packet that the listen forward rule
  changed, before any rule of the operator: `oifname <device> udp dport <port> ct status
  dnat accept`. FR-access-44 holds for this backend.
- **FR-nft-33** — For each guarded upstream device of FR-access-39, the chain `forward`
  drops `meta nfproto ipv6 iifname <upstream> oifname != "vh*"`. The rule sits before the
  rule of FR-nft-69. The `iptables` backend writes this guard in the IPv6 chain only, so the
  match `meta nfproto ipv6` keeps the IPv4 traffic of the upstream device out of the drop.
- **FR-nft-69** — The chain `forward` holds the rule `iifname != "vh*" oifname != "vh*"
  return` after the marker rule and the guard rules. The rule sends a packet that touches no
  namespace device to the policy `accept` of the chain. It replaces the `iptables` rule
  `! -i vh+ ! -o vh+ -j RETURN`, and it keeps the container traffic and the subnet route
  traffic of the operator outside the daemon table. The chain `input` holds no such rule,
  because FR-nft-28 drops on the device of a namespace alone.

### The NAT rules

- **FR-nft-34** — The chain `postrouting` of the host table holds one rule per namespace,
  `ip saddr <namespace address> masquerade`. This replaces
  `-t nat -A POSTROUTING -s <address> -j MASQUERADE`.
- **FR-nft-35** — When the namespace holds the IPv6 path, the same chain holds
  `ip6 saddr <prefix> masquerade`. This is NAT66 of FR-access-33.
- **FR-nft-36** — The chain `prerouting` of the host table holds one rule per namespace
  for the listen port: `iifname != "vh*" fib daddr type local udp dport <port> dnat ip to
  <address>:<port>`. It holds the same rule with `dnat ip6 to` for IPv6. The rule matches a
  packet for an address of the host only, as FR-access-43 states.
- **FR-nft-37** — The chain `postrouting` of the namespace table holds
  `ip saddr <range> oifname "tailscale0" masquerade`.
- **FR-nft-38** — The chain `prerouting` of the namespace table holds the two DNS rules
  `iifname <veth> udp dport 53 dnat ip to 100.100.100.100:53` and the same rule with `tcp`.
- **FR-nft-39** — The chain `prerouting` of the namespace table holds one rule per
  published port and per address family: `iifname "tailscale0" <protocol> dport <port>
  dnat ip to <host veth address>:<port>`, and the same rule with `dnat ip6 to`.
  FR-publish-7 to FR-publish-14 hold for this backend.
- **FR-nft-40** — The daemon writes the rules of FR-nft-34 to FR-nft-39 in the same
  transaction as the filter chains of the same table. The `nft` backend therefore has no
  `-C` check and no `-A` append.
- **FR-nft-41** — On each host access sync, the daemon rewrites the namespace table when it
  differs from the compiled table. A published port that the configuration no longer names
  leaves the table within one tick.

- **FR-nft-68** — The rewrite of the whole table replaces `ReapStaleRules`. A rule for a
  veth device that is gone leaves with the next write, because the compiler names only the
  devices of the live namespaces. The `nftables` backend therefore does not run
  `ReapStaleRules`.
- **FR-nft-70** — `RemoveLegacyForwardRules` removes `iptables` rules that version 0.9 wrote
  into `FORWARD`. With the backend `nftables`, the daemon runs it at start only when the
  program `iptables` is in `PATH`. A host with no `iptables` program holds no such rule, and
  the daemon records no error for the skipped step.

### Docker and other programs

- **FR-nft-42** — The daemon sets `net.ipv4.ip_forward` on each tick with both backends and
  records `access.host_forwarding`, as issue #494 states. The nftables backend writes no
  sysctl.
- **FR-nft-43** — The daemon reads the whole ruleset with `nft -j list ruleset` on each
  tick. The command changes nothing.
- **FR-nft-44** — A table of another program has a **foreign drop** when it holds a base
  chain on the hook `forward` or on the hook `input` with the policy `drop`. A table
  written by `iptables-nft` counts, because `nft` lists it.
  A `drop` rule under the policy `accept` is not a foreign drop, and the daemon does not
  report it.
- **FR-nft-45** — The daemon records the event `access.foreign_drop` when the set of foreign
  drops changes. The event names the family, the table, the chain, the hook, the priority,
  and the policy of each foreign drop. The daemon records no event on a tick that changes
  nothing.
- **FR-nft-46** — With the backend `nftables`, the daemon never records
  `access.jump_displaced`, because the daemon table holds no jump rule. The field
  `access.jump_position` of `GET /api/status` is `null`.
- **FR-nft-71** — With the backend `nftables`, `hydrascale serve` and `hydrascale init`
  read the whole ruleset before they write a rule. If a base chain on the hook `forward` in
  a table other than `inet hydrascale` has the policy `drop`, the command refuses to start.
  The message names the family, the table, and the chain. It also names two remedies: set
  the Docker key `firewall-backend` to `nftables` (or change the policy of the other
  program), or set `firewall_backend: iptables` in Hydrascale. A drop on the hook `input`
  does not stop the start. The check writes no rule.
- **FR-nft-72** — The message of the event `access.foreign_drop` names the same two
  remedies as FR-nft-71.
- **FR-nft-73** — With the backend `nftables` and host access on for at least one tailnet,
  `hydrascale serve` and `hydrascale init` refuse to start while a base chain on the hook
  `input` in a table other than `inet hydrascale` has a rule that jumps or goes to a chain
  `ts-input` that holds a drop rule. The message names the family, the table, and the chain
  of the hook. It also names three remedies: run `tailscale set --netfilter-mode=nodivert` on
  the host `tailscaled`, give the host the node attribute `disable-linux-cgnat-drop-rule`, or
  set `firewall_backend: iptables` in Hydrascale. A table that holds the chain `ts-input` and
  no such jump does not stop the start. A chain `ts-input` with no drop rule does not stop
  the start either. A start with host access off
  for every tailnet does not stop either.
- **FR-nft-74** — The event `access.foreign_drop` also reports a hook of `ts-input` when
  host access is on for at least one tailnet. The message names the hook and the two
  remedies of FR-nft-73. The event does not stop the daemon.
- **FR-nft-47** — The daemon changes no table, no chain, and no rule of another program. It
  does not remove the leftover jump `-A FORWARD -j DOCKER-USER` and it does not change a
  policy of `iptables`.

### The Tailscale firewall mode

- **FR-nft-48** — With the backend `nftables`, the daemon starts the `tailscaled` of each
  namespace with `TS_DEBUG_FIREWALL_MODE=nftables` in the environment of the child. The
  environment holds no other new variable.
- **FR-nft-49** — With the backend `iptables`, the daemon sets no `TS_DEBUG_FIREWALL_MODE`.
  The `tailscaled` of a namespace keeps its default.
- **FR-nft-50** — When `tailscaled` reaches the state `Running`, the daemon reads the
  namespace with `ip netns exec <namespace> nft -j list ruleset`. When no rule of a chain
  `ts-*` is a native nftables rule, the daemon records the event `access.tailscaled_mode`
  with the tables that it found. The daemon continues, because the table
  `inet hydrascale` does not depend on the mode of `tailscaled`. The daemon records the
  event once for each namespace and each start of its `tailscaled`. When the namespace holds no chain `ts-*`,
  the daemon records the event after three checks of `Running` in a row, because
  `tailscaled` can report `Running` before it writes its chains.
- **FR-nft-51** — The daemon reads the ruleset of the namespace and never writes a table of `tailscaled`. The
  sub-issue of FR-nft-50 records the table names that the pinned Tailscale version writes.

### The tables that the pinned Tailscale writes

The test host `mars` runs Tailscale 1.106.5 (`tailscaled --version`), with nft 1.0.9. The
worker started `tailscaled` with `TS_DEBUG_FIREWALL_MODE=nftables` and read the namespace
`ns-havoc` on 2026-12-13.

In the mode `nftables`, `tailscaled` writes no table of its own. It writes its chains into
the tables that `iptables-nft` uses, with the same names. `ip nat`, `ip filter`,
`ip6 filter`, and `ip6 nat` each hold the chains `ts-postrouting`, `ts-forward`, and
`ts-input`. The mode `iptables-nft`
writes the same table names, so the names do not tell the two modes apart.

The rules tell them apart. `iptables-nft` writes the targets `MARK` and `MASQUERADE` as
`xt` expressions. In the mode `nftables`, `tailscaled` writes the expressions `mangle` and
`masquerade`, and no rule holds an `xt` expression. The daemon reads
`nft -j list ruleset` and uses this difference. The test `tailscaled_mode_test.go` holds
both forms.

`ip netns exec ns-havoc nft list tables`, with `TS_DEBUG_FIREWALL_MODE=nftables`:

```
table ip nat
table ip filter
table ip6 filter
table ip6 nat
table ip mangle
table ip6 mangle
```

`ip netns exec ns-havoc nft list chain ip filter ts-forward`, with the same variable:

```
table ip filter {
	chain ts-forward {
		iifname "tailscale0*" counter packets 0 bytes 0 meta mark set meta mark & 0xff04ffff | 0x00040000
		meta mark & 0x00ff0000 == 0x00040000 counter packets 0 bytes 0 accept
		oifname "tailscale0*" ip saddr 100.64.0.0/10 counter packets 0 bytes 0 drop
		oifname "tailscale0*" counter packets 0 bytes 0 accept
	}
}
```

Without the variable, the same chain holds `-j MARK --set-xmark` as an `xt` expression,
and `iptables -S` in the namespace prints each rule of the chain.

The namespace still shows the chains of `tailscaled` to `iptables -S`. The output holds
`-N ts-forward`, `-N ts-input`, `-A INPUT -j ts-input`, and `-A FORWARD -j ts-forward`.
These lines are the nftables chains, and `iptables-nft` reads them as chains. It cannot
read their rules, and it prints `Error: meta sreg is not an immediate` on the first
`iptables -S`. The namespace holds no rule that `iptables` wrote for Tailscale.

The daemon checks the namespace once, when `tailscaled` reaches the state `Running`,
because `tailscaled` writes its chains after it connects.

### The backend switch

- **FR-nft-52** — At start, the daemon reads which backend holds its rules. The `iptables`
  backend holds them when the chain `HYDRASCALE-FWD` exists. The `nftables` backend holds
  them when the table `inet hydrascale` exists.
- **FR-nft-53** — When the live backend differs from the key, the daemon writes the rules of
  the new backend first, and it removes the rules of the old backend after the write
  succeeds. A failed write deletes the rules that it wrote, leaves the old rules in place,
  and the daemon stops with the message that names the failure and exits with status 1. The
  daemon exits with status 78 for a decided refusal only: an `nft` below the minimum
  version, a host with no `nft` program, a foreign drop on the hook forward, a hook of
  `ts-input`, and an invalid `firewall_backend` value. Every other failure exits with
  status 1, and systemd starts the daemon again. These failures are a failed read of the
  ruleset, a kernel that refuses the preflight table, an `nft` that fails to run, and a
  failed switch. The unit file lists status 78 in `RestartPreventExitStatus`, so systemd
  does not restart the daemon after a refusal.
- **FR-nft-54** — To remove the `iptables` backend, the daemon deletes the two jump rules,
  flushes and deletes `HYDRASCALE-FWD` and `HYDRASCALE-OUT` in `iptables` and `ip6tables`,
  and deletes the nat rules of FR-publish-7 and of the forward path on the host and in each
  namespace.
- **FR-nft-55** — To remove the `nftables` backend, the daemon runs
  `delete table inet hydrascale` on the host and in each namespace.
- **FR-nft-56** — The removal continues after a failed step. It collects each failure and
  returns them together, as `CLAUDE.md` requires.
- **FR-nft-57** — The daemon records the event `access.backend_switched` when the removal
  deleted at least one rule. The event names the old backend, the new backend, and the number of
  rules that the removal deleted. A switch to `nftables` also deletes each exact `iptables` NAT
  rule that an earlier start left, although the chain `HYDRASCALE-FWD` is absent. This
  removal runs once for each switch. The daemon records the backend that wrote the rules
  last in the file `/var/lib/hydrascale/firewall-backend`, with mode 0600. The removal runs
  when the file names `iptables`, when the file is absent, and when the chain
  `HYDRASCALE-FWD` exists. It does not run when the read of the live rules failed, and the
  daemon then records `teardown.failed`. The `iptables` commands of the removal carry the
  option `-w`. On the `iptables` backend, a stop of the daemon removes no NAT rule of a
  namespace.
- **FR-nft-58** — The two backends hold the same reachability during the overlap, so the
  overlap opens no path and closes no path. The overlap lasts one tick at most.
- **FR-nft-59** — `hydrascale uninstall` and the removal of one tailnet remove the rules of
  the backend that holds them. `RemovalPlan` lists the `nft` commands in `Commands` and
  counts the removed rules in `RuleCount`.

### The console

- **FR-nft-66** — The access view of the console shows the backend as one line, with the
  label `backend` and the value in the mono typeface. The value is `iptables` or `nftables`.
- **FR-nft-67** — The console reads the value from `access.backend` of `GET /api/status`
  and derives nothing. The line carries no control that changes the backend.

### The documentation and the skills

- **FR-nft-60** — The configuration page of the documentation site states the key
  `firewall_backend`, its values, its default, and the preflight check.
- **FR-nft-61** — The requirements page states the minimum versions of `nft` and of the
  kernel, and it states that the `nftables` backend needs no `iptables` program.
- **FR-nft-62** — The troubleshooting page holds one diagnosis for `access.foreign_drop`
  and one for `access.tailscaled_mode`. Each diagnosis reads a command, names the cause
  that the output proves, and gives the command that repairs the cause.
- **FR-nft-63** — The page `Docker uses the nftables backend` states the behaviour of each
  Hydrascale backend with each Docker backend.
- **FR-nft-64** — The skills `hydrascale-troubleshoot` and `hydrascale-setup` state the key
  and the two events. The drift test reads the key and the event types from the code.
- **FR-nft-65** — `CLAUDE.md` states the rules of both backends in the section `Firewall`.
  The text of the `iptables` rules does not change.

## User flows

### Flow 1: The operator selects the nftables backend

```mermaid
flowchart TD
  A[Operator sets firewall_backend: nftables] --> B[Operator restarts the daemon]
  B --> C{Preflight check}
  C -- fails --> D[Daemon refuses to start; message names the cause]
  C -- passes --> E{Live backend}
  E -- same --> F[Daemon writes the table when the fingerprint differs]
  E -- iptables holds the rules --> G[Daemon writes inet hydrascale on the host and in each namespace]
  G --> H{Write succeeds?}
  H -- no --> I[Old rules stay; daemon stops with the failure]
  H -- yes --> J[Daemon removes the iptables chains, jump rules, and nat rules]
  J --> K[Event access.backend_switched]
```

1. The operator sets `firewall_backend: nftables` in the file and restarts the service.
2. The daemon runs the preflight check. A failure stops the start with a message.
3. The daemon finds the old rules, writes the new table, and removes the old rules.
4. The reconciler continues, and the status shows `access.backend: nftables`.

### Flow 2: A table of another program drops tailnet traffic

```mermaid
flowchart TD
  A[Tick] --> B[Daemon reads nft -j list ruleset]
  B --> C{A foreign base chain with policy drop on forward or input?}
  C -- no --> D[No event]
  C -- yes, the set changed --> E[Event access.foreign_drop]
  E --> F[Operator reads the family, table, chain, priority, and the remedies]
  F --> G[Operator changes the policy of the other program, or sets firewall_backend: iptables]
```

At start, the daemon reads the same ruleset once before it writes a rule (FR-nft-71).

1. The operator starts the daemon, or runs `hydrascale init`, with `firewall_backend: nftables`.
2. The daemon reads `nft -j list ruleset`.
3. If a foreign base chain on the hook `forward` has the policy `drop`, the daemon refuses to
   start. The message names the table, the chain, and the two remedies.
4. A foreign drop on the hook `input` does not stop the start. The first tick records
   `access.foreign_drop`.
5. After the start, a new foreign drop on the hook `forward` does not stop the daemon. The
   daemon records `access.foreign_drop` with the remedies.
6. With host access on, a base chain on the hook `input` that jumps to `ts-input` also
   refuses the start (FR-nft-73). The remedies are `tailscale set --netfilter-mode=nodivert`
   and `firewall_backend: iptables`. After the start, a new such hook records
   `access.foreign_drop`.

### Flow 3: The operator changes back to iptables

1. The operator sets `firewall_backend: iptables` and restarts the service.
2. The daemon finds `inet hydrascale`, writes the `iptables` chains, and then runs
   `delete table inet hydrascale` on the host and in each namespace.
3. The namespace `tailscaled` restarts without `TS_DEBUG_FIREWALL_MODE`, because the
   daemon starts it again with the new environment on the next restart of the namespace.

## Screens & states

The access view gains one line, `backend`, that shows `iptables` or `nftables` in the mono
typeface (FR-nft-66). The namespace detail and the overview show no backend field. The
event list of the console shows the three new events with the existing event row. The
console holds no control for the backend, and no new mockup.

## Behaviour rules

- The host table and each namespace table are one unit each. The daemon writes a table as a
  whole and never edits a rule of it.
- A packet that no tailnet device carries passes the daemon table with no verdict, because
  FR-nft-14 sets the policy `accept` and FR-nft-28 drops on a veth device only.
- The daemon table does not stop a drop of another table. An `accept` of the daemon table
  ends the evaluation of that chain only, and the next base chain on the hook still runs.
  The foreign drop event is the only protection that this backend offers against it.
- Chains with the same priority have no stated order. The nat chains of the daemon use the
  priority of Docker, and their rules match a veth device or a listen port that Docker does
  not use, so the order does not change the result.
- The local rules decide the reachability. The backend changes the text that carries them.

## Data touched

| Data | Change |
|---|---|
| `firewall_backend` | New configuration key, `iptables` or `nftables`. |
| Table `inet hydrascale` | One new table on the host and one in each namespace. |
| `GET /api/status` | The field `access.backend`. The field `access.jump_position` is `null` for `nftables`. |
| Events | New kinds `access.foreign_drop`, `access.tailscaled_mode`, and `access.backend_switched`. |
| Environment of `tailscaled` | `TS_DEBUG_FIREWALL_MODE=nftables` with the backend `nftables`. |
| `iptables` chains | The switch removes them. The `iptables` backend writes them as before. |

## Interfaces

The host table, as the daemon writes it. The comment of a marker rule holds the
fingerprint.

| Chain | Type | Hook | Priority | Policy |
|---|---|---|---|---|
| `forward` | `filter` | `forward` | `-10` | `accept` |
| `input` | `filter` | `input` | `-10` | `accept` |
| `prerouting` | `nat` | `prerouting` | `dstnat` (`-100`) | `accept` |
| `postrouting` | `nat` | `postrouting` | `srcnat` (`100`) | `accept` |

The namespace table holds `prerouting` and `postrouting` with the same type, hook, and
priority as the table above.

```
table inet hydrascale {
  chain forward {
    type filter hook forward priority -10; policy accept;
    comment "hydrascale:3f9a..."
    ct state established,related accept
    oifname "vh2a1b" udp dport 41642 ct status dnat accept
    iifname "vh2a1b" oifname "vh9c3d" accept
    iifname "vh2a1b" oifname != "vh*" ip daddr != { 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 169.254.0.0/16, 127.0.0.0/8 } accept
    iifname "vh*" drop
    oifname "vh*" drop
  }
}
```

The example shows the shape. The marker rule is a rule of the chain and not a chain
attribute. The compiler fixes the final text, and a test asserts it.

- `nft -f -`, through `execx.InputRunner`, with the text on standard input.
- `nft -j list table inet hydrascale` and `nft -j list ruleset`, both
  read-only, through `execx.Runner`.
- `nft -c -f -` for the preflight check.
- `nft delete table inet hydrascale` for the removal.
- The documents of the interfaces are in `Sources`. A worker reads them at the pinned
  version before the first call.

## Edge cases & failures

| Case | Behaviour |
|---|---|
| The host holds `nft` but the kernel lacks `inet` NAT. | The preflight check fails and the daemon refuses to start. |
| The daemon table exists and another program deleted it. | The next read finds no table or a changed fingerprint, and the daemon writes the table again. |
| Another program flushes the whole ruleset. | The same as above, and the daemon records `access.applied`. |
| Docker runs with the `iptables` backend and a stale `FORWARD` policy `DROP`. | At start, the daemon refuses with the message of FR-nft-71. After the start, the table `ip filter` drops and the daemon records `access.foreign_drop` with the remedies. |
| The host `tailscaled` runs in the netfilter mode `on`, and host access is on for a tailnet. | At start, the daemon refuses with the message of FR-nft-73. After the start, the daemon records `access.foreign_drop` with the remedies. |
| The host `tailscaled` runs in the mode `nodivert`, or every tailnet has host access off. | The daemon starts. The chain `ts-input` has no jump from a base chain, or no reply reaches the host. |
| The control server gives the host the node attribute `disable-linux-cgnat-drop-rule`. | The daemon starts. The chain `ts-input` returns the traffic of `100.64.0.0/10` and holds no drop rule. |
| Another table holds a base chain on the hook `input` with the policy `drop`. | The daemon starts and records `access.foreign_drop` on the first tick. |
| The start cannot read `nft -j list ruleset`. | The daemon refuses to start with the output of `nft`, because it cannot state that no table drops tailnet traffic. |
| Docker runs with the `nftables` backend. | `ip docker-bridges` holds its own chains, and the foreign drop event names it when it has the policy `drop`. The tailnet traffic of the test host works, as issue #494 measured for the `iptables` backend. |
| `nft` is absent during a switch back to `iptables`. | The write of the `iptables` rules succeeds. The removal of the table fails, and the daemon returns the failure. |
| The daemon stops in the middle of a switch. | At the next start, the live backend check finds both backends. The daemon completes the switch to the key. |
| A namespace holds no native rule in a chain `ts-*` after three checks of `Running` in a row, or a chain `ts-*` holds an `xt` rule. | The daemon records `access.tailscaled_mode` and continues. |
| `tailscaled` ignores `TS_DEBUG_FIREWALL_MODE`, because Tailscale removed it. | The namespace holds Tailscale rules in `iptables-nft`. The event names the tables that the daemon found. The daemon table still works. |
| A host with Debian 10 or `nft` older than 0.9.4. | The preflight check fails with the version. |
| `nft -j list ruleset` returns an error. | The daemon records the failure and records no `access.foreign_drop` on that tick. |

## Acceptance criteria

- A file with `firewall_backend: nftables` loads. A file with `firewall_backend: nft` fails
  with a message that names the key, the value, and the two valid values.
- A file with no `firewall_backend` runs the `iptables` backend, and a test asserts that the
  daemon writes no `nft` command.
- A test on the runner asserts the exact text that the daemon sends on standard input to
  `nft -f -` for a rule set with two tailnets, one published port, and the IPv6 path.
- A test asserts that a second tick with the same rule set writes nothing.
- A test asserts that the compiled `nftables` rules and the compiled `iptables` rules allow
  the same paths for the same rule set. The test uses a table of source, destination, and
  verdict.
- A test asserts that a failed `nft -f -` leaves the previous table, and that the daemon
  records `access.write_failed`.
- A test asserts that a ruleset with `ip filter FORWARD` and the policy `drop` stops the
  start with the message of FR-nft-71, and that the policy `accept` and a drop on the hook
  `input` do not. A second test asserts that the message of `access.foreign_drop` names the
  remedies.
- A test asserts that a hook of `ts-input` with host access on stops the start with the
  message of FR-nft-73. Two tests assert that host access off, and a chain `ts-input` with
  no jump, do not stop the start.
- A test asserts that the daemon records `access.foreign_drop` for a table with a base
  chain on `forward` with the policy `drop`, and that it records no event on an unchanged
  tick.
- A test asserts that the child environment of `tailscaled` holds `TS_DEBUG_FIREWALL_MODE`
  with the backend `nftables` and holds none with `iptables`.
- A test asserts the removal of each backend and asserts that the failures return together.
- The test host runs the matrix in the next section on `mars`, and each cell passes.
- The documentation site builds with `scripts/docs-build.sh`, and the drift test passes.

## The test host matrix

Each sub-issue runs its check on the test host with Docker on each of its two firewall
backends. Docker 29 selects the backend with `"firewall-backend": "nftables"` in
`/etc/docker/daemon.json`. The worker reads `docker info | grep 'Firewall Backend'` before
the check and records the output.

For each cell, the worker runs the four checks of issue #494:

1. A ping from the host to a peer of a tailnet.
2. A ping from a peer to the host.
3. A connection from a peer to a published port.
4. A name that the DNS forwarder resolves.

Then the worker runs two checks that this feature adds:

5. One namespace cannot reach another namespace, with no local rule between them.
6. A container of Docker reaches the internet, and a published port of Docker answers.

| Hydrascale backend | Docker iptables backend | Docker nftables backend |
|---|---|---|
| `iptables` | Cell 1: checks 1 to 6 | Cell 2: checks 1 to 6 |
| `nftables` | Cell 3: checks 1 to 6 | Cell 4: checks 1 to 6 |

Cell 3 and cell 4 also read `nft list ruleset` and record the table `inet hydrascale`.
A change of the Docker backend needs a restart of Docker and, as the troubleshooting page
states, a restart of the host when the `FORWARD` policy stays `DROP`.

### The matrix results

The batch gate of epic #490 ran the matrix on `mars` on 2026-12-13. The build is commit
`bcf9c15` of `epic/490-nftables`. The host runs Docker 29.10.2, `nft` 1.0.9, and Tailscale
1.106.5. The host started on Hydrascale 1.8.2, Docker `iptables`, `NetfilterMode` 2, and
`-P FORWARD DROP`. After the gate, the host runs the same state again.

For check 3, the test copy of `/etc/hydrascale/config.yaml` added two entries. The tailnet
`havoc` got `publish: ["tcp/22"]`, and the rule `from: havoc, to: host` got
`ports: ["tcp/22"]`. The gate restored the original file from the backup after the last cell.

Each check uses these commands:

| Check | Command | Pass condition |
|---|---|---|
| 1 | `ping -c 2 -W 3 100.83.43.65` on the host, and `hydrascale tailscale havoc -- ping -c 2 100.83.43.65` and `hydrascale tailscale jbones -- ping -c 2 100.72.254.115` | 2 received, and a `pong` from each namespace |
| 2 | `ping -c 2 100.121.171.43` on the peer `brain` (`100.121.171.43` is `ns-havoc`) | 2 received |
| 3 | A TCP connection from `brain` to `100.121.171.43:22` | The banner `SSH-2.0-OpenSSH_9.6p` |
| 4 | `dig @127.0.0.53 -p 5354 brain.taildf854a.ts.net`, `dig @10.200.0.86 brain.taildf854a.ts.net` (the DNAT of `ns-havoc`), `dig @10.200.0.166 mars-3.tailfe323c.ts.net` (the DNAT of `ns-jbones`) | `100.83.43.65`, `100.83.43.65`, `100.94.158.62` |
| 5 | `ip netns exec ns-havoc ping -c1 -W2 10.200.0.166`, and the reverse to `10.200.0.86` | No reply in each direction |
| 6 | `docker run --rm alpine:3.21 wget -q -T5 -O /dev/null http://example.com`, and `curl http://192.168.1.221:18090` from the LAN to a container with `-p 18090:8080` | `container-ok`, and the body `ok` |

The address `100.72.254.115` is the address of the host `tailscaled` in the tailnet of
`jbones`. A ping from the host to that address therefore stays on the host. The `pong`
through `ns-jbones` is the evidence of check 1 for `jbones`.

Check 6 also ran `ip netns exec ns-<id> curl -4 https://example.com` for each namespace.
Without `-4`, `curl` in a namespace stops at `Resolving timed out`. The IPv4 path and
`getent ahostsv4` work in the same namespace, so the firewall is not the cause.

#### Cell 1: `iptables` and Docker `iptables`

`docker info`: ` Firewall Backend: iptables`.

| Check | Result | Evidence |
|---|---|---|
| 1 | pass | `2 packets transmitted, 2 received`; `pong from brain (100.83.43.65) via DERP(mia) in 27ms`; `pong from mars (100.72.254.115) via DERP(mia) in 24ms` |
| 2 | pass | `2 packets transmitted, 2 received, 0% packet loss` |
| 3 | pass | `SSH-2.0-OpenSSH_9.6p rc=0` |
| 4 | pass | `100.83.43.65`, `100.83.43.65`, `100.94.158.62` |
| 5 | pass | `no reply (pass)` in each direction |
| 6 | pass | `container-ok`; `ok`; namespace `curl -4`: `200` |

`nft list tables` holds no table `inet hydrascale`:

```
table ip filter
table ip nat
table ip6 filter
table ip6 nat
table ip raw
table ip mangle
table ip6 mangle
```

`sudo iptables -S | grep -c HYDRASCALE`: `21`.

#### Cell 2: `iptables` and Docker `nftables`

`docker info`: ` Firewall Backend: nftables`.

| Check | Result | Evidence |
|---|---|---|
| 1 | pass | `2 packets transmitted, 2 received`; `pong from brain (100.83.43.65) via DERP(mia) in 29ms`; `pong from mars (100.72.254.115) via 10.200.0.165:41641 in 1ms` |
| 2 | pass | `2 packets transmitted, 2 received, 0% packet loss` |
| 3 | pass | `SSH-2.0-OpenSSH_9.6p rc=0` |
| 4 | pass | `100.83.43.65`, `100.83.43.65`, `100.94.158.62` |
| 5 | pass | `no reply (pass)` in each direction, before and after the policy change below |
| 6 | fail, then pass | With `-P FORWARD DROP`: `wget: bad address 'example.com'` and `curl: (28) Connection timed out`. After `iptables -P FORWARD ACCEPT`: `container-ok` and `ok`. |

The failure of check 6 is the stale `FORWARD` policy that the troubleshooting page states.
Docker on `nftables` writes no `iptables` accept, so the policy `DROP` of `ip filter`
drops the container traffic. The daemon does not cause it. The namespace traffic passed,
because `HYDRASCALE-FWD` accepts it before the policy.

`nft list tables`: the seven tables of cell 1, then `table ip docker-bridges` and
`table ip6 docker-bridges`. The host holds no table `inet hydrascale`.
`sudo iptables -S | grep -c HYDRASCALE`: `21`.

#### Cell 3: `nftables` and Docker `iptables`

`docker info`: ` Firewall Backend: iptables`, with `-P FORWARD DROP`. The daemon refuses to
start, as FR-nft-71 states. This is the pass condition of the cell, so checks 1 to 6 did
not run. The journal holds:

```
Error: firewall_backend nftables: another program drops forwarded traffic that no rule accepts, and an accept in the table inet hydrascale cannot stop it: ip filter FORWARD (hook forward, priority 0, policy drop); to start the daemon, set the Docker key firewall-backend to nftables (or change the policy of the other program), or set firewall_backend: iptables in Hydrascale
```

The same message came with `NetfilterMode` 2 and with `NetfilterMode` 1, so the foreign
drop check runs before the `ts-input` check. With `-P FORWARD ACCEPT` and `NetfilterMode` 2,
the daemon refuses with the message of FR-nft-73:

```
Error: firewall_backend nftables: the host tailscaled drops the replies that a namespace sends to the host, and an accept in the table inet hydrascale cannot stop it: ip filter INPUT jumps to ts-input; ip6 filter INPUT jumps to ts-input; to start the daemon, run tailscale set --netfilter-mode=nodivert on the host tailscaled, or set firewall_backend: iptables in Hydrascale
```

The refusal wrote no rule: `nft list tables` holds no table `inet hydrascale`, and
`sudo iptables -S | grep -c HYDRASCALE` is `0`.

#### Cell 4: `nftables` and Docker `nftables`

Before the operator steps, with Docker `nftables`, `-P FORWARD ACCEPT`, and `NetfilterMode`
2, the daemon refused with the `ts-input` message of cell 3. After
`sudo tailscale set --netfilter-mode=nodivert` (`NetfilterMode` 1), the daemon started.

`docker info`: ` Firewall Backend: nftables`. `GET /api/status`: `backend= nftables
jump_position= None`.

| Check | Result | Evidence |
|---|---|---|
| 1 | pass | `2 packets transmitted, 2 received`; `pong from brain (100.83.43.65) via DERP(mia) in 30ms`; `pong from mars (100.72.254.115) via DERP(mia) in 28ms` |
| 2 | pass | `2 packets transmitted, 2 received, 0% packet loss` |
| 3 | pass | `SSH-2.0-OpenSSH_9.6p rc=0` |
| 4 | pass | `100.83.43.65`, `100.83.43.65`, `100.94.158.62` |
| 5 | pass | `no reply (pass)` in each direction |
| 6 | pass | `container-ok`; `ok`; namespace `curl -4`: `200` |

`nft list tables`: the seven tables of cell 1, `table ip docker-bridges`,
`table ip6 docker-bridges`, and `table inet hydrascale`.
`sudo iptables -S | grep -c HYDRASCALE`: `0`. The namespace `ns-havoc` holds
`table inet hydrascale` and the six tables of `tailscaled`.

The host table:

```
table inet hydrascale {
	chain forward {
		type filter hook forward priority filter - 10; policy accept;
		counter packets 926 bytes 229762 comment "hydrascale:9c5fb1ed98ec51bd"
		iifname != "vh*" oifname != "vh*" return
		ct state established,related accept
		oifname "vh5cde1b791fe1" udp dport 41663 ct status dnat accept
		oifname "vh02a1edb1c461" udp dport 41683 ct status dnat accept
		iifname "vh02a1edb1c461" oifname != "vh*" ip daddr != { 10.0.0.0/8, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16 } accept
		iifname "vh5cde1b791fe1" oifname != "vh*" ip daddr != { 10.0.0.0/8, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16 } accept
		iifname "vh*" drop
		oifname "vh*" drop
	}

	chain input {
		type filter hook input priority filter - 10; policy accept;
		counter packets 333 bytes 41041 comment "hydrascale:9c5fb1ed98ec51bd"
		ct state established,related accept
		iifname "vh5cde1b791fe1" ip daddr 127.0.0.53 udp dport 5354 accept
		iifname "vh5cde1b791fe1" ip daddr 127.0.0.53 tcp dport 5354 accept
		iifname "vh02a1edb1c461" ip daddr 127.0.0.53 udp dport 5354 accept
		iifname "vh02a1edb1c461" ip daddr 127.0.0.53 tcp dport 5354 accept
		iifname "vh5cde1b791fe1" icmpv6 type nd-neighbor-solicit accept
		iifname "vh5cde1b791fe1" icmpv6 type nd-neighbor-advert accept
		iifname "vh02a1edb1c461" icmpv6 type nd-neighbor-solicit accept
		iifname "vh02a1edb1c461" icmpv6 type nd-neighbor-advert accept
		iifname "vh5cde1b791fe1" tcp dport 22 accept
		iifname "vh*" drop
	}

	chain prerouting {
		type nat hook prerouting priority dstnat; policy accept;
		counter packets 237 bytes 22964 comment "hydrascale:9c5fb1ed98ec51bd"
		iifname != "vh*" fib daddr type local udp dport 41663 dnat ip to 10.200.0.86:41663
		iifname != "vh*" fib daddr type local udp dport 41683 dnat ip to 10.200.0.166:41683
	}

	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		counter packets 204 bytes 14787 comment "hydrascale:9c5fb1ed98ec51bd"
		ip saddr 10.200.0.84/30 masquerade
		ip saddr 10.200.0.164/30 masquerade
	}
}
```

The table of `ns-havoc`:

```
table inet hydrascale {
	chain prerouting {
		type nat hook prerouting priority dstnat; policy accept;
		counter packets 5 bytes 414 comment "hydrascale:eb0919c1774a4929"
		iifname "vn5cde1b791fe1" udp dport 53 dnat ip to 100.100.100.100:53
		iifname "vn5cde1b791fe1" tcp dport 53 dnat ip to 100.100.100.100:53
		iifname "tailscale0" tcp dport 22 dnat ip to 10.200.0.85:22
	}

	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		counter packets 89 bytes 6927 comment "hydrascale:eb0919c1774a4929"
		ip saddr 10.200.0.84/30 oifname "tailscale0" masquerade
	}
}
```

#### The extra checks

| Check | Result | Evidence |
|---|---|---|
| R: a restart on `iptables` (cell 1) | pass | `systemctl restart hydrascale`, then 25 s. Each namespace holds its two DNS `DNAT` rules and its `MASQUERADE` rule, and `ns-havoc` holds the `tcp/22` `DNAT` rule. The host holds both listen `DNAT` rules and both `MASQUERADE` rules. The journal holds `[access.path_repaired] havoc: wrote 2 rules` and the same for `jbones`. Checks 1 and 4 pass. |
| S: the switch from `iptables` to `nftables` | pass | `[access.backend_switched] from iptables to nftables, removed 30 rules`. After the switch, `iptables -S` and `ip6tables -S` hold no `HYDRASCALE` rule, and the host `nat` table and `ns-havoc` hold no rule of the daemon. |
| E: the events in cell 4 | pass | No `access.foreign_drop`, no `access.tailscaled_mode`, no `access.write_failed`, and no `access.jump_displaced` since the start of cell 4. |
| C: the console in cell 4 | pass | The access view shows `BACKEND nftables` in the mono typeface. The board, the reachability matrix, and the rule list show no overlap and no cut text. |

A clean stop of the daemon removes the rules of the live backend. The switch of check S
therefore needs rules that remain after a stop. The gate set the key to `nftables` and
sent `SIGKILL` to the daemon on `iptables`, so the 21 `iptables` rules stayed. The next
start found them and ran the switch, as the edge case "The daemon stops in the middle of a
switch" states.

Two facts of the host affect the operator:

- A restart of Docker on `iptables` did not set `-P FORWARD DROP` again, because
  `net.ipv4.ip_forward` was already `1`. The gate set the policy `DROP` by hand for cell 3.
- With the backend `iptables`, each start records `access.jump_displaced` for `FORWARD` and
  `INPUT`, because the stop removed both jump rules. The daemon writes each jump rule
  again at position 1.

## Sub-issues

The PM files these after this file merges. Each is sized for one worker. Each carries its
requirements, its acceptance criteria, and its test host check. Every test host check uses
the matrix above, restricted to the cells that the sub-issue names.

### Sub-issue A: The key, the preflight check, and the status field

Covers FR-nft-1 to FR-nft-10, FR-nft-65, FR-nft-66, and FR-nft-67.

Acceptance criteria:

- The loader accepts the two values, rejects any other, and defaults to `iptables`.
- The preflight check passes on a host with `nft` and fails with a named cause on a host
  with no `nft`, with an old version, and with a kernel error. Each case has a test.
- `hydrascale init` checks `nft` for the `nftables` backend and `iptables` for the other.
- `GET /api/status` carries `access.backend`.
- The access view of the console shows the line `backend`, and the console JavaScript tests
  assert it for each value.
- The worker measures the lowest `nft` version and the lowest kernel that pass the preflight
  check on the test host, and replaces the provisional numbers of FR-nft-9 and of the
  requirements page.
- The section `Firewall` of `CLAUDE.md` states both backends.

Test host check: cell 1 and cell 3 with the key set. The daemon starts, and the status
shows the backend. The check on `nftables` stops after the preflight check, because the
writer arrives in sub-issue B.

### Sub-issue B: The host filter chains

Covers FR-nft-11 to FR-nft-33, FR-nft-68, FR-nft-69, and FR-nft-70.

Acceptance criteria:

- A compiler turns the rule set into the text of the table `inet hydrascale` with the
  chains `forward` and `input`, for IPv4 and IPv6.
- The writer sends the text to `nft -f -`, reads the fingerprint with `nft -j list table`,
  and writes only on a difference.
- `observe` and `enforce` both work, with the log prefix of the other backend.
- A table test shows the same allowed and denied paths as the `iptables` compiler, with
  port entries, with the guarded upstream device, and with a packet that touches no veth
  device.
- A test shows that a failed write leaves the previous table.

Test host check: all four cells. In cell 3 and cell 4, check 5 shows that one namespace
cannot reach another, and `journalctl -k | grep hydrascale-would-deny` shows a line in
`observe`.

### Sub-issue C: The NAT rules of the host and of the namespaces

Covers FR-nft-34 to FR-nft-42 and FR-nft-71 to FR-nft-74.

Acceptance criteria:

- The host table holds the masquerade rules, NAT66, and the listen forward rules.
- Each namespace table holds the masquerade on `tailscale0`, the two DNS rules, and the
  published ports for both families.
- A removed published port leaves the table within one tick, and a test asserts it.
- The daemon still sets `net.ipv4.ip_forward` and records `access.host_forwarding`.
- A ruleset with `ip filter FORWARD` and the policy `drop` stops the start with a message
  that names the table, the chain, and the two remedies. The policy `accept` and a drop on
  the hook `input` do not stop the start.
- The message of `access.foreign_drop` names the remedies.
- With host access on, a hook of `ts-input` stops the start with a message that names the
  two remedies. Host access off, and the mode `nodivert`, do not stop the start.

Test host check: all four cells. Check 3 passes through the published port, and check 4
resolves a name through the DNS rules. Cell 3 refuses to start with the message. Cell 4
starts and passes checks 1 to 4, and the worker records any `ip filter FORWARD` policy
`drop` that stays after the switch of Docker.

### Sub-issue D: The foreign drop event

Covers FR-nft-43 to FR-nft-47.

Acceptance criteria:

- The reader parses `nft -j list ruleset` and finds each base chain on `forward` and
  `input` with the policy `drop`.
- The daemon records `access.foreign_drop` once for each change of the set.
- `access.jump_displaced` stays absent and `access.jump_position` is `null`.
- A test covers a table of `iptables-nft`, a table of Docker, and an unchanged tick.
- The event page of the site states the new event.

Test host check: cell 2 and cell 4, then a deliberate `iptables -P FORWARD DROP` in
cell 4. The event appears once and names `ip filter`. The worker restores the policy.

### Sub-issue E: The Tailscale firewall mode

Covers FR-nft-48 to FR-nft-51.

Acceptance criteria:

- The child environment holds `TS_DEBUG_FIREWALL_MODE=nftables` for the `nftables` backend
  and holds no such variable for `iptables`.
- The daemon reads the tables of the namespace after the start of `tailscaled`, and it
  records `access.tailscaled_mode` when it finds none that `tailscaled` wrote.
- The worker records, in this file, the table names that the pinned Tailscale version
  writes in the mode `nftables`, with the command output.
- The worker checks that the namespace holds no `iptables` rule of Tailscale.

Test host check: cell 3 and cell 4. `ip netns exec <namespace> nft list ruleset` shows the
table `inet hydrascale` and the tables of `tailscaled`, and `iptables -S` in the namespace
holds none of the rules of `tailscaled`.

### Sub-issue F: The backend switch and the removal

Covers FR-nft-52 to FR-nft-59.

Acceptance criteria:

- The daemon switches in both directions, writes first, and removes second.
- A failed write leaves the old rules and stops the daemon with a message.
- The removal collects its failures and returns them together.
- `hydrascale uninstall` and the removal of one tailnet remove either backend.
- The daemon records `access.backend_switched`.

Test host check: for each Docker backend, switch `iptables` to `nftables` and back. After
each switch, `iptables -S` and `nft list ruleset` show the rules of the new backend only,
and checks 1 to 4 pass in the first tick after the switch. Then run `hydrascale uninstall`
with `--keep-nodes` on each backend and read that no daemon table and no daemon chain
stays.

### Sub-issue G: The documentation, the skills, and the epic exit

Covers FR-nft-60 to FR-nft-64.

Acceptance criteria:

- The site pages of FR-nft-60 to FR-nft-63 state the key, the versions, the two diagnoses,
  and the Docker behaviour.
- The two skills state the key and the events, and the drift test passes.
- The matrix holds a recorded result for each of the four cells, with the `docker info`
  output and the `nft list ruleset` output of the test host.
- `scripts/docs-build.sh` passes.

Test host check: the full matrix, cells 1 to 4, with checks 1 to 6.

## Out of scope

- A change of the default backend. The operator decides that in a later release.
- The Go library `github.com/google/nftables` and a netlink client.
- A rule in the `netdev` family, in `bridge`, or in `arp`.
- A change to a table or a chain of Docker, Tailscale, `firewalld`, or `ufw`.
- Support for a host with `iptables-legacy` in the backend `nftables`. The daemon does not
  read legacy rules, so a foreign drop in legacy `iptables` is not reported.
- A console control that changes the backend. The access view shows the backend only.
- A per-namespace backend. The key holds one value for the whole host.

## Open questions

None. The operator answered the nine questions of the first draft on 2026-12-13, and the
section `Decisions` records each answer.

## Sources

The worker reads each source at the version that the project pins, before the first call,
and cites it in the pull request.

- nftables wiki, Netfilter hooks, priorities within a hook:
  `https://wiki.nftables.org/wiki-nftables/index.php/Netfilter_hooks`.
- nftables wiki, Configuring chains, base chains and their types:
  `https://wiki.nftables.org/wiki-nftables/index.php/Configuring_chains`.
- nftables wiki, Atomic rule replacement, `nft -f` as one transaction:
  `https://wiki.nftables.org/wiki-nftables/index.php/Atomic_rule_replacement`.
- Manual of `nft`, options `-f`, `-j`, and `-c`, and the command `list table`:
  `https://www.netfilter.org/projects/nftables/manpage.html`.
- `libnftables-json(5)`, the schema of `nft -j`: the manual page that ships with `nft`.
- Docker, Docker Engine with nftables, the tables `ip docker-bridges` and `ip6
  docker-bridges`: `https://docs.docker.com/engine/network/firewall-nftables/`. Retrieved
  2026-12-13.
- Tailscale, `TS_DEBUG_FIREWALL_MODE` and the firewall mode of `tailscaled`. The page
  `https://tailscale.com/kb/1278/tailscaled` holds no statement of the variable on
  2026-12-13. The operator comment on issue #490 states that `tailscaled` reads the variable
  with the values `nftables`, `iptables`, and `auto`. Sub-issue E verifies the variable
  against the pinned Tailscale source before it relies on it.
- Two facts of this file rest on a measurement on the test host and not on a document:
  that an `accept` of one table does not stop a `drop` of another table, and the table names
  of `tailscaled`. The pages above state neither. Sub-issue B and sub-issue E record the
  measurement.
