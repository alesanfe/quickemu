# Local fork of github.com/kdomanski/iso9660 v0.4.0
#
# Patches vs upstream:
#
# 1. suspHasRockRidge also accepts the "IEEE_P1282" ER identifier
#    (standardized Rock Ridge 1.12, emitted by diskfs/go-diskfs and
#    newer mastering tools). NM/PL/CL/TF records are byte-compatible;
#    without this, ISOs written by those tools read back with mangled
#    ISO9660 names (USER_DAT instead of user-data). See ISO-R-001 /
#    docs/adr.
#
# 2. GetAllChildren copies each record's SystemUse bytes out of the
#    per-sector read buffer. Upstream leaves de.SystemUse (and the
#    SystemUseEntry slices splitSystemUseEntries derives from it)
#    aliasing `buffer`, which ReadAt refills for every sector — so in
#    any directory spanning >1 sector, records from earlier sectors
#    saw the NEXT sector's bytes as their SUSP data. Observed on
#    SNGDEB media: the multi-sector root dir's install.amd record
#    decoded a file-mode PX from sector-2 content and IsDir()=false,
#    hiding the whole install.amd/ subtree from bootfile extraction.
#
# 3. IsDir/Mode treat the ISO9660 directory flag as authoritative
#    over Rock Ridge PX st_mode: PX remains the source of mode bits
#    and RR names, but the dir/file verdict prefers the ECMA-119
#    flag so malformed or vendor-specific SUSP payloads cannot turn
#    a directory into a file (or vice versa).
