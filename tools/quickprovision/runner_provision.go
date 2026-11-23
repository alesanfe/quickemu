package main

// runner_provision.go documents the runner split — the runCtx
// provisioning pipeline lives across sibling files by domain:
//
//	runner_phases.go    SSH reconfigure + provision.* phases
//	runner_verify.go    verify engine (scheduling, evidence, drift)
//	runner_verifycmd.go per-check shell translation (POSIX/ROS/Win)
//	runner_hostcheck.go host-side checks (banner/TLS/QMP/snapshot)
//	runner_repair.go    check execution + repair gate/re-verify
//	runner_seal.go      shutdown, seal, manifest, failure recording
//	runner_win_ros.go   Windows + RouterOS provisioning paths
