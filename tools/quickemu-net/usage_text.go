package main

// usageText is shared by the Linux implementation and the non-Linux
// stub so the public CLI contract stays identical on every host.
const usageText = `quickemu-net — unprivileged managed networks (NET-02/NET-03)
usage: quickemu-net create NAME [--subnet CIDR] [--no-dhcp]
       quickemu-net tap|status|destroy NAME
       quickemu-net exec NAME -- CMD
       quickemu-net expose NAME --port P --to HOST:PORT
       quickemu-net edit NAME [--subnet CIDR] [--dhcp on|off]
       quickemu-net doctor
       quickemu-net ls
status and ls honor --format json (or OUTPUT_FORMAT=json) with the v1 envelope.
`
