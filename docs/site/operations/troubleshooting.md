# Troubleshooting

Each entry states a symptom, its cause, and the steps that correct it. Read the events
first: `sudo journalctl -u hydrascale -n 50` shows the last 50 lines of the log. The
[Events](../reference/events.md) page states each event type.

A search of the log reads only the last day, with `--since "-1d"`. A search of the whole
log can take a minute on a host that ran for months. If the event is older than one day,
use a longer range, such as `--since "-7d"`.

## `bind: address in use` for the control socket

A daemon that crashed left the socket file. Delete it and start again:

```bash
sudo rm /var/lib/hydrascale/api.sock
sudo hydrascale serve
```

## The console does not open

Read the log for the bind address. The daemon refuses a `console.bind_address` that is not
a loopback host and a port, and it refuses a port that another process holds:

```bash
sudo journalctl -u hydrascale --since "-1d" | grep console
```

## A tailnet cannot reach the internet after an upgrade to version 1.0

The rule set denies the path. Read the rules, and set `access.mode: observe` to see the
paths that the mode `enforce` denies. The mode `observe` writes each line through the
iptables `LOG` target into the kernel log, so read the kernel log:

```bash
sudo journalctl -k | grep hydrascale-would-deny
```

## `hydrascale status` reports `down` and `degraded` after a restart

A tailnet needs about 20 seconds after a start of the daemon to reach `healthy` and
`running`. Wait 30 seconds and read the state again:

```bash
sleep 30 && sudo hydrascale status
```

A tailnet that still reports `down` after 60 seconds has a real failure. Read the events:

```bash
sudo journalctl -u hydrascale -n 50
```

## `hydrascale status` reports `not authenticated`

The `tailscaled` of the tailnet answers, and it waits for a login. Its `BackendState` is
`NeedsLogin` or `NeedsMachineAuth`. The daemon does not restart it, because a restart does
not log it in. The console and the terminal interface show the same word.

Read the events of the tailnet:

```bash
sudo journalctl -u hydrascale -n 50 | grep tailnet.not_authenticated
```

The daemon sets `net.ipv4.ip_forward` on each tick. If the message names that sysctl, the
write failed, and the namespace cannot reach the control server. A tailnet in the state
`starting` can show the same cause: when the write failed, the daemon records the event
`tailnet.starting` with a message that names the sysctl. The daemon records the
`access.write_failed` event once for one error text. Read the matching
`access.write_failed` event for the reason. Two examples are a read-only `/proc/sys` in a
container, and a security module that denies the write.

```bash
sudo journalctl -u hydrascale -n 50 | grep access.write_failed
```

Fix that cause. The daemon sets the value on its next tick. To keep the value across boots
without the daemon, you can set it in a file of `/etc/sysctl.d`. This step is optional.

If the message does not name the sysctl, log the tailnet in. Open the Namespaces view of the
console, or add an auth key to the secrets file.

## A policy write returns a permission error on Tailscale

The OAuth client holds the scope `policy_file` alone. Add `devices:posture_attributes` and
`devices:core:read`, then write the new client identifier and client secret into the
secrets file.

## A policy write fails on Headscale

The control server runs the file policy mode, and the answer holds the message
`update is disabled for modes other than 'database'`. Set `policy.mode: "database"` in the
Headscale configuration and restart the control server.

## The daemon refuses the secrets file

The file grants group access or other access. Set the mode and the owner:

```bash
sudo chown root:root /etc/hydrascale/secrets.yaml
sudo chmod 0600 /etc/hydrascale/secrets.yaml
```

## `netcheck` in a namespace reports `IPv6: no`

Read the reason that the daemon records:

```bash
sudo journalctl -u hydrascale --since "-1d" | grep ipv6.state
```

`the host holds no IPv6 default route` means the host has no IPv6 upstream.
`the kernel holds no force_forwarding, and the configuration file does not set ipv6: true`
means the kernel is older than Linux 6.17. Add `ipv6: true` to the configuration file. See [the configuration file](../reference/configuration.md).

