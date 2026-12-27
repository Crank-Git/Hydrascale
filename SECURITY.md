# Security policy

## Supported versions

Only the [latest release](https://github.com/Crank-Git/Hydrascale/releases/latest)
receives a security correction. If you run an older release, upgrade before you report.

## Report a vulnerability

**Warning — do not open a public issue for a vulnerability.** A public issue shows the
defect to every person before a release corrects it.

1. Open a [private report](https://github.com/Crank-Git/Hydrascale/security/advisories/new).
   GitHub shows it to you and to the maintainer only.
2. State the version that `hydrascale version` prints, and the Linux distribution.
3. State the steps that show the defect.
4. State what the defect gives to an attacker.

**Warning — remove each credential before you send the report.** An auth key, an OAuth
client secret, and a Headscale API key are credentials.

The maintainer answers in the private report. When a release holds the correction, the
maintainer publishes the advisory.

## Accepted risks

The documentation states these two positions, so a report of them needs a new effect:

- [The console has no authentication](https://crank-git.github.io/Hydrascale/security/console/).
  Any local account on the host can open the console and control the daemon.
- A member of the group that `socket_group` names has access that is equivalent to root.

## Other projects

Hydrascale runs `tailscaled` and does not contain it. Report a defect of Tailscale to
[Tailscale](https://tailscale.com/security). Report a defect of Headscale to
[Headscale](https://github.com/juanfont/headscale/security).
