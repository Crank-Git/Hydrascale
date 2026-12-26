# Headscale and a custom control server

The key `control_url` points a tailnet at [Headscale](https://github.com/juanfont/headscale),
or at another control server that Tailscale clients accept. A tailnet on a self-hosted
control server therefore runs next to a tailnet on the Tailscale coordination server.

## Set the control URL

Set the key per tailnet, or set a global default:

```yaml
version: 2
control_url: "https://headscale.example.com"   # the default for every tailnet

tailnets:
  - id: homelab
    # takes the global control_url

  - id: corp-infra
    control_url: "https://headscale.corp.internal"
    # takes its own Headscale instance

  - id: personal
    # no control_url: the Tailscale coordination server
```

A `control_url` of a tailnet overrides the global default. A tailnet that declares
neither joins the Tailscale coordination server.

The URL needs the scheme `https`. The scheme `http` is accepted only when the host is a
loopback IP address. The daemon refuses the name `localhost`.

## Log in without an auth key

If you have no pre-authentication key, log in after the daemon creates the namespace.
Start the daemon, or run `apply`. Then run the login for each tailnet:

```bash
# Start the daemon, which creates the namespaces and starts tailscaled
sudo hydrascale serve &

# Log in to a Headscale tailnet
sudo hydrascale tailscale corp-prod -- up --login-server https://headscale.example.com

# Log in to the Tailscale coordination server
sudo hydrascale tailscale personal -- up
```

The daemon prints the authentication URL. Open it in a browser and approve the device.
The namespace stays up, and the daemon manages it from that point.

## What to check with Headscale

- **The auth key format.** A Headscale auth key has a different form from a Tailscale
  `tskey-auth-*` key. The daemon checks no form. It writes the key to a file of mode
  `0600` and runs `tailscale up --auth-key=file:<path>`. It removes the file after the
  login. Use the key type of the control server.
- **MagicDNS.** The DNS names of host access depend on the DNS configuration of the
  control server. Headscale serves MagicDNS, and its suffix and its behaviour can differ
  from Tailscale. The daemon also exports the split DNS domains of each tailnet to the
  resolver of the host. A Headscale control server can serve no split DNS. If a name
  does not resolve, read the Headscale DNS configuration.
- **DERP relays.** Tailscale runs its own global DERP relay network. Headscale uses the
  same relays, its own relays, or both. If two peers cannot connect, read the DERP map of
  the Headscale instance. A direct connection through STUN works without the control
  server.
- **The policy.** A policy write needs Headscale v0.29 or later, and
  `policy.mode: "database"`. The daemon uses the API `/api/headscale/v0` on Headscale 0.30
  and later, and the API `/api/v1` on Headscale 0.29. Both use the same Headscale API key. See [Upstream policy](../concepts/upstream-policy.md#headscale)
  and [Credentials](credentials.md#a-headscale-credential).

## Before you upgrade to Headscale 0.30

Headscale 0.30 does not start when the stored policy holds a syntax that it no longer
accepts. A tailnet then has no control server. Check the policy before you replace the
server:

1. Upgrade Headscale to the latest 0.29 release, and make a backup of the database.
2. Download the 0.30 binary into another directory. Do not install it.
3. Check the configuration and each file that it names:
   ```bash
   ./headscale check all /etc/headscale/config.yaml
   ```
4. If Headscale runs with `policy.mode: "database"`, check the stored policy also. The
   first command uses the installed 0.29 program, and the second uses the 0.30 binary:
   ```bash
   headscale policy get > policy.hujson
   ./headscale check policy policy.hujson
   ```
5. Correct each reported line in the policy, then upgrade.

Headscale 0.30 refuses these forms:

| The form | Use this |
|---|---|
| A port list in one entry, for example `tcp:80,443` | One entry per port: `tcp:80`, `tcp:443` |
| An SSH rule with the destination `autogroup:member` | `autogroup:self`, a tag, or the user of the source |
| An SSH rule with the action `check` and a tag as the source | The action `accept`, or a user as the source |
| `user:*@example.com` in `groups` or `tagOwners` | The name of each user |
| `via` in a grant whose destination is no IP address, for example a tag | A destination that is a prefix or a host |
| An auto-approver route with host bits, for example `10.0.0.1/24` | `10.0.0.0/24` |
| An empty policy | `{}`, which allows all traffic |

The table holds the forms that this project measured with Headscale 0.30.0-beta.1. The
Headscale changelog holds the complete list.

A new Headscale 0.30 server uses the MagicDNS suffix `tailnet.internal`. If two of your
control servers use the same suffix, read [DNS](../concepts/dns.md).
