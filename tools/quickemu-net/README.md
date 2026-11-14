# quickemu-net — unprivileged managed networks (NET-02/NET-03)

Creates host-only private networks for VMs **without root, setuid helpers
or host interface changes**: each net lives in its own user+network
namespace, so everything it makes dies with it (zero-orphan by design).

```sh
quickemu-net create NAT1                     # 10.99.x.x/24 + dnsmasq DHCP
quickemu-net create ISO1 --no-dhcp           # isolated, no DHCP
quickemu-net expose NAT1 --port 8080 --to 127.0.0.1:80   # host -> guest
quickemu-net exec NAT1 -- ip addr            # run inside the netns
quickemu-net ls / status NAT1 / destroy NAT1
```

Attach a VM:

```conf
network="qenet:NAT1"          # or network_preset="hostonly" (-> qenet:default)
extra_nics=("qenet:ISO1")
```

The launcher asks the agent for a tap fd over a unix socket
(SCM_RIGHTS) and hands it to QEMU as `-netdev tap,fd=N` — QEMU never
needs CAP_NET_ADMIN.

Agent guarantees: the control loop never blocks on `exec` (async +
20s bound); `die`/`destroy` kills dnsmasq and every spawned child and
sweeps sockets/leases/logs; a dead holder self-prunes its registry row.