## `tailscale ping` reports `direct connection not established`

A peer reaches the namespace on its listen port. Read the port, and confirm the DNAT rule:

```bash
sudo ip netns exec ns-<id> ss -lunp | grep tailscaled
sudo iptables -t nat -S PREROUTING | grep DNAT
```

A firewall in front of the host, such as the firewall of a cloud provider, must allow
inbound UDP on that port.

## Traffic of a namespace cannot reach the internet

IP forwarding is off. Read the value and set it:

```bash
sudo sysctl net.ipv4.ip_forward          # it must print 1
sudo sysctl -w net.ipv4.ip_forward=1     # set it
```

## The host resolves no public name, and a tailscaled of the host changes the resolver

A `tailscaled` that the host runs outside Hydrascale, with `accept-dns` on, rewrites
`/etc/resolv.conf` to `100.100.100.100` alone. When that tailnet holds no public upstream,
the host loses public DNS, and the resolver of Hydrascale takes an upstream that does not answer. Turn the
DNS management of that process off, and give `/etc/resolv.conf` back to `systemd-resolved`:

```bash
sudo tailscale set --accept-dns=false
sudo ln -sf /run/systemd/resolve/stub-resolv.conf /etc/resolv.conf
```

`hydrascale init` detects this in the preflight checks and offers to turn it off.

## `failed to listen on /var/lib/hydrascale/api.sock: no such file or directory`

The state directory does not exist. From version 1.9.0, `hydrascale serve` creates the
directory of the control socket with mode `0750` when it is missing. An earlier version
does not create it. `hydrascale init` and `hydrascale install` create it in each version.
To create it by hand:

```bash
sudo mkdir -p /var/lib/hydrascale/state
```

## Docker stops the traffic of a namespace

The daemon writes its jump rule at position 1 of `FORWARD`, but another rule can come
first. Read the chain:

```bash
sudo iptables -L FORWARD -v
```

Look for a `DROP` rule before the jump rule of Hydrascale, and remove it or move it. The
daemon records the event `access.jump_displaced` when another rule moves its jump rule
down. See [Events](../reference/events.md).

## A rule of another service comes before the jump rule

The daemon inserts its jump rule at position 1 of `FORWARD` and of `INPUT`. The chains
`ts-forward`, `DOCKER-USER`, and `DOCKER-FORWARD` each take position 1 when the
`tailscaled` of the host or Docker starts after the daemon. The daemon then records the
event `access.jump_displaced`:

```
the jump rule of FORWARD is at position 3, below DOCKER-USER, DOCKER-FORWARD
```

The daemon moves no rule of the operator, so it does not move its jump rule back. The
position is a fault only when a rule above the jump rule ends the path of a packet of a
namespace. Read each chain that the message names:

```bash
sudo iptables -S FORWARD
sudo iptables -S DOCKER-USER
```

An `ACCEPT` or a `DROP` that matches the packet ends the path before the local rules apply.
A chain that returns each packet is not a fault.

**Warning — a wrong position deletes a rule of the operator.** Read the position `<n>` of
the jump rule from the event first. To put the jump rule back at position 1, insert a
second jump rule and delete the old one, which is then at position `<n+1>`:

```bash
sudo iptables -I FORWARD 1 -j HYDRASCALE-FWD
sudo iptables -D FORWARD <n+1>
```

For `INPUT`, use `INPUT` and `HYDRASCALE-OUT`. For IPv6, use `ip6tables`. The other
service takes position 1 again when it starts again.

## A table of another program drops tailnet traffic

This section applies to the backend `nftables`. A packet that the table `inet hydrascale`
accepts still meets the base chains of other tables. A base chain with the policy `drop`
drops the packet, and the accept of the daemon does not change that.

