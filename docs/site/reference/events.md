# Events

The daemon records an event when the state of the host changes and when a step fails. This
page states every event type that the daemon records. A test reads the source of
`internal/`, and it fails when this page omits an event type.

## Where an event goes

Each event holds a time, a type, a tailnet identifier, and a message. The tailnet
identifier is empty when the event concerns the whole host.

- **The log.** The daemon writes each event to the standard error stream in the form
  `[<type>] <tailnet>: <message>`. Under systemd, read it with
  `sudo journalctl -u hydrascale`.
- **The control API.** `GET /api/events` returns the recent events. The daemon keeps the
  last 1000 events in memory, and it removes the oldest event first.
- **The console.** The Activity view shows the recent events.
- **The event log file.** When the configuration file declares `event_log`, the daemon
  appends each event to that file as one JSON line. The line holds the keys `time`,
  `type`, `tailnet`, and `message`. The daemon creates the directory at the mode `0750`
  and the file at the mode `0640`.

The message of an event holds no credential. The message of a failed step can name the
control server, the namespace, and the addresses.

## The control loop

| Event type | The daemon records it when |
|---|---|
| `reconcile_start` | A reconcile starts: a tick of the control loop, `hydrascale apply`, or a `SIGHUP`. |
| `reconcile_apply` | A reconcile finds a difference. The message states the count of actions. |
| `reconcile_complete` | A reconcile ends. The message states `no changes needed` or the count of applied actions. |
| `action_ok` | One action of a reconcile succeeds. The tailnet field names the tailnet, and the message names the action. |
| `action_failed` | One action of a reconcile fails. The message holds the action and the error. After three failures in a row, the daemon places the tailnet in the error state. |
| `loop_stopped` | The control loop stops, because the daemon stops. |

## The tailnet processes

| Event type | The daemon records it when |
|---|---|
| `daemon_stopped` | The daemon stops the `tailscaled` of a tailnet. The message states `disconnected (paused)` after a disconnect, or `shutdown` when the daemon stops. |
| `shutdown_complete` | The daemon stopped every `tailscaled` at shutdown. |
| `shutdown_timeout` | The shutdown did not stop every `tailscaled` within 30 seconds. |
| `teardown.failed` | A step of a teardown fails. The daemon continues the remaining steps, and the message holds every failure. |
| `tailscaled.version_unsafe` | The `tailscaled` of the host is older than 1.104.4, or the daemon cannot read its version. The daemon records it once, before the first namespace `tailscaled` starts, and it starts the namespaces as before. The message states the found version and the minimum. |

## Local rules

