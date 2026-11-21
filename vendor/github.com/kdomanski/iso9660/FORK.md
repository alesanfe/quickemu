# Local fork of github.com/kdomanski/iso9660 v0.4.0
#
# Single patch vs upstream: suspHasRockRidge also accepts the
# "IEEE_P1282" ER identifier (standardized Rock Ridge 1.12, emitted by
# diskfs/go-diskfs and newer mastering tools). NM/PL/CL/TF records
# are byte-compatible; without this, ISOs written by those tools
# read back with mangled ISO9660 names (USER_DAT instead of
# user-data). See ISO-R-001 / docs/adr.