The daemon refuses to start in two cases, and it records the event `access.foreign_drop`
after the start. When both cases apply, one message names both causes and their remedies. Read the cause first:

```bash
journalctl -u hydrascale --since "-1d" | grep 'access.foreign_drop' | tail -n 4
sudo nft list ruleset | grep -B2 -A8 'hook forward'
```

**Docker keeps the policy `drop` of `FORWARD`.** The message names a base chain such as
`ip filter FORWARD` on the hook `forward` with the policy `drop`. Docker with its iptables
backend writes this chain. A switch of Docker to its nftables backend leaves the chain and
its policy in place. Docker keeps the policy `drop` across a restart. Read the
policy:

```bash
sudo iptables -S FORWARD | head -1
```

If the output is `-P FORWARD DROP`, choose one remedy:

- Set the Docker key `firewall-backend` to `nftables`, or change the policy of the other
  program. Then restart Docker. Docker keeps the policy `drop`, so run this step after the
  switch:

```bash
sudo iptables -P FORWARD ACCEPT
```

- Set `firewall_backend: iptables` in the configuration file of Hydrascale, and restart
  the daemon.

**The `tailscaled` of the host drops replies.** A host that runs its own `tailscaled` in the
netfilter mode `on` holds a base chain such as `ip filter INPUT` that jumps to the chain
`ts-input`. A rule of that chain drops the reply that a namespace sends to the host. The
daemon refuses to start when host access is on for a tailnet. It starts when host access is
off for every tailnet. Read the jump:

```bash
sudo nft list chain ip filter INPUT
```

If the output holds a rule that jumps to `ts-input`, choose one remedy:

- Run `tailscale set --netfilter-mode=nodivert` on the host `tailscaled`.
- Give the host the node attribute `disable-linux-cgnat-drop-rule` in the policy of the
  tailnet that the host `tailscaled` joins. Tailscale 1.98 and later reads the attribute.
  The chain `ts-input` then holds no drop rule, and the daemon starts.
- Set `firewall_backend: iptables` in the configuration file of Hydrascale, and restart
  the daemon.

The daemon exits with status 78 when it refuses to start, and systemd does not restart it.
After a remedy, run `systemctl restart hydrascale`. The daemon records no further event when the set of
foreign drops is empty. A table name does not identify a program, because Tailscale and
`iptables-nft` write the same table names.

## The daemon stops with exit status 78

This section applies to the backend `nftables`. The daemon exits with status 78 in five
cases:

- The `nft` program is below the minimum version.
- The host holds no `nft` program.
- Another table holds a drop on the hook forward that the daemon refuses.
- The host `tailscaled` holds a hook of `ts-input`, and a tailnet has host access.
- The value of `firewall_backend` is invalid.

Any other failure exits with status 1, and systemd starts the daemon again after 5 seconds.
These failures include a failed read of the ruleset, a kernel that refuses the preflight
table, an `nft` that fails to run, and a failed switch.

The unit file holds `RestartPreventExitStatus=78`, so systemd does not restart the daemon.
A restart would repeat the failure every 5 seconds. Read the message, and fix the cause:

```bash
journalctl -u hydrascale -n 20
```

Then start the daemon again:

```bash
sudo systemctl restart hydrascale
```

A failed switch deletes the rules that the new backend wrote, and the old rules stay in
place. The daemon exits with status 1 for it. A unit file that an earlier version installed lacks the setting. Run
`sudo hydrascale install` again to write the current unit file, or add the line
`RestartPreventExitStatus=78` to the section `[Service]` of
`/etc/systemd/system/hydrascale.service`. Then run `systemctl daemon-reload`.

## The event `access.tailscaled_mode`

With the backend `nftables`, the daemon starts each namespace `tailscaled` with
`TS_DEBUG_FIREWALL_MODE=nftables`. When `tailscaled` reaches the state `Running`, the daemon
reads the ruleset of the namespace. It records `access.tailscaled_mode` when no rule of a
chain `ts-*` is a native nftables rule. The event does not stop the daemon, because the
table `inet hydrascale` does not depend on the mode of `tailscaled`.

