package qelib

// agentstate.go — QE-361/362: the guest-agent reachability rollup.
// Before this vocabulary every surface collapsed two very different
// situations into "no agent": the guest being OFF (nothing to fix —
// boot it) and the agent being ABSENT inside a running guest (install
// or start qemu-guest-agent — actionable guest surgery). Consumers
// had to reverse-engineer the difference from missing keys.
//
// Lives in qelib for the same reason HealthForState does: the CLI
// status surface and the API daemon must not drift on the mapping.
//
// Vocabulary (closed enum — consumers switch on these five only):
//
//	off        the VM is not running — the agent question is
//	           meaningless; nothing is wrong with the guest.
//	active     the agent channel exists and the agent answers.
//	absent     the VM runs and the channel exists but the agent does
//	           not answer — qemu-guest-agent is not installed or not
//	           running inside the guest. Actionable.
//	no-channel the VM runs but no agent socket exists — launched with
//	           qga=off or by a legacy launcher without the channel.
//	unknown    undecidable: paused/frozen guests cannot answer agent
//	           probes (their CPUs do not run), and transitional
//	           states settle on the next poll.
func AgentStateForProbe(vmState string, sockPresent, answered bool) string {
	switch vmState {
	case "running":
		if !sockPresent {
			return "no-channel"
		}
		if answered {
			return "active"
		}
		return "absent"
	case "paused", "starting", "stopping", "recovering", "saving":
		return "unknown"
	default:
		// stopped/stale/crashed/suspended/defined/archived/… — the
		// guest is not executing, so the agent cannot be expected
		// to answer regardless of how well it is installed.
		return "off"
	}
}

// AgentProbeWorthwhile: the states where probing the agent can produce
// a decidable answer at all — everything else is settled without
// touching the socket (and a paused guest would only burn the timeout,
// since frozen CPUs cannot process virtio-serial requests).
func AgentProbeWorthwhile(vmState string) bool {
	return vmState == "running"
}
