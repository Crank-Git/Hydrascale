# Requirements

The host needs these things:

- **Linux.** A network namespace is a feature of the Linux kernel.
- **Root.** The daemon creates namespaces, mounts an overlay on `/etc`, and writes
  iptables rules. `hydrascale init` refuses to run as any other account.
- **Tailscale.** The commands `tailscaled` and `tailscale` must be in `$PATH`. The
  version of `tailscaled` must be 1.104.4 or later, because earlier versions hold
  security defects (TS-2026-014 to TS-2026-017). `hydrascale init` stops when
  `tailscaled` is older. The daemon records the event `tailscaled.version_unsafe` and
  still starts. See [Events](../reference/events.md).
- **iproute2.** The daemon runs `ip` to manage a namespace.
- **iptables and ip6tables, for the `iptables` backend.** This is the default backend. The
  daemon writes the NAT rules and the forward rules of both address families. The `iptables` package of each distribution holds both
  commands.
- **nft, for the `nftables` backend only.** The key `firewall_backend: nftables` needs the
  command `nft` version 0.9.4 or later, and Linux 5.15 or later. It needs no `iptables`
  program. The project measured these minimums on 2026-12-13: `nft` 0.9.3 has no JSON
  output in the Alpine 3.11 build, and Linux 5.15 is the oldest kernel that the project
  tested. Versions below the minimums are untested. `hydrascale init` checks `nft` for
  this backend. See [The firewall backend](../reference/configuration.md#the-firewall-backend).
- **Kernel support for network namespaces** (`CONFIG_NET_NS`). Every current kernel
  holds it.
- **Kernel policy routing** (`CONFIG_IP_MULTIPLE_TABLES`, `CONFIG_IPV6_MULTIPLE_TABLES`).
  [Host access](../guides/host-access.md) needs it to propagate an accepted subnet route
  to the host. Most distribution kernels hold it. Some single-board kernels omit it, and
  route propagation then changes nothing.
- **IP forwarding.** Run `sudo sysctl -w net.ipv4.ip_forward=1`. The preflight checks of
  `hydrascale init` read this value and offer to set it. The daemon also sets the value
  on each tick when the host holds another value. See
  [IP forwarding](../concepts/networking.md#ip-forwarding).
- **IPv6, if you want it.** The host needs an IPv6 default route, and Linux 6.17 or
  later. An older kernel needs the key `ipv6: true`. See
  [IPv6](../concepts/networking.md#ipv6).
- **Go 1.26 or later**, for a build from source only.

## Next step

Read [Install](install.md).