| Event type | The daemon records it when |
|---|---|
| `access.applied` | The control API writes a rule set and the next reconcile succeeds. The message states the count of rules. |
| `access.written` | The daemon writes the chains `HYDRASCALE-FWD` and `HYDRASCALE-OUT`. The message states the mode and the count of rules. A message that starts with `IPv6:` concerns the ip6tables chains. |
| `access.write_failed` | A write of the local rules fails. The rule set does not compile, or an iptables command fails. A message that starts with `IPv6:` concerns the IPv6 path. |
| `access.rule_dropped` | A rule names a tailnet that the configuration file no longer declares. The daemon skips the rule and applies the others. |
| `access.migrated` | The daemon writes the rule set that keeps the reachability of version 0.9 into a file that holds no `access` key. The message lists the rules. |
| `access.jump_displaced` | The jump rule of the daemon is no longer at position 1 of `FORWARD` or `INPUT`, or the parent chain holds no jump rule. The daemon records one event for one change of position. |
| `access.foreign_drop` | With the backend `nftables`, the set of foreign drops changes. A foreign drop is a base chain of another program on the hook `forward` or `input` with the policy `drop`, for example the table `ip filter` of `iptables-nft`. The message names the family, the table, the chain, the hook, the priority, and the policy of each foreign drop. The message also names the two remedies: set the Docker key `firewall-backend` to `nftables` (or change the policy of the other program), or set `firewall_backend: iptables` in Hydrascale. At start, a foreign drop on the hook `forward` stops the daemon with the same remedies. With host access on for a tailnet, the event also reports a base chain on the hook `input` that jumps to the chain `ts-input` of the host `tailscaled`, while that chain holds a drop rule. The message then names the remedies `tailscale set --netfilter-mode=nodivert`, the node attribute `disable-linux-cgnat-drop-rule`, and `firewall_backend: iptables`, and at start the hook stops the daemon. The daemon records one event for one change of the set, and one event with the text `no foreign drop remains` when the set becomes empty. The daemon changes no rule of the other program. |
| `access.path_repaired` | The daemon writes again a host rule of the forward path of a namespace that lost it. The message lists the rules. |
| `access.backend_switched` | At start, before the first tick, the key `firewall_backend` differs from the backend that holds the rules of the daemon. The daemon writes the rules of the new backend, removes the rules of the old backend, and records the event when it removed at least one rule. The message names the old backend, the new backend, and the number of rules that the removal deleted. A switch to `nftables` also removes the `iptables` NAT rules that an earlier start left, although the chain `HYDRASCALE-FWD` is absent. This removal runs once for each switch, and the file `/var/lib/hydrascale/firewall-backend` records the backend that wrote the rules last. A failed write records `access.write_failed`, deletes the rules that the failed write left, keeps the old rules, and stops the daemon with exit status 1. A failed removal records `teardown.failed` with each failure, and the daemon continues. The next start tries the removal again when the old backend is `iptables`, or when the table `inet hydrascale` still exists. |
| `access.backend_reload_ignored` | A reload (`SIGHUP`) finds a `firewall_backend` that differs from the backend that the daemon runs. The daemon keeps the running backend, because it reads the key once at start. The message names both values and states that a restart applies the change. |
| `access.host_forwarding` | The daemon sets `net.ipv4.ip_forward` to `1` on the host, because the host held another value. Docker with its nftables backend does not set the value. |
| `tailnet.starting` | The `tailscaled` of a tailnet reports a `BackendState` that reads as `starting`, and the daemon could not set `net.ipv4.ip_forward`. The message names that sysctl. The daemon records one event for one change of the message. |
| `tailnet.not_authenticated` | The `tailscaled` of a tailnet answers, and its `BackendState` is `NeedsLogin` or `NeedsMachineAuth`. The daemon does not restart `tailscaled`, because a restart does not log it in. When the daemon could not set `net.ipv4.ip_forward`, the message names that sysctl. The daemon records one event for one change of the message. |
| `access.namespace_forwarding` | The value of `net.ipv4.ip_forward` in a namespace differs from the value that the configuration requires. A tailnet with host access requires `1`, and another tailnet requires `0`. |
| `access.tailscaled_mode` | The backend is `nftables`, a `tailscaled` reaches the state `Running`, and it did not write its rules as native nftables rules. Either its chains `ts-input`, `ts-forward`, and `ts-postrouting` hold no rule in three checks in a row, or they hold a rule that `iptables-nft` wrote. The message lists the tables that the daemon found. The daemon records it once for each namespace and each start of its `tailscaled`, and the daemon continues. |
| `config.auth_key_moved` | The daemon moves the `auth_key` of a tailnet from the configuration file into the secrets file at start. The event holds the tailnet identifier and never the key. |
| `config.auth_key_move_failed` | The move of the auth keys fails. The configuration file stays unchanged, and the message states the reason. |
| `secrets.entry_removed` | The removal of a tailnet deletes the entry of that tailnet from the secrets file. The event holds the tailnet identifier and never a credential. |
| `secrets.entry_remove_failed` | The delete of that entry fails. The removal of the namespace still runs, and the message states the reason. |
| `auth_key.unreadable` | The daemon cannot read the secrets file while it looks for the auth key of a new tailnet. The message states the reason and never a key. |
| `rules.reaped` | The daemon removes the rules of a namespace that no longer exists, or the forward rules that version 0.9 wrote. The message states the count. |

## IPv6

| Event type | The daemon records it when |
|---|---|
| `ipv6.state` | The IPv6 state of the host changes. The message starts with `on:` and the mode, or with `off:` and the reason. |
| `ipv6.forwarding` | The daemon sets `force_forwarding` on an upstream device, or it sets `net.ipv6.conf.all.forwarding` to `1`. |

## DNS

| Event type | The daemon records it when |
|---|---|
| `dns.unprotected` | The overlay mount on `/etc` fails for a namespace. The message holds the reason. The daemon records the event again only when the reason changes. |
| `dns.refresh_waits` | The DNS refresh of a tailnet waits, because `tailscaled` is not in the Running state. The daemon records it one time for one wait. |
| `dns.host_file_changed` | The host `resolv.conf` file changed. The message holds the first line of the previous file and of the current file. The daemon does not write the host file. |
| `dns.host_file_error` | The daemon cannot read the host `resolv.conf` file. |
| `dns.split_domain_conflict` | Two tailnets claim one split DNS domain or one MagicDNS suffix. The tailnet field names the tailnet that loses the domain, and the message names the winner. |

## The control API and the console

| Event type | The daemon records it when |
|---|---|
| `console.request` | The console listener receives a mutating request. The message holds the method and the path, and no request body. `POST /api/policy/{id}/sections` records no event, because it changes no state. |
| `policy.pushed` | The daemon writes a policy to the control server of a tailnet. The message names the control server kind. |
