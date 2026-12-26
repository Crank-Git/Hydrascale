# Upgrade

This page holds one section for each release that needs a step at the upgrade. Read the
section of the target version, and the section of each version between.

## Upgrade to version 1.9.1

This section is for an operator who runs version 1.9.0. A configuration file of version
1.9.0 loads without an edit, and the unit file does not change. If you run an earlier
version, read [Upgrade to version 1.9.0](#upgrade-to-version-190) also.

### Two tailnets with one MagicDNS suffix

Two control servers can use the same MagicDNS suffix. Each new Headscale 0.30 server uses
`tailnet.internal`. Version 1.9.0 sent each query of a shared suffix to the last tailnet in
the sorted order of the identifiers. Version 1.9.1 sends it to the first one, and it records
the event `dns.split_domain_conflict` for the other one. Read the event after the upgrade:

```bash
sudo journalctl -u hydrascale --since "-1h" | grep dns.split_domain_conflict
```

If the event appears, give one Headscale server a different `dns.base_domain`, or set an
`alias` for one tailnet. See [DNS](../concepts/dns.md).

### The routes of a namespace

Version 1.9.0 deleted each route that you added to the main table of a namespace. Version
1.9.1 keeps it. If a script of yours adds such a route again and again, you can remove that
script.

The output of `hydrascale diff` holds no action `sync_routes`, and the answer of
`GET /api/status` holds no field `Routes`. Change a script that reads one of them.

### The rules that you edited in the visual policy editor

In an earlier version, an edit in the visual policy editor can remove a field that the
editor does not show. If you edited an SSH rule or an `acls` rule there, compare the rule
with its earlier text. Version 1.9.1 keeps each field.

### The upgrade procedure from version 1.9.0

1. Read the release note.
2. Stop the service with `sudo systemctl stop hydrascale`.
3. Install the version 1.9.1 binary with `sudo install hydrascale /usr/local/bin/`.
4. Start the service with `sudo systemctl start hydrascale`.
5. Read the state with `sudo hydrascale status` after about 30 seconds.

## Upgrade to version 1.9.0

This section is for an operator who runs version 1.8.2 or an earlier version 1 release. A
configuration file of version 1.8.2 loads without an edit.

If a tailnet uses a Headscale 0.29 control server, install version 1.9.1 or later. Version
1.9.0 cannot read or write the policy of that control server.

### The tailscaled version

Version 1.9.0 needs `tailscaled` 1.104.4 or later. Read the version before the upgrade:

```bash
tailscaled --version
```

If `tailscaled` is older, `hydrascale init` stops. `hydrascale serve` records the event
`tailscaled.version_unsafe` and still starts. Upgrade Tailscale first. See
[Requirements](../get-started/requirements.md).

### The auth keys move to the secrets file

Version 1.9.0 reads an auth key from the secrets file, and not from the configuration
file. The secrets file is `/etc/hydrascale/secrets.yaml` by default, at mode `0600`. The
key `secrets_file` names another path.

**Warning — `hydrascale serve` writes the configuration file again when the file holds an
auth key.** The new file holds no comment of the old file. Copy the file to a path of your
own before the first start.

At the start, `hydrascale serve` does these steps for each tailnet that holds
`tailnets[].auth_key`:

1. It writes the key into the entry of the tailnet in the secrets file. If the secrets
   file already holds a key for the tailnet, that key stays.
2. It writes the configuration file again without the key.
3. It records the event `config.auth_key_moved` with the tailnet identifier. The event
   never holds the key.

If a step fails, the daemon keeps the configuration file unchanged. It records the event
`config.auth_key_move_failed`, writes the error to the standard error stream, and starts.
The daemon then reads each key from the configuration file as the last source. The next
start tries the move again. `hydrascale apply` does not move a key. See
[Credentials](../guides/credentials.md#the-auth-key).

### The unit file

Version 1.9.0 changes the systemd unit file. The new unit file holds these lines:

- `RestartPreventExitStatus=78`. A refusal of the daemon exits with status 78, and
  systemd then does not restart the daemon. See
  [The daemon stops with exit status 78](troubleshooting.md#the-daemon-stops-with-exit-status-78).
- `StateDirectory=hydrascale` and `StateDirectoryMode=0750`. systemd creates
  `/var/lib/hydrascale` before the start.

**Warning — `hydrascale install` writes over `/etc/systemd/system/hydrascale.service`.**
Move a local change of the unit file into a drop-in file before you run the command.

Write the new unit file after you install the binary:

```bash
sudo hydrascale install
sudo systemctl daemon-reload
```

`hydrascale install` keeps a configuration file that exists.

### The firewall backend

The key `firewall_backend` is optional. An absent key means `iptables`, which is the
backend of version 1.8.2. The upgrade therefore changes no firewall rule.

Before you set `firewall_backend: nftables`, do these steps:

1. Confirm `nft` 0.9.4 or later with `nft --version`.
2. Confirm Linux 5.15 or later with `uname -r`.
3. Read the base chains on the hook `forward` with `sudo nft list ruleset | grep 'hook forward'`.
4. If a chain of another table holds `policy drop`, remove that drop policy. For Docker,
   read [A table of another program drops tailnet traffic](troubleshooting.md#a-table-of-another-program-drops-tailnet-traffic).
5. If a tailnet has host access, and the host runs its own `tailscaled`, run
   `sudo tailscale set --netfilter-mode=nodivert` on the host.

Step 4 and step 5 prevent the two start refusals. If you do not do them, the daemon exits
with status 78 and writes no rule.

Then set the key and restart the daemon. A reload does not change the backend.

```bash
sudo systemctl restart hydrascale
sudo journalctl -u hydrascale | grep access.backend_switched
```

The event `access.backend_switched` names the number of `iptables` rules that the daemon
removed. To go back, set `firewall_backend: iptables` and restart the daemon again. See
[The firewall backend](../reference/configuration.md#the-firewall-backend).

### The upgrade procedure

1. Read the release note.
2. Confirm `tailscaled` 1.104.4 or later with `tailscaled --version`.
3. Copy `/etc/hydrascale/config.yaml` to a path of your own.
4. Stop the service with `sudo systemctl stop hydrascale`.
5. Install the version 1.9.0 binary with `sudo install hydrascale /usr/local/bin/`.
6. Write the new unit file with `sudo hydrascale install`.
7. Load the unit file with `sudo systemctl daemon-reload`.
8. Start the service with `sudo systemctl start hydrascale`.
9. Read the events with `sudo journalctl -u hydrascale | grep config.auth_key`.
10. Read the state with `sudo hydrascale status` after about 20 seconds.

## Upgrade to version 1.0

This note is for an operator who runs version 0.9 or version 0.10 on a Linux host. It
states what version 1.0 removes, what the daemon writes at the first start, and the order
of the steps.

Read the whole note before you install the binary.

## What version 1.0 removes

- **The desktop client.** Version 1.0 deletes the Wails application in `gui/`. The console
  replaces it.
- **The macOS artifact and the Windows artifact.** The release workflow builds the Linux
  daemon only.
- **The unrestricted `ACCEPT` rule per namespace.** Version 0.9 wrote one such rule into
  the host `FORWARD` chain for each namespace. Version 1.0 writes the chain
  `HYDRASCALE-FWD` instead, and a path that no local rule allows is denied.
- **The stable JSON shape of the `/api/*` routes.** The console is the one supported
  client. A script that reads a route can break.

Version 1.0 removes no configuration key.

### The desktop client stays on the earlier release pages

The version 0.9 release page carries the desktop client. It holds three artifacts:

```
Hydrascale_v0.9.0_linux_amd64.tar.gz
Hydrascale_v0.9.0_macos.zip
Hydrascale_v0.9.0_windows_amd64.exe
```

The version 0.10 release page carries the same three artifacts under the tag `v0.10.0`.
Download the desktop client from one of those two pages. The version 1.0 release page
carries the Linux daemon alone.

## What version 1.0 adds

- **The console.** The daemon serves a web interface at `http://127.0.0.1:9443`.
- **Local rules.** The daemon enforces a declared rule set on the host with iptables.
- **Upstream policy.** The daemon reads and writes the access-control document of a
  control server.

## The console has no authentication

**Warning — the console has no sign-in, and the daemon runs as root.** Any local account
on the host reaches `http://127.0.0.1:9443` and drives the daemon. Give a local account on
this host the trust that root needs.

Four controls reduce the risk:

1. The listener binds a loopback address only. The daemon refuses any other address.
2. Every mutating route requires the header `X-Hydrascale-Console: 1`.
3. The daemon answers HTTP 403 when the `Origin` header names a host that is not a
   loopback host.
4. The daemon records one event for every mutating request, and the Activity view shows it.

Control 2 and control 3 stop a hostile web page. Neither control stops a local account.

To close the listener, set `console.enabled: false`. The control socket keeps serving the
JSON API.

## The configuration file loads without an edit

A version 0.9 configuration file loads on version 1.0 without an edit. Every key that
version 1.0 adds holds a default. The keys `console`, `dns`, and `access` are all
optional, and the daemon serves the console on `127.0.0.1:9443` when the file names no
`console` key.

## The daemon writes an `access` block at the first start

A version 0.9 configuration file holds no `access` key. The daemon detects the absent key
and writes the rule set that preserves the reachability of version 0.9.

**Warning — the daemon rewrites the configuration file at the first start.** Copy the file
to a path of your own before you start version 1.0.

The daemon also writes its own copy at `<config>.pre-v1.backup` before it changes the
file. For the default path that copy is:

```
/etc/hydrascale/config.yaml.pre-v1.backup
```

The copy takes the mode of the source file, because the configuration file can hold an
auth key.

The rule set that the daemon writes holds one rule per tailnet, from that tailnet to
`internet`, with an empty port list. It holds no rule between two tailnets. It names no
mode, so the daemon applies the mode `enforce`.

The migration runs at the start, before the first reconcile. The mode `enforce` therefore
never applies to an empty rule set on an upgraded host.

The daemon records the event `access.migrated` with every rule that it wrote. On a host
with the two tailnets `jbones` and `havoc` the log line reads:

```
[access.migrated] wrote 2 rules: jbones -> internet, havoc -> internet
```

Read the line with:

```bash
sudo journalctl -u hydrascale | grep access.migrated
```

An operator who upgrades without this note still keeps a working host, because the daemon
writes the preserving rule set. The event log states what the daemon wrote.

## The path that the migration does not write

The migrated rule set carries each tailnet to the internet. It carries no traffic from one
tailnet to another tailnet. A host that relies on such a path loses it under the mode
`enforce`. An operator whose version 0.9 host forwarded traffic between two tailnets
therefore writes a rule to restore that path.

Measured on the test host on 2026-08-05, on a host with the two tailnets `jbones` and
`havoc`:

```
sudo ip netns exec ns-jbones ping -c2 -W2 10.200.0.86   -> 2 transmitted, 0 received
sudo ip netns exec ns-havoc  ping -c2 -W2 10.200.0.166  -> 2 transmitted, 0 received
```

The terminal `DROP` rule of `HYDRASCALE-FWD` counted 4 packets and 336 bytes after those
two commands, which is the four packets that the two commands sent. Read the counter of
the chain with:

```bash
sudo iptables -L HYDRASCALE-FWD -v -n
```

Step 16 of the upgrade procedure below writes such a rule. The example there carries
`jbones` to `havoc`.

The mode `observe` finds that path before the mode `enforce` denies it. The mode `observe`
writes a kernel log line for a packet that no rule allows, and it then accepts that
packet. The path stays open for the length of the observation.

The tail of each daemon chain accepts in the mode `observe`, therefore the policy of
`FORWARD` and the policy of `INPUT` receive no packet that a namespace device carries.
Version 0.9 wrote `ACCEPT` rules into `FORWARD`, so the mode `observe` restores the
reachability of version 0.9. A packet that the tail accepts reaches no later chain, and
`ts-forward`, `DOCKER-USER` and `DOCKER-FORWARD` do not see it. The mode `enforce` is the
default and it does not change.

## The upgrade procedure

**Warning — step 8 starts the daemon in the mode `enforce`.** A path from one tailnet to
another tailnet stops for the length of step 9 and step 10. To avoid that interval, read
"To upgrade with no enforcement at all" below.

1. Read the release note.
2. Stop the service with `sudo systemctl stop hydrascale`.
3. Copy `/etc/hydrascale/config.yaml` to a path of your own.
4. Download the version 1.0 archive from the GitHub Releases page.
5. Unpack the archive with `tar xzf hydrascale_*.tar.gz`.
6. Install the binary with `sudo install hydrascale /usr/local/bin/`.
7. Confirm the version with `hydrascale version`.
8. Start the service with `sudo systemctl start hydrascale`.
9. Confirm the event `access.migrated` in the journal.
10. Set `access.mode: observe` in `/etc/hydrascale/config.yaml`.
11. Apply the mode with `sudo systemctl reload hydrascale`.
12. Wait about 20 seconds.
13. Read the state with `sudo hydrascale status`.
14. Use the host for a day.
15. Read the would-deny log lines with the command below.
16. Add one rule for each path that the log names.
17. Apply the rules with `sudo systemctl reload hydrascale`.
18. Use the host for a second day.
19. Confirm that the log names no further path.
20. Set `access.mode: enforce` in `/etc/hydrascale/config.yaml`.
21. Apply the mode with `sudo systemctl reload hydrascale`.

Step 11 to step 20 run in the mode `observe`, which drops no packet of a namespace.
Step 14 therefore keeps every path of the host open for that day, and the log names each
path that the mode `enforce` denies at step 21.

Step 15 reads the paths that the mode `enforce` denies:

```bash
sudo journalctl -k | grep hydrascale-would-deny
```

The mode `observe` writes at most 60 log lines each minute. Above that limit, the daemon
accepts the packet and writes no log line.

A rule that step 16 adds takes this form:

```yaml
access:
  mode: observe
  rules:
    - from: jbones
      to: internet
    - from: havoc
      to: internet
    - from: jbones
      to: havoc
      ports: ["tcp/22", "tcp/443"]
```

The Access view of the console shows the same rule set, stages an edit, and applies it.

## `hydrascale status` reports `down` for about 20 seconds

A tailnet needs about 20 seconds after a restart of the service before `hydrascale status`
reports `healthy` and `running`. An earlier read reports `down` and `degraded`. That is a
normal state after a restart, and it is not a failure.

Issue #223 measured the interval after it removed the serial wait: **17 seconds on the
first restart, and 21 to 22 seconds on each of eight further restarts.** The earlier wait
was the deadline of `refresh_dns`, which expired once for each tailnet. It was never the
time that a tailnet needs to authenticate.

Wait 30 seconds, then read the state again:

```bash
sleep 30 && sudo hydrascale status
```

A tailnet that still reports `down` after 60 seconds has a real failure. Read the events:

```bash
sudo journalctl -u hydrascale -n 50
```

## To upgrade with no enforcement at all

The daemon detects the migration by the presence of the `access` key. An `access` block
that the operator writes by hand therefore suppresses the migration, and the daemon writes
no copy at `<config>.pre-v1.backup`.

Use this order to start version 1.0 with the mode `observe` on the first tick:

1. Stop the service with `sudo systemctl stop hydrascale`.
2. Copy `/etc/hydrascale/config.yaml` to a path of your own.
3. Install the version 1.0 binary.
4. Add an `access` block with `mode: observe` to the configuration file.
5. Add one rule per tailnet, from that tailnet to `internet`.
6. Start the service with `sudo systemctl start hydrascale`.

Continue at step 12 of the upgrade procedure.

## To roll back

**Warning — version 0.10 needs longer than version 1.0 to report `healthy`.** Version 0.10
holds the serial `refresh_dns` wait that issue #223 removed from version 1.0. This project
measured version 0.10 before issue #223 and not after it. That earlier measurement is up
to 90 seconds for two tailnets, and a host with more tailnets takes longer. A tailnet that
reports `down` inside that interval needs more time rather than a further action.

**Warning — a rollback loses every path of every namespace.** Version 0.9 and version 0.10
write the two `FORWARD` rules of a namespace at the moment they create the veth pair. A
rollback keeps the namespaces, so that setup path never runs and the two rules never
return. A restart repairs nothing, for the same reason. Step 8 to step 10 below write the
rules again.

**Warning — `hydrascale status` reports `healthy` while a namespace reaches nothing.**
Confirm a path with `ping` rather than with a status. Issue #172 measured this on the test
host on 2026-08-05:

```
$ sudo iptables -S FORWARD
-P FORWARD DROP
-A FORWARD -j ts-forward
-A FORWARD -j DOCKER-USER
-A FORWARD -j DOCKER-FORWARD

$ sudo ip netns exec ns-havoc ping -c1 -W3 1.1.1.1
1 packets transmitted, 0 received, 100% packet loss
```

> Both tailnets kept their peer list, and `hydrascale status` reported `healthy` and
> `running` for each. **The daemon reported health while no namespace could reach
> anything.**

1. Stop the service with `sudo systemctl stop hydrascale`.
2. Download the version 0.10 archive from the GitHub Releases page.
3. Install the version 0.10 binary over `/usr/local/bin/hydrascale`.
4. Restore the configuration file from `/etc/hydrascale/config.yaml.pre-v1.backup`.
5. Start the service with `sudo systemctl start hydrascale`.
6. Wait for each tailnet to report `healthy` and `running`, rather than for a fixed count
   of seconds.
7. Read the state with `sudo hydrascale status`.
8. Read the `FORWARD` chain and the host veth devices.
9. Write the two `FORWARD` rules for each host veth device.
10. Confirm a path out of each namespace.

Step 8 reads the chain and the devices:

```bash
sudo iptables -S FORWARD
ip -brief addr show type veth
```

Step 9 writes the two rules. Run both commands for each host veth device:

```bash
sudo iptables -A FORWARD -o <veth> -m state --state RELATED,ESTABLISHED -j ACCEPT
sudo iptables -A FORWARD -i <veth> -j ACCEPT
```

Step 10 confirms the path. Run the command for each tailnet:

```bash
sudo ip netns exec ns-<id> ping -c1 -W3 1.1.1.1
```

Version 0.10 ignores the keys `access`, `console`, and `dns`, so a restore of the copy is
optional. Restore the copy when you want the file to match the running version.