A table name does not tell the two modes apart. In the mode `nftables`, and in the mode
`iptables-nft`, `tailscaled` writes the chains `ts-forward` and `ts-input` into the tables
`ip filter` and `ip nat`. The rules tell them apart. A rule that holds an `xt` expression
comes from `iptables-nft`. Read the namespace:

```bash
sudo ip netns exec ns-<tailnet-id> nft -j list ruleset | grep -c '"xt"'
```

If the count is greater than 0, an `iptables-nft` program wrote the rules of Tailscale. If
the namespace holds no chain `ts-*`, `tailscaled` has not written its chains yet. Restart
the daemon, and read the event again. The version of `tailscaled` must be 1.104.4 or later:

```bash
tailscaled --version
```

## Docker uses the nftables backend

Docker 29 can write its rules with nftables instead of iptables. Set the key
`firewall-backend` to `nftables` in `/etc/docker/daemon.json` to select that backend.
Read the backend that Docker uses:

```bash
docker info | grep 'Firewall Backend'
```

The backend changes three facts for the daemon:

- Docker writes its rules into the nftables table `docker-bridges` of the families `ip`
  and `ip6`. It writes no `DOCKER-FORWARD` chain into iptables.
- Docker does not set `net.ipv4.ip_forward`. The daemon sets the value to `1` on each
  tick, and it records the event `access.host_forwarding` when it changes the value.
- Docker does not reset the policy of the `FORWARD` chain of iptables.

The tailnet traffic of the host works with both backends. The test host measured four
checks: a ping from the host to a peer, a ping from a peer to the host, a request to a
published port, and a name that the DNS forwarder resolves.

Each backend of Hydrascale behaves in one way with each backend of Docker:

| Hydrascale backend | Docker iptables backend | Docker nftables backend |
|---|---|---|
| `iptables` | Works. | Works. Read the warning below for the policy of `FORWARD`. |
| `nftables` | The daemon refuses to start, because the table `ip filter` holds a base chain on `forward` with the policy `drop`. | Works, when the policy of `FORWARD` in iptables is `ACCEPT`. |

