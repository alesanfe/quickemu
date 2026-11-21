# Test skip inventory (TEST-001 baseline)

Generated: 2026-11-21 — regenerate with:
```
grep -rn "t\.Skip" tools/ --include="*_test.go" | grep -v vendor
```

Total skip call-sites: 173

## By module
```
     21 quickprovision
     14 quickemu-cli
      9 quickemu-launch
      8 qespec
      7 quickemu-vm
      6 quickget-vm
      3 dev
      2 quickemu-qga
      2 quickemu-proc
      2 quickemu-ports
      2 qelib
      1 quickemu-toml
      1 quickemu-ops
      1 quickemu-net
      1 quickemu-env
      1 quickemu-archive
```

## By reason (top 30)
```
     16 posix stub
      8 no /bin/sleep
      7 posix
      6 userns netns unavailable on this host
      6 no unix sockets
      6 cannot spawn
      4 no sleep binary
      3 xorriso not installed
      3 unix sockets unavailable
      3 unix sockets
      3 symlinks unavailable
      3 qemu-system-x86_64 unavailable
      3 python3 not installed — YAML check unavailable
      2 stub script needs a POSIX shell
      2 spawn failed
      2 qemu-img not on PATH
      2 procfs probe
      2 no test exe
      2 no tcp
      2 no symlink support
      2 no sh
      2 no scp client on this host
      2 no loopback
      2 no go.work above cwd
      2 chdir
      2 catalog not reachable
      2 cannot spawn helper
      2 cannot resolve test binary
      1 zstd CLI not installed — cannot build .zst fixture
      1 xz roundtrip failed
```

## Governance policy (proposed)

- Environmental skips (missing qemu/xorriso/python3/posix/userns)
  are legitimate: they gate on host capability, not product state.
  Keep, but tag reason with the missing dependency name (already
  mostly true).
- Any NEW skip must state: capability probed, why it can be absent,
  and what coverage is lost — review checklist in PR.
- Skips hiding SECURITY or INTEGRITY checks are debt: none found
  in this inventory's reasons (all are host-capability gates).
- Target: audit quarterly; reduce by providing CI runners with the
  probed tools (qemu-system, xorriso, python3, posix shells).