With the backend `nftables`, set `iptables -P FORWARD ACCEPT` after Docker moves to its
nftables backend. Docker keeps the policy `drop` across a restart. See
[A table of another program drops tailnet traffic](#a-table-of-another-program-drops-tailnet-traffic).

**Warning — a switch of the backend keeps the old policy.** A host that ran Docker with the
iptables backend keeps the policy `DROP` on the `FORWARD` chain of iptables until the next
boot. That policy stops each published port and each request of a container to the
network, although the nftables rules of Docker accept them. The traffic of the daemon does
not change. Read the policy:

```bash
sudo iptables -S FORWARD | head -1
```

If the output is `-P FORWARD DROP` and Docker uses the nftables backend, restart the host.
To keep the host running, set the policy by hand:

```bash
sudo iptables -P FORWARD ACCEPT
```

The switch to the nftables backend leaves the jump rule `-A FORWARD -j DOCKER-USER` in
`FORWARD`, and Docker does not remove it when it restarts. If that jump rule sits above the
jump rule of the daemon, the daemon records `access.jump_displaced`. The event is true,
because a rule does sit above the jump rule. An empty chain `DOCKER-USER` ends no path.
To remove the event, delete the leftover jump rule and the empty chain:

```bash
sudo iptables -S DOCKER-USER
sudo iptables -D FORWARD -j DOCKER-USER
sudo iptables -X DOCKER-USER
```

If the first command prints a rule besides `-N DOCKER-USER`, keep the chain and read the
rule first. A restart of the host also removes the leftover rules. After the removal, the
jump rule of the daemon is at position 1 and the daemon records no further event.

## The infra subnet collides with a route

When `10.200.0.0/16` overlaps a route on the host, the veth setup fails or the traffic goes
to the wrong place. Read the routes:

```bash
ip route | grep 10.200
```

On a match, set `infra_subnet` to a free range:

```yaml
infra_subnet: "10.201.0.0/16"
```

Then restart the daemon. It deletes the namespaces and builds them again with the new
addresses.

## A host route does not carry traffic

A route in a table other than the main table reaches no packet until a routing policy rule
sends a lookup to that table. Read the rules and the table:

```bash
ip rule
ip -6 rule
ip route show table 53
ip -6 route show table 53
```

The rule list holds `32000: from all lookup 53` for IPv4 and for IPv6, and the table holds
one route per peer. When the rule is absent, read the log for `hostaccess`. When another
rule of the operator already holds the priority 32000, the daemon adds none and it states
the table that the rule looks up.

## A peer gets `connection refused` on a port of the host

The Tailscale address of a tailnet lives inside its namespace, where no service listens.
The kernel of the namespace therefore refuses a connection to a port that the tailnet does
not publish. Read the published port rules on `tailscale0` inside the namespace:

```bash
sudo ip netns exec ns-<id> iptables -t nat -S PREROUTING | grep tailscale0
```

Each published port shows one DNAT rule in this form:

```
-A PREROUTING -i tailscale0 -p tcp -m tcp --dport 22 -j DNAT --to-destination <host veth address>:22
```

If no rule names the port, the tailnet does not publish it. Add the entry to the key
`tailnets[].publish`, and add a local rule `from: <id>, to: host` that covers it:

```yaml
tailnets:
  - id: <id>
    host_access: true
    publish: ["tcp/22"]

access:
  rules:
    - from: <id>
      to: host
      ports: ["tcp/22"]
```

Then run `sudo hydrascale apply`. The rule appears within one reconciliation tick. The
configuration load refuses a published port on a tailnet without host access, and a
published port that no local rule covers. The message names the tailnet, the entry, and
the rule that the file needs.

If the rule is present and the connection times out, `HYDRASCALE-OUT` drops it on the
host. That chain then holds no rule from the tailnet to the host that covers the port.
Read the chain, and read the log for the message of a refused configuration load:

```bash
sudo iptables -S HYDRASCALE-OUT
sudo journalctl -u hydrascale --since "-1d" | grep publish
```

If the rule is present and the connection is still refused, the service of the host
listens on no address that the veth pair reaches. Read the listen address of the service:

```bash
sudo ss -tlnp | grep ':22 '
```

A service that listens on `127.0.0.1` alone stays unreachable. Make it listen on the host
side veth address, or on every address. The console at `127.0.0.1:9443` stays
unreachable from a peer by design. Use an SSH tunnel to reach it. See
[The console has no authentication](../security/console.md).

## `name not a valid ifname`

An older version used the whole tailnet identifier as the interface name, which passes the
Linux limit of 15 characters. Install the current release, which uses the hash names
`vh<hash>` and `vn<hash>`.

## MagicDNS returns SERVFAIL for a tailnet name

First read the log for `refresh_dns` after `start_daemon` on that tailnet:

```bash
journalctl -u hydrascale --since "-1d" | grep -E 'start_daemon|refresh_dns'
```

When `refresh_dns` is absent or timed out, `tailscaled` never reached
`BackendState=Running`. The cause is a bad auth key, no network route, or a control server
that does not answer. Read `sudo hydrascale tailscale <id> -- status`. When `refresh_dns`
ran and a query still returns SERVFAIL, read the resolv.conf of the namespace; it must hold
real upstreams and never `100.100.100.100`:

```bash
cat /etc/netns/ns-<id>/resolv.conf
```

As a last step, restart the service with `sudo systemctl restart hydrascale`. The reconciler
runs the DNS refresh again on the next tick.
